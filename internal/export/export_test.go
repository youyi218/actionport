package export

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"dji-preview/internal/ff"
	"dji-preview/internal/library"
)

func TestScaleFilter(t *testing.T) {
	for _, c := range []struct {
		w, h, target int
		want         string
	}{
		{3840, 2160, 1080, "scale=-2:1080"},
		{1920, 1080, 1080, ""},
		{1280, 720, 1080, ""}, // never upscaled
		{2160, 3840, 1080, "scale=1080:-2"},
		{2688, 1512, 720, "scale=-2:720"},
	} {
		got := scaleFilter(&ff.VideoInfo{Width: c.w, Height: c.h}, c.target)
		if got != c.want {
			t.Errorf("%dx%d → %d: %q, want %q", c.w, c.h, c.target, got, c.want)
		}
	}
}

func TestFileName(t *testing.T) {
	c := &library.LogicalClip{Title: "2026-12-10 10:15:00", RecordNo: 1}
	p, _ := Find("h264-1080")
	if got := FileName(c, p, Options{}); got != "DJI_20261210_101500_0001_1080p.mp4" {
		t.Errorf("FileName = %q", got)
	}
	c.Video = &ff.VideoInfo{Width: 1280, Height: 720}
	if got := FileName(c, p, Options{}); got != "DJI_20261210_101500_0001_720p.mp4" {
		t.Errorf("FileName of 720p footage = %q", got)
	}
	hevc, _ := Find("hevc-1080")
	c.Video = &ff.VideoInfo{Width: 3840, Height: 2160}
	if got := FileName(c, hevc, Options{}); got != "DJI_20261210_101500_0001_1080p_HEVC.mp4" {
		t.Errorf("FileName of 4K footage = %q", got)
	}
}

func TestSpan(t *testing.T) {
	c := &library.LogicalClip{TotalDuration: 25, Segments: []library.VideoSegment{
		{Path: "a", Offset: 0, Duration: 10},
		{Path: "b", Offset: 10, Duration: 10},
		{Path: "c", Offset: 20, Duration: 5},
	}}
	for _, tc := range []struct {
		o     Options
		paths string
		ss    float64
		dur   float64
		err   bool
	}{
		{Options{}, "abc", 0, 25, false},
		{Options{Start: 2, End: 8}, "a", 2, 6, false},
		{Options{Start: 12, End: 22}, "bc", 2, 10, false},
		{Options{Start: 5, End: 30}, "abc", 5, 20, false}, // end clamped
		{Options{Start: 10, End: 10.2}, "", 0, 0, true},   // too short
	} {
		sp, err := tc.o.span(c)
		if (err != nil) != tc.err {
			t.Errorf("%+v: err %v", tc.o, err)
			continue
		}
		var paths string
		for _, s := range sp.segs {
			paths += s.Path
		}
		if paths != tc.paths || sp.ss != tc.ss || sp.dur != tc.dur {
			t.Errorf("%+v: segs %q ss %v dur %v, want %q %v %v", tc.o, paths, sp.ss, sp.dur, tc.paths, tc.ss, tc.dur)
		}
	}
	p, _ := Find("h264-720")
	c.Title, c.RecordNo = "2026-12-10 10:15:00", 1
	if got := FileName(c, p, Options{Start: 12.4, End: 75}); got != "DJI_20261210_101500_0001_00m12s-00m25s_720p.mp4" {
		t.Errorf("trimmed FileName = %q", got)
	}
}

func TestEstimateSize(t *testing.T) {
	c := &library.LogicalClip{
		TotalDuration: 20, TotalSize: 120e6,
		Video: &ff.VideoInfo{Width: 2688, Height: 1512, FPS: 59.94},
		Segments: []library.VideoSegment{
			{Offset: 0, Duration: 10, Size: 80e6},
			{Offset: 10, Duration: 10, Size: 40e6},
		},
	}
	for _, tc := range []struct {
		id           string
		o            Options
		size, source int64
	}{
		// (10800 + 192) kbit/s for 20 s
		{"hevc-1080", Options{}, 27_480_000, 120e6},
		{"h264-1080", Options{}, 45_480_000, 120e6},
		{"original", Options{}, 120e6, 120e6},
		// Half of the first segment and half of the second.
		{"hevc-1080", Options{Start: 5, End: 15}, 13_740_000, 60e6},
		{"original", Options{Start: 5, End: 15}, 60e6, 60e6},
		{"original", Options{Start: 15, End: 99}, 20e6, 20e6}, // end clamped
	} {
		p, _ := Find(tc.id)
		got := EstimateSize([]*library.LogicalClip{c}, p, tc.o)
		if got.Size != tc.size || got.Source != tc.source || got.Max != (tc.id != "original") {
			t.Errorf("%s %+v: %+v, want size %d source %d", tc.id, tc.o, got, tc.size, tc.source)
		}
	}
	p, _ := Find("h264-720")
	one := EstimateSize([]*library.LogicalClip{c}, p, Options{})
	two := EstimateSize([]*library.LogicalClip{c, c}, p, Options{})
	if two.Size != 2*one.Size || two.Source != 2*one.Source {
		t.Errorf("two clips %+v, one %+v", two, one)
	}
}

