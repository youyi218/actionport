// Package export joins a clip's segments into one file with ffmpeg, either
// as they are (no re-encoding) or converted to a smaller, common format.
package export

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"dji-preview/internal/ff"
	"dji-preview/internal/library"
)

// Preset is a target format.
type Preset struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	// Detail says what the preset is good for.
	Detail string `json:"detail"`
	// Suffix ends the suggested file name, as in "…_1080p.mp4".
	Suffix string `json:"suffix"`

	// Height is the short side of the exported picture, 0 for the
	// original size. Footage is never enlarged, so the page offers a preset
	// only for clips at least this big.
	Height int `json:"height"`

	copy  bool   // join the original streams without re-encoding
	codec string // "h264" or "hevc"
}

// Presets are the formats offered, the first being the default.
var Presets = []Preset{
	{ID: "h264-1080", Label: "MP4 1080p · H.264", Detail: "兼容性最好，几乎所有设备和网站都能播放", Suffix: "1080p", codec: "h264", Height: 1080},
	{ID: "hevc-1080", Label: "MP4 1080p · H.265 (HEVC)", Detail: "体积比 H.264 约小 40%；10-bit / HLG 素材保留原有色彩", Suffix: "1080p_HEVC", codec: "hevc", Height: 1080},
	{ID: "h264-720", Label: "MP4 720p · H.264", Detail: "体积小，适合发消息分享", Suffix: "720p", codec: "h264", Height: 720},
	{ID: "original", Label: "原画合并 · 不压缩", Detail: "把各分段无损拼成一个文件，速度最快，画质与原片相同", Suffix: "full", copy: true},
}

// Find returns the preset with that ID.
func Find(id string) (Preset, bool) {
	for _, p := range Presets {
		if p.ID == id {
			return p, true
		}
	}
	return Preset{}, false
}

// FileName suggests a name for a clip exported with p, such as
// "DJI_20261210_101500_0001_1080p.mp4".
func FileName(c *library.LogicalClip, p Preset, o Options) string {
	base := strings.NewReplacer("-", "", ":", "", " ", "_").Replace(c.Title)
	name := "DJI_" + base
	if c.RecordNo > 0 {
		name += fmt.Sprintf("_%04d", c.RecordNo)
	}
	suffix := p.Suffix
	// Footage smaller than the target is not enlarged: name what it is.
	if v := c.Video; v != nil && p.Height > 0 && v.Width > 0 && v.Height > 0 {
		if short := min(v.Width, v.Height); short < p.Height {
			suffix = strings.Replace(suffix, fmt.Sprintf("%dp", p.Height), fmt.Sprintf("%dp", short), 1)
		}
	}
	if o.Trimmed() {
		name += "_" + clock(o.Start) + "-" + clock(min(o.End, c.TotalDuration))
	}
	return name + "_" + suffix + ".mp4"
}

// scaleFilter fits the picture's short side to height, keeping its
// proportions and never enlarging it.
func scaleFilter(v *ff.VideoInfo, height int) string {
	if v == nil || v.Width == 0 || v.Height == 0 {
		return fmt.Sprintf("scale=-2:'min(ih,%d)'", height)
	}
	if v.Width >= v.Height {
		if v.Height <= height {
			return ""
		}
		return fmt.Sprintf("scale=-2:%d", height)
	}
	if v.Width <= height {
		return ""
	}
	return fmt.Sprintf("scale=%d:-2", height)
}

// Options adjust an export beyond its preset.
type Options struct {
	// KeepFrameRate keeps footage faster than 60 fps (120 fps, say) at its
	// own rate, for slow motion in an editor. Otherwise it becomes 60 fps,
	// which every device plays.
	KeepFrameRate bool `json:"keepFrameRate"`
	// Start and End, in seconds on the clip's timeline, export only that
	// part of it. End 0 means the whole clip.
	Start float64 `json:"start"`
	End   float64 `json:"end"`
}

// Trimmed reports whether o exports only part of a clip.
func (o Options) Trimmed() bool { return o.End > 0 }

// MinLength is the shortest part of a clip that can be exported, in seconds.
const MinLength = 0.5

// span is the part of a clip an export reads.
type span struct {
	segs []library.VideoSegment // the segments it touches
	ss   float64                // where it starts in the first of them
	dur  float64
}

// span works out which segments the export reads, and from where.
func (o Options) span(c *library.LogicalClip) (span, error) {
	if !o.Trimmed() {
		return span{segs: c.Segments, dur: c.TotalDuration}, nil
	}
	start, end := max(0, o.Start), min(o.End, c.TotalDuration)
	if end-start < MinLength {
		return span{}, fmt.Errorf("选中的片段太短（至少 %.1f 秒）", MinLength)
	}
	var sp span
	for _, s := range c.Segments {
		if s.Offset < end && s.Offset+s.Duration > start {
			if len(sp.segs) == 0 {
				sp.ss = max(0, start-s.Offset)
			}
			sp.segs = append(sp.segs, s)
		}
	}
	if len(sp.segs) == 0 {
		return span{}, errors.New("选中的片段不在视频范围内")
	}
	sp.dur = end - start
	return sp, nil
}

