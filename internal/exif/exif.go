// Package exif reads the few shooting details a photo viewer shows from a
// JPEG: camera, exposure, focal length and size. It reads only the file's
// header segments, never the picture data.
package exif

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
)

// Info is what a photo says about how it was taken. Zero values are unknown.
type Info struct {
	Make     string  `json:"make"`
	Model    string  `json:"model"`
	Taken    string  `json:"taken"`    // "2026:12:02 23:02:43", as the camera wrote it
	Exposure float64 `json:"exposure"` // seconds
	FNumber  float64 `json:"fNumber"`
	ISO      int     `json:"iso"`
	Bias     float64 `json:"bias"` // exposure compensation in EV
	HasBias  bool    `json:"hasBias"`
	Focal    float64 `json:"focal"`   // mm, as the lens is
	Focal35  int     `json:"focal35"` // mm, as on a full-frame camera
	Width    int     `json:"width"`
	Height   int     `json:"height"`
}

// ReadFile reads the details of the JPEG at path.
func ReadFile(path string) (Info, error) {
	f, err := os.Open(path)
	if err != nil {
		return Info{}, err
	}
	defer f.Close()
	return Read(f)
}

// Read reads the details of a JPEG.
func Read(r io.Reader) (Info, error) {
	var info Info
	br := bufio.NewReaderSize(r, 64<<10)
	var soi [2]byte
	if _, err := io.ReadFull(br, soi[:]); err != nil || soi != [2]byte{0xFF, 0xD8} {
		return info, errors.New("not a JPEG")
	}
	for {
		// Markers may be padded with extra 0xFF bytes.
		b, err := br.ReadByte()
		if err != nil {
			return info, nil
		}
		if b != 0xFF {
			continue
		}
		marker, err := br.ReadByte()
		for err == nil && marker == 0xFF {
			marker, err = br.ReadByte()
		}
		if err != nil {
			return info, nil
		}
		switch {
		case marker == 0xD8 || marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7):
			continue // no length
		case marker == 0xDA || marker == 0xD9:
			return info, nil // picture data from here on
		}
		var lb [2]byte
		if _, err := io.ReadFull(br, lb[:]); err != nil {
			return info, nil
		}
		n := int(binary.BigEndian.Uint16(lb[:])) - 2
		if n < 0 {
			return info, nil
		}
		isSOF := marker >= 0xC0 && marker <= 0xCF && marker != 0xC4 && marker != 0xC8 && marker != 0xCC
		if marker != 0xE1 && !isSOF {
			if _, err := br.Discard(n); err != nil {
				return info, nil
			}
			continue
		}
		seg := make([]byte, n)
		if _, err := io.ReadFull(br, seg); err != nil {
			return info, nil
		}
		if isSOF {
			// precision, height, width
			if len(seg) >= 5 && info.Width == 0 {
				info.Height = int(binary.BigEndian.Uint16(seg[1:3]))
				info.Width = int(binary.BigEndian.Uint16(seg[3:5]))
			}
			return info, nil
		}
		if strings.HasPrefix(string(seg), "Exif\x00\x00") {
			parseTIFF(seg[6:], &info)
		}
	}
}

type tiff struct {
	b  []byte
	bo binary.ByteOrder
}

func (t tiff) u16(off int) (uint16, bool) {
	if off < 0 || off+2 > len(t.b) {
		return 0, false
	}
	return t.bo.Uint16(t.b[off:]), true
}

func (t tiff) u32(off int) (uint32, bool) {
	if off < 0 || off+4 > len(t.b) {
		return 0, false
	}
	return t.bo.Uint32(t.b[off:]), true
}

// entry is one tag of an IFD.
type entry struct {
	typ   uint16
	count uint32
	at    int // where the value is: in the entry, or at its offset
}

var typeSize = map[uint16]int{1: 1, 2: 1, 3: 2, 4: 4, 5: 8, 7: 1, 9: 4, 10: 8}

