package exif

import (
	"bytes"
	"encoding/binary"
	"testing"
)

type tag struct {
	id    uint16
	typ   uint16
	count uint32
	data  []byte // the value, any length
}

// buildTIFF lays out IFD0 (with a pointer to the Exif IFD) and the Exif IFD,
// putting values longer than 4 bytes after each IFD.
func buildTIFF(bo binary.ByteOrder, ifd0, exifIFD []tag) []byte {
	var b bytes.Buffer
	if bo == binary.LittleEndian {
		b.WriteString("II")
	} else {
		b.WriteString("MM")
	}
	u16 := func(v uint16) { binary.Write(&b, bo, v) }
	u32 := func(v uint32) { binary.Write(&b, bo, v) }
	u16(42)
	u32(8)

	ifdSize := func(tags []tag) int {
		n := 2 + 12*len(tags) + 4
		for _, t := range tags {
			if len(t.data) > 4 {
				n += len(t.data)
			}
		}
		return n
	}
	exifOff := uint32(8 + ifdSize(ifd0) + 12) // IFD0 gains the pointer entry
	ptr := make([]byte, 4)
	bo.PutUint32(ptr, exifOff)
	ifd0 = append(ifd0, tag{0x8769, 4, 1, ptr})

	write := func(tags []tag) {
		start := b.Len()
		extra := start + 2 + 12*len(tags) + 4
		var tail bytes.Buffer
		u16(uint16(len(tags)))
		for _, t := range tags {
			u16(t.id)
			u16(t.typ)
			u32(t.count)
			if len(t.data) > 4 {
				u32(uint32(extra + tail.Len()))
				tail.Write(t.data)
			} else {
				v := make([]byte, 4)
				copy(v, t.data)
				b.Write(v)
			}
		}
		u32(0)
		b.Write(tail.Bytes())
	}
	write(ifd0)
	if uint32(b.Len()) != exifOff {
		panic("exif IFD misplaced")
	}
	write(exifIFD)
	return b.Bytes()
}

func rational(bo binary.ByteOrder, pairs ...uint32) []byte {
	out := make([]byte, 4*len(pairs))
	for i, p := range pairs {
		bo.PutUint32(out[4*i:], p)
	}
	return out
}

func short(bo binary.ByteOrder, v uint16) []byte {
	out := make([]byte, 2)
	bo.PutUint16(out, v)
	return out
}

func ascii(s string) []byte { return append([]byte(s), 0) }

func jpeg(tiffData []byte, w, h uint16) []byte {
	var b bytes.Buffer
	b.Write([]byte{0xFF, 0xD8})
	seg := func(marker byte, data []byte) {
		b.Write([]byte{0xFF, marker})
		binary.Write(&b, binary.BigEndian, uint16(len(data)+2))
		b.Write(data)
	}
	seg(0xE0, []byte("JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00"))
	if tiffData != nil {
		seg(0xE1, append([]byte("Exif\x00\x00"), tiffData...))
	}
	seg(0xE2, bytes.Repeat([]byte{0xAB}, 3000)) // an MPF-like segment to skip
	sof := []byte{8, 0, 0, 0, 0, 3}
	binary.BigEndian.PutUint16(sof[1:], h)
	binary.BigEndian.PutUint16(sof[3:], w)
	seg(0xC0, sof)
	seg(0xDA, []byte{1, 2, 3})
	b.Write([]byte{0x12, 0x34, 0xFF, 0xD9})
	return b.Bytes()
}

func TestRead(t *testing.T) {
	for _, bo := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		t.Run(bo.String(), func(t *testing.T) {
			bias := make([]byte, 8)
			minus7 := int32(-7)
			bo.PutUint32(bias, uint32(minus7))
			bo.PutUint32(bias[4:], 10)
			tiffData := buildTIFF(bo,
				[]tag{
					{0x010F, 2, 4, ascii("DJI")},
					{0x0110, 2, 9, ascii("OsmoPkt3")},
				},
				[]tag{
					{0x829A, 5, 1, rational(bo, 1, 60)},
					{0x829D, 5, 1, rational(bo, 20, 10)},
					{0x8827, 3, 1, short(bo, 400)},
					{0x9003, 2, 20, ascii("2026:12:02 23:02:43")},
					{0x9204, 10, 1, bias},
					{0x920A, 5, 1, rational(bo, 690, 100)},
					{0xA405, 3, 1, short(bo, 20)},
					{0xA002, 3, 1, short(bo, 3648)},
					{0xA003, 3, 1, short(bo, 2736)},
				})
			got, err := Read(bytes.NewReader(jpeg(tiffData, 100, 50)))
			if err != nil {
				t.Fatal(err)
			}
			want := Info{Make: "DJI", Model: "OsmoPkt3", Taken: "2026:12:02 23:02:43", Exposure: 1.0 / 60, FNumber: 2,
				ISO: 400, Bias: -0.7, HasBias: true, Focal: 6.9, Focal35: 20, Width: 3648, Height: 2736}
			if got != want {
				t.Errorf("\n got %+v\nwant %+v", got, want)
			}
		})
	}
}

func TestReadWithoutExif(t *testing.T) {
	got, err := Read(bytes.NewReader(jpeg(nil, 640, 480)))
	if err != nil {
		t.Fatal(err)
	}
	if got != (Info{Width: 640, Height: 480}) {
		t.Errorf("got %+v, want only the size from SOF", got)
	}
}

func TestReadGarbage(t *testing.T) {
	if _, err := Read(bytes.NewReader([]byte("not a jpeg at all"))); err == nil {
		t.Error("want an error for a non-JPEG")
	}
	// A truncated EXIF segment must not panic.
	tiffData := buildTIFF(binary.LittleEndian, []tag{{0x010F, 2, 4, ascii("DJI")}}, []tag{{0x829A, 5, 1, rational(binary.LittleEndian, 1, 60)}})
	data := jpeg(tiffData[:20], 10, 10)
	if _, err := Read(bytes.NewReader(data)); err != nil {
		t.Errorf("truncated exif: %v", err)
	}
}