// clock writes seconds for a file name: 75 → "01m15s", 3725 → "1h02m05s".
func clock(sec float64) string {
	s := int(sec)
	if s >= 3600 {
		return fmt.Sprintf("%dh%02dm%02ds", s/3600, s%3600/60, s%60)
	}
	return fmt.Sprintf("%02dm%02ds", s/60, s%60)
}

// MaxFPS is the frame rate exports are brought down to unless
// Options.KeepFrameRate is set.
const MaxFPS = 60

// outputFPS is the frame rate an export of footage at fps comes out at.
func outputFPS(fps float64, o Options) float64 {
	if !o.KeepFrameRate && fps > MaxFPS {
		return MaxFPS
	}
	return fps
}

// videoBitrate picks a bitrate for the size and frame rate, in kbit/s.
func videoBitrate(codec string, height int, fps float64) int {
	kbps := 12000 // H.264 1080p up to 30 fps
	if height <= 720 {
		kbps = 6000
	}
	switch {
	case fps > 61: // twice the pictures of 60 fps, twice the data of 30 fps
		kbps *= 2
	case fps > 31:
		kbps = kbps * 3 / 2
	}
	if codec == "hevc" {
		kbps = kbps * 6 / 10
	}
	return kbps
}

// audioKbps is the bitrate of re-encoded sound, in kbit/s.
const audioKbps = 192

// Estimate says how big an export will be, before it runs.
type Estimate struct {
	PresetID string `json:"presetId"`
	// Size is the expected size in bytes. For a re-encoding preset it is
	// about the most the files can take: the encoder aims at a bitrate, and
	// spends less on simple pictures.
	Size int64 `json:"size"`
	// Source is the size of the footage the export reads, in bytes.
	Source int64 `json:"source"`
	// Max is true when Size is an upper limit rather than the likely size.
	Max bool `json:"max"`
}

// SourceSize is how many bytes of the card's files the export covers: the
// whole clip, or the trimmed part's share of each segment.
func SourceSize(c *library.LogicalClip, o Options) int64 {
	if !o.Trimmed() {
		return c.TotalSize
	}
	var n float64
	for _, s := range c.Segments {
		if s.Duration <= 0 {
			continue
		}
		if overlap := min(o.End, s.Offset+s.Duration) - max(o.Start, s.Offset); overlap > 0 {
			n += float64(s.Size) * min(1, overlap/s.Duration)
		}
	}
	return int64(n)
}

// EstimateSize estimates the size of clips exported with p.
func EstimateSize(clips []*library.LogicalClip, p Preset, o Options) Estimate {
	e := Estimate{PresetID: p.ID, Max: !p.copy}
	for _, c := range clips {
		src := SourceSize(c, o)
		e.Source += src
		if p.copy {
			e.Size += src
			continue
		}
		dur := c.TotalDuration
		if o.Trimmed() {
			dur = max(0, min(o.End, dur)-max(0, o.Start))
		}
		fps := 0.0
		if c.Video != nil {
			fps = c.Video.FPS
		}
		kbps := videoBitrate(p.codec, p.Height, outputFPS(fps, o)) + audioKbps
		e.Size += int64(float64(kbps) * 1000 / 8 * dur)
	}
	return e
}

