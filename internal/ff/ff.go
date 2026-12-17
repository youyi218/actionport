// Package ff locates and runs ffmpeg and ffprobe: the app's own, or else the
// system's.
package ff

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Tools holds the resolved paths of ffmpeg and ffprobe; empty when missing.
type Tools struct {
	FFmpeg  string `json:"ffmpeg"`
	FFprobe string `json:"ffprobe"`
}

// OK reports whether both tools were found.
func (t Tools) OK() bool { return t.FFmpeg != "" && t.FFprobe != "" }

// fallbackDirs are checked because apps launched from Finder do not get the
// shell's PATH, which is where Homebrew usually lives.
var fallbackDirs = []string{"/opt/homebrew/bin", "/usr/local/bin", "/opt/local/bin"}

// Locate finds ffmpeg and ffprobe on PATH or in the usual Homebrew locations.
func Locate() Tools {
	return LocateIn("")
}

// LocateIn prefers the ffmpeg and ffprobe in dir, those the app ships with,
// and otherwise does as Locate. Both come from the same place.
func LocateIn(dir string) Tools {
	if dir != "" {
		t := Tools{FFmpeg: executable(filepath.Join(dir, "ffmpeg")), FFprobe: executable(filepath.Join(dir, "ffprobe"))}
		if t.OK() {
			return t
		}
	}
	return Tools{FFmpeg: find("ffmpeg"), FFprobe: find("ffprobe")}
}

// executable is path if it is an executable file, else "".
func executable(path string) string {
	if st, err := os.Stat(path); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
		return path
	}
	return ""
}

func find(name string) string {
	if p, err := exec.LookPath(name); err == nil {
		if abs, err := filepath.Abs(p); err == nil {
			return abs
		}
		return p
	}
	for _, dir := range fallbackDirs {
		if p := executable(filepath.Join(dir, name)); p != "" {
			return p
		}
	}
	return ""
}

// ProbeResult is what Probe reads from a media file.
type ProbeResult struct {
	Duration     float64    // seconds
	CreationTime time.Time  // zero when absent
	Video        *VideoInfo // the first video stream, nil when absent
}

// VideoInfo describes a video stream, to show what a clip is and to explain
// why it cannot be played.
type VideoInfo struct {
	Codec    string  `json:"codec"`    // "hevc", "h264", ...
	Tag      string  `json:"tag"`      // codec tag: "hvc1", "hev1", "avc1", ...
	Profile  string  `json:"profile"`  // "Main 10", "High", ...
	Width    int     `json:"width"`    // as displayed, after rotation
	Height   int     `json:"height"`   // as displayed, after rotation
	FPS      float64 `json:"fps"`      // average frame rate
	BitDepth int     `json:"bitDepth"` // 8, 10, ...
	// Transfer is the color transfer: "arib-std-b67" (HLG), "smpte2084"
	// (PQ), "bt709", or "" when untagged.
	Transfer string `json:"transfer"`
}

// Probe reads the container duration and creation time of a file, and what
// its first video stream is.
func (t Tools) Probe(ctx context.Context, path string) (ProbeResult, error) {
	if t.FFprobe == "" {
		return ProbeResult{}, errors.New("ffprobe not found")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, t.FFprobe,
		"-v", "error",
		"-select_streams", "v:0",
		"-show_entries", "format=duration:format_tags=creation_time:"+
			"stream=codec_name,codec_tag_string,profile,width,height,avg_frame_rate,r_frame_rate,pix_fmt,bits_per_raw_sample,color_transfer:"+
			"stream_tags=rotate:stream_side_data=rotation",
		"-of", "json", path).Output()
	if err != nil {
		return ProbeResult{}, fmt.Errorf("ffprobe %s: %w", filepath.Base(path), err)
	}
	r, err := parseProbe(out)
	if err != nil {
		return r, fmt.Errorf("ffprobe %s: %w", filepath.Base(path), err)
	}
	return r, nil
}