func TestArgsHardwareDecode(t *testing.T) {
	c := &library.LogicalClip{Video: &ff.VideoInfo{Width: 2688, Height: 1512, FPS: 59.94, BitDepth: 8}}
	for _, p := range Presets {
		args := Args(c, p, Options{}, span{}, "list", "out")
		hw, in := slices.Index(args, "-hwaccel"), slices.Index(args, "-i")
		if p.copy != (hw < 0) || hw > in {
			t.Errorf("%s: -hwaccel at %d, -i at %d", p.ID, hw, in)
		}
	}
}

func TestFreeName(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.mp4")
	if FreeName(p) != p {
		t.Fatal("free name changed")
	}
	os.WriteFile(p, nil, 0o644)
	if got := FreeName(p); got != filepath.Join(dir, "a 2.mp4") {
		t.Errorf("FreeName = %q", got)
	}
}

// TestRun exports two real segments with every preset; it needs ffmpeg.
func TestRun(t *testing.T) {
	// tools makes the sample clips, with encoders the app's own ffmpeg
	// lacks; app exports them. DJI_FFMPEG_DIR=resources/darwin-arm64/bin
	// tests the ffmpeg the app ships with.
	tools := ff.Locate()
	if !tools.OK() {
		t.Skip("ffmpeg not installed")
	}
	app := tools
	if dir := os.Getenv("DJI_FFMPEG_DIR"); dir != "" {
		if app = ff.LocateIn(dir); app.FFmpeg != filepath.Join(dir, "ffmpeg") {
			t.Fatalf("no ffmpeg in %s", dir)
		}
	}
	if testing.Short() {
		t.Skip("encodes video")
	}
	dir := t.TempDir()
	// A name with a quote checks the concat list's escaping.
	src := filepath.Join(dir, "card's")
	os.MkdirAll(src, 0o755)
	var segs []library.VideoSegment
	offset := 0.0
	for i, d := range []string{"2", "1.5"} {
		path := filepath.Join(src, "DJI_20261210101500_0001_D_00"+string(rune('1'+i))+".MP4")
		out, err := exec.Command(tools.FFmpeg, "-v", "error", "-y",
			"-f", "lavfi", "-i", "testsrc2=size=2560x1440:rate=30",
			"-f", "lavfi", "-i", "sine=frequency=440",
			"-t", d, "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", path).CombinedOutput()
		if err != nil {
			t.Fatalf("make segment: %v: %s", err, out)
		}
		r, err := tools.Probe(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		segs = append(segs, library.VideoSegment{Path: path, Duration: r.Duration, Offset: offset, Video: r.Video})
		offset += r.Duration
	}
	clip := &library.LogicalClip{Title: "2026-12-10 10:15:00", Segments: segs, TotalDuration: offset, Video: segs[0].Video}

	for _, p := range Presets {
		t.Run(p.ID, func(t *testing.T) {
			out := filepath.Join(dir, FileName(clip, p, Options{}))
			var last float64
			if err := Run(context.Background(), app, clip, p, Options{}, out, func(f float64) { last = f }); err != nil {
				t.Fatal(err)
			}
			if last != 1 {
				t.Errorf("last progress %v, want 1", last)
			}
			r, err := app.Probe(context.Background(), out)
			if err != nil {
				t.Fatal(err)
			}
			if d := r.Duration - clip.TotalDuration; d < -0.2 || d > 0.2 {
				t.Errorf("duration %.2f, want %.2f", r.Duration, clip.TotalDuration)
			}
			wantH := map[string]int{"h264-1080": 1080, "hevc-1080": 1080, "h264-720": 720, "original": 1440}[p.ID]
			wantCodec := map[string]string{"hevc-1080": "hevc", "original": "h264"}[p.ID]
			if wantCodec == "" {
				wantCodec = "h264"
			}
			if r.Video == nil || r.Video.Height != wantH || r.Video.Codec != wantCodec {
				t.Errorf("video %+v, want %s height %d", r.Video, wantCodec, wantH)
			}
			if p.ID == "hevc-1080" && r.Video.Tag != "hvc1" {
				t.Errorf("HEVC tagged %q: QuickTime needs hvc1", r.Video.Tag)
			}
			leftovers, _ := filepath.Glob(filepath.Join(dir, ".*partial"))
			if len(leftovers) > 0 {
				t.Errorf("partial files left: %v", leftovers)
			}
		})
	}

	t.Run("cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		out := filepath.Join(dir, "canceled.mp4")
		p, _ := Find("h264-1080")
		if err := Run(ctx, app, clip, p, Options{}, out, nil); err == nil {
			t.Fatal("canceled export succeeded")
		}
		if _, err := os.Stat(out); err == nil {
			t.Error("canceled export left a file")
		}
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".partial") {
				t.Errorf("left %s", e.Name())
			}
		}
	})

	t.Run("hlg-10bit", func(t *testing.T) {
		path := filepath.Join(src, "hlg.MP4")
		out, err := exec.Command(tools.FFmpeg, "-v", "error", "-y",
			"-f", "lavfi", "-i", "testsrc2=size=3840x2160:rate=30", "-t", "1",
			"-vf", "format=yuv420p10le,setparams=color_primaries=bt2020:color_trc=arib-std-b67:colorspace=bt2020nc",
			"-c:v", "libx265", "-x265-params", "log-level=error", "-tag:v", "hvc1", path).CombinedOutput()
		if err != nil {
			t.Fatalf("make segment: %v: %s", err, out)
		}
		r, err := tools.Probe(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		if r.Video.Transfer != "arib-std-b67" {
			t.Fatalf("test source is not tagged HLG: %+v", *r.Video)
		}
		c := &library.LogicalClip{Title: "hlg", TotalDuration: r.Duration, Video: r.Video,
			Segments: []library.VideoSegment{{Path: path, Duration: r.Duration, Video: r.Video}}}
		p, _ := Find("hevc-1080")
		dst := filepath.Join(dir, "hlg_out.mp4")
		if err := Run(context.Background(), app, c, p, Options{}, dst, nil); err != nil {
			t.Fatal(err)
		}
		got, err := app.Probe(context.Background(), dst)
		if err != nil {
			t.Fatal(err)
		}
		if v := got.Video; v.BitDepth != 10 || v.Transfer != "arib-std-b67" || v.Height != 1080 {
			t.Errorf("HLG export %+v: want 10-bit HLG 1080p", *v)
		}
	})

	t.Run("120fps", func(t *testing.T) {
		path := filepath.Join(src, "fast.MP4")
		out, err := exec.Command(tools.FFmpeg, "-v", "error", "-y",
			"-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=120", "-t", "1",
			"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", path).CombinedOutput()
		if err != nil {
			t.Fatalf("make segment: %v: %s", err, out)
		}
		r, err := tools.Probe(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		c := &library.LogicalClip{Title: "fast", TotalDuration: r.Duration, Video: r.Video,
			Segments: []library.VideoSegment{{Path: path, Duration: r.Duration, Video: r.Video}}}
		p, _ := Find("h264-1080")
		for _, tc := range []struct {
			opts Options
			want float64
		}{{Options{}, 60}, {Options{KeepFrameRate: true}, 120}} {
			dst := filepath.Join(dir, fmt.Sprintf("fast_%v.mp4", tc.opts.KeepFrameRate))
			if err := Run(context.Background(), app, c, p, tc.opts, dst, nil); err != nil {
				t.Fatal(err)
			}
			got, err := app.Probe(context.Background(), dst)
			if err != nil {
				t.Fatal(err)
			}
			if got.Video.FPS != tc.want {
				t.Errorf("%+v: exported at %v fps, want %v", tc.opts, got.Video.FPS, tc.want)
			}
		}
	})

	// 1.0 s to 3.0 s crosses from the first segment (2 s) into the second.
	for _, id := range []string{"h264-720", "original"} {
		t.Run("trim-"+id, func(t *testing.T) {
			p, _ := Find(id)
			o := Options{Start: 1, End: 3}
			out := filepath.Join(dir, "trim_"+FileName(clip, p, o))
			if err := Run(context.Background(), app, clip, p, o, out, nil); err != nil {
				t.Fatal(err)
			}
			r, err := app.Probe(context.Background(), out)
			if err != nil {
				t.Fatal(err)
			}
			if d := r.Duration - 2; d < -0.1 || d > 0.15 {
				t.Errorf("trimmed duration %.3f, want 2", r.Duration)
			}
		})
	}
}