// Args returns ffmpeg's arguments to export a clip whose segments are listed
// in the concat file list, to out.
func Args(c *library.LogicalClip, p Preset, o Options, sp span, list, out string) []string {
	args := []string{
		"-hide_banner", "-nostdin", "-v", "error", "-y",
		"-progress", "pipe:1", "-nostats",
	}
	if sp.ss > 0 {
		// Seeking the input is fast; re-encoding is exact to the frame, and
		// a copy starts at the key frame before, hidden by an edit list.
		args = append(args, "-ss", strconv.FormatFloat(sp.ss, 'f', 3, 64))
	}
	if !p.copy {
		// Decode on the media engine, about twice as fast as on the CPU with
		// the same pictures. ffmpeg falls back to the CPU for footage the
		// hardware cannot decode, and hands over ordinary frames either way,
		// so the filters need not care.
		args = append(args, "-hwaccel", "videotoolbox")
	}
	args = append(args, "-f", "concat", "-safe", "0", "-i", list)
	if o.Trimmed() {
		args = append(args, "-t", strconv.FormatFloat(sp.dur, 'f', 3, 64))
	}
	args = append(args,
		// The picture and the sound: not DJI's cover picture, timecode or
		// telemetry tracks, which players stumble on.
		"-map", "0:v:0", "-map", "0:a:0?", "-dn", "-sn",
		"-map_metadata", "0",
	)
	if p.copy {
		args = append(args, "-c", "copy")
	} else {
		v := c.Video
		fps := 0.0
		if v != nil {
			fps = v.FPS
		}
		tenBit := v != nil && v.BitDepth > 8
		var filters []string
		if f := scaleFilter(v, p.Height); f != "" {
			filters = append(filters, f)
		}
		kbps := videoBitrate(p.codec, p.Height, outputFPS(fps, o))
		switch p.codec {
		case "hevc":
			if tenBit {
				filters = append(filters, "format=p010le")
				// Keep HLG / PQ tagged, so players show the colors as shot.
				// The encoder takes them from the frames, not from
				// -color_trc and the like, which it ignores.
				switch v.Transfer {
				case "arib-std-b67", "smpte2084":
					filters = append(filters, "setparams=color_primaries=bt2020:color_trc="+v.Transfer+":colorspace=bt2020nc")
				}
				args = append(args, "-c:v", "hevc_videotoolbox", "-profile:v", "main10")
			} else {
				filters = append(filters, "format=yuv420p")
				args = append(args, "-c:v", "hevc_videotoolbox", "-profile:v", "main")
			}
			args = append(args, "-tag:v", "hvc1")
		default:
			filters = append(filters, "format=yuv420p")
			args = append(args, "-c:v", "h264_videotoolbox", "-profile:v", "high")
		}
		if len(filters) > 0 {
			args = append(args, "-vf", strings.Join(filters, ","))
		}
		args = append(args,
			"-b:v", fmt.Sprintf("%dk", kbps),
			"-maxrate", fmt.Sprintf("%dk", kbps*3/2),
			"-bufsize", fmt.Sprintf("%dk", kbps*2),
			// Use the software encoder where the hardware one is missing.
			"-allow_sw", "1",
			"-c:a", "aac", "-b:a", fmt.Sprintf("%dk", audioKbps),
		)
		if !o.KeepFrameRate {
			// 120 fps becomes 60 fps by dropping every other picture.
			args = append(args, "-fpsmax", strconv.Itoa(MaxFPS))
		}
	}
	return append(args, "-movflags", "+faststart", "-f", "mp4", out)
}

// ConcatList writes ffmpeg's concat list of segments.
func ConcatList(segs []library.VideoSegment, path string) error {
	var b strings.Builder
	b.WriteString("ffconcat version 1.0\n")
	for _, s := range segs {
		b.WriteString("file '" + strings.ReplaceAll(s.Path, "'", `'\''`) + "'\n")
	}
	return os.WriteFile(path, []byte(b.String()), 0o600)
}

// Run exports c to out with p, calling progress with the fraction done.
// The file appears at out only when complete: a failed or canceled export
// leaves nothing behind.
func Run(ctx context.Context, tools ff.Tools, c *library.LogicalClip, p Preset, o Options, out string, progress func(float64)) error {
	if tools.FFmpeg == "" {
		return errors.New("未找到 ffmpeg")
	}
	if len(c.Segments) == 0 {
		return errors.New("这段视频没有可导出的分段")
	}
	sp, err := o.span(c)
	if err != nil {
		return err
	}
	tmpDir, err := os.MkdirTemp("", "dji-export-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	list := filepath.Join(tmpDir, "segments.ffconcat")
	if err := ConcatList(sp.segs, list); err != nil {
		return err
	}
	partial := filepath.Join(filepath.Dir(out), "."+filepath.Base(out)+".partial")
	defer os.Remove(partial)

	cmd := exec.CommandContext(ctx, tools.FFmpeg, Args(c, p, o, sp, list, partial)...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	sc := bufio.NewScanner(stdout)
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), "=")
		if k != "out_time_us" || progress == nil || sp.dur <= 0 {
			continue
		}
		if us, err := strconv.ParseFloat(v, 64); err == nil && us >= 0 {
			progress(min(1, us/1e6/sp.dur))
		}
	}
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if i := strings.LastIndex(msg, "\n"); i >= 0 && len(msg) > 400 {
			msg = msg[i+1:]
		}
		return fmt.Errorf("ffmpeg: %v: %s", err, msg)
	}
	if progress != nil {
		progress(1)
	}
	return os.Rename(partial, out)
}

// FreeName returns path, or path with " 2", " 3"… before its extension when
// a file of that name exists.
func FreeName(path string) string {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return path
	}
	ext := filepath.Ext(path)
	stem := strings.TrimSuffix(path, ext)
	for i := 2; ; i++ {
		p := fmt.Sprintf("%s %d%s", stem, i, ext)
		if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
			return p
		}
	}
}