func parseProbe(out []byte) (ProbeResult, error) {
	var parsed struct {
		Format struct {
			Duration string            `json:"duration"`
			Tags     map[string]string `json:"tags"`
		} `json:"format"`
		Streams []struct {
			CodecName     string            `json:"codec_name"`
			CodecTag      string            `json:"codec_tag_string"`
			Profile       string            `json:"profile"`
			Width         int               `json:"width"`
			Height        int               `json:"height"`
			AvgFrameRate  string            `json:"avg_frame_rate"`
			RFrameRate    string            `json:"r_frame_rate"`
			PixFmt        string            `json:"pix_fmt"`
			BitsPerRaw    string            `json:"bits_per_raw_sample"`
			ColorTransfer string            `json:"color_transfer"`
			Tags          map[string]string `json:"tags"`
			SideDataList  []struct {
				Rotation *float64 `json:"rotation"`
			} `json:"side_data_list"`
		} `json:"streams"`
	}
	var r ProbeResult
	if err := json.Unmarshal(out, &parsed); err != nil {
		return r, err
	}
	r.Duration, _ = strconv.ParseFloat(strings.TrimSpace(parsed.Format.Duration), 64)
	if ct := parsed.Format.Tags["creation_time"]; ct != "" {
		r.CreationTime, _ = time.Parse(time.RFC3339Nano, ct)
	}
	if len(parsed.Streams) > 0 {
		s := parsed.Streams[0]
		v := &VideoInfo{
			Codec:    s.CodecName,
			Tag:      s.CodecTag,
			Profile:  s.Profile,
			Width:    s.Width,
			Height:   s.Height,
			FPS:      parseRate(s.AvgFrameRate),
			BitDepth: bitDepth(s.PixFmt, s.BitsPerRaw),
		}
		if v.FPS == 0 {
			v.FPS = parseRate(s.RFrameRate)
		}
		if s.ColorTransfer != "unknown" {
			v.Transfer = s.ColorTransfer
		}
		rot := 0.0
		if t := s.Tags["rotate"]; t != "" {
			rot, _ = strconv.ParseFloat(t, 64)
		}
		for _, sd := range s.SideDataList {
			if sd.Rotation != nil {
				rot = *sd.Rotation
			}
		}
		if int(math.Abs(rot))%180 == 90 {
			v.Width, v.Height = v.Height, v.Width
		}
		r.Video = v
	}
	if r.Duration <= 0 {
		return r, errors.New("no duration")
	}
	return r, nil
}

// parseRate turns "60000/1001" into 59.94.
func parseRate(s string) float64 {
	num, den, ok := strings.Cut(s, "/")
	if !ok {
		f, _ := strconv.ParseFloat(s, 64)
		return f
	}
	n, err1 := strconv.ParseFloat(num, 64)
	d, err2 := strconv.ParseFloat(den, 64)
	if err1 != nil || err2 != nil || d == 0 {
		return 0
	}
	return math.Round(n/d*1000) / 1000
}

// bitDepth reads the bit depth from the pixel format ("yuv420p10le" → 10),
// or from bits_per_raw_sample.
func bitDepth(pixFmt, raw string) int {
	if i := strings.Index(pixFmt, "p1"); i >= 0 {
		if n, err := strconv.Atoi(strings.TrimRight(pixFmt[i+1:], "lbe")); err == nil {
			return n
		}
	}
	if n, err := strconv.Atoi(raw); err == nil && n > 0 {
		return n
	}
	if pixFmt != "" {
		return 8
	}
	return 0
}

// Thumbnail writes a JPEG thumbnail of input, 480 px wide, to out. Videos
// first try the cover picture DJI embeds as a second video stream, which
// needs no decoding of the footage; otherwise a frame at 0.5 s is decoded.
func (t Tools) Thumbnail(ctx context.Context, input, out string, isVideo bool) error {
	if t.FFmpeg == "" {
		return errors.New("ffmpeg not found")
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	tmp := out + ".tmp.jpg"
	defer os.Remove(tmp)
	scale := []string{"-frames:v", "1", "-vf", "scale=480:-2", "-q:v", "4", "-f", "image2", tmp}

	attempts := [][]string{}
	if isVideo {
		attempts = append(attempts,
			append([]string{"-v", "error", "-y", "-i", input, "-map", "0:v:1"}, scale...),
			append([]string{"-v", "error", "-y", "-ss", "0.5", "-i", input, "-map", "0:v:0"}, scale...),
		)
	} else {
		attempts = append(attempts, append([]string{"-v", "error", "-y", "-i", input}, scale...))
	}
	var lastErr error
	for _, args := range attempts {
		cmd := exec.CommandContext(ctx, t.FFmpeg, args...)
		msg, err := cmd.CombinedOutput()
		if err == nil {
			if st, serr := os.Stat(tmp); serr == nil && st.Size() > 0 {
				return os.Rename(tmp, out)
			}
			err = errors.New("empty output")
		}
		lastErr = fmt.Errorf("ffmpeg thumbnail %s: %w: %s", filepath.Base(input), err, strings.TrimSpace(string(msg)))
	}
	return lastErr
}