// ifd reads the entries of the IFD at off.
func (t tiff) ifd(off int) map[uint16]entry {
	n, ok := t.u16(off)
	if !ok || n > 1000 {
		return nil
	}
	out := map[uint16]entry{}
	for i := 0; i < int(n); i++ {
		p := off + 2 + 12*i
		tag, ok1 := t.u16(p)
		typ, ok2 := t.u16(p + 2)
		count, ok3 := t.u32(p + 4)
		if !ok1 || !ok2 || !ok3 {
			break
		}
		size := typeSize[typ] * int(count)
		at := p + 8
		if size > 4 {
			o, _ := t.u32(p + 8)
			at = int(o)
		}
		if size == 0 || at < 0 || at+size > len(t.b) {
			continue
		}
		out[tag] = entry{typ: typ, count: count, at: at}
	}
	return out
}

func (t tiff) str(e entry, ok bool) string {
	if !ok || e.typ != 2 {
		return ""
	}
	return strings.TrimSpace(strings.TrimRight(string(t.b[e.at:e.at+int(e.count)]), "\x00"))
}

// num reads a SHORT, LONG, RATIONAL or SRATIONAL as a number.
func (t tiff) num(e entry, ok bool) (float64, bool) {
	if !ok {
		return 0, false
	}
	switch e.typ {
	case 3:
		v, _ := t.u16(e.at)
		return float64(v), true
	case 4:
		v, _ := t.u32(e.at)
		return float64(v), true
	case 9:
		v, _ := t.u32(e.at)
		return float64(int32(v)), true
	case 5, 10:
		n, _ := t.u32(e.at)
		d, _ := t.u32(e.at + 4)
		if d == 0 {
			return 0, false
		}
		if e.typ == 10 {
			return float64(int32(n)) / float64(int32(d)), true
		}
		return float64(n) / float64(d), true
	}
	return 0, false
}

func parseTIFF(b []byte, info *Info) {
	if len(b) < 8 {
		return
	}
	t := tiff{b: b}
	switch string(b[:2]) {
	case "II":
		t.bo = binary.LittleEndian
	case "MM":
		t.bo = binary.BigEndian
	default:
		return
	}
	off, _ := t.u32(4)
	ifd0 := t.ifd(int(off))
	e, ok := ifd0[0x010F]
	info.Make = t.str(e, ok)
	e, ok = ifd0[0x0110]
	info.Model = t.str(e, ok)

	ptr, ok := ifd0[0x8769]
	sub, _ := t.num(ptr, ok)
	if !ok || sub <= 0 {
		return
	}
	ex := t.ifd(int(sub))
	e, ok = ex[0x9003]
	info.Taken = t.str(e, ok)
	if v, ok := t.num(ex[0x829A], hasTag(ex, 0x829A)); ok {
		info.Exposure = v
	}
	if v, ok := t.num(ex[0x829D], hasTag(ex, 0x829D)); ok {
		info.FNumber = v
	}
	if v, ok := t.num(ex[0x8827], hasTag(ex, 0x8827)); ok {
		info.ISO = int(v)
	}
	if v, ok := t.num(ex[0x9204], hasTag(ex, 0x9204)); ok {
		info.Bias, info.HasBias = math.Round(v*100)/100, true
	}
	if v, ok := t.num(ex[0x920A], hasTag(ex, 0x920A)); ok {
		info.Focal = v
	}
	if v, ok := t.num(ex[0xA405], hasTag(ex, 0xA405)); ok {
		info.Focal35 = int(v)
	}
	w, okW := t.num(ex[0xA002], hasTag(ex, 0xA002))
	h, okH := t.num(ex[0xA003], hasTag(ex, 0xA003))
	if okW && okH && w > 0 && h > 0 {
		info.Width, info.Height = int(w), int(h)
	}
}

func hasTag(m map[uint16]entry, tag uint16) bool {
	_, ok := m[tag]
	return ok
}

// String is a one-line summary, for logs.
func (i Info) String() string {
	return fmt.Sprintf("%s %s ISO%d %gs f/%g %gmm %dx%d", i.Make, i.Model, i.ISO, i.Exposure, i.FNumber, i.Focal, i.Width, i.Height)
}
