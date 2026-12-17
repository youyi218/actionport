package ff

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseProbe(t *testing.T) {
	out := []byte(`{
	  "streams": [{
	    "codec_name": "hevc", "codec_tag_string": "hvc1", "profile": "Main 10",
	    "width": 3840, "height": 2160, "avg_frame_rate": "60000/1001", "r_frame_rate": "60/1",
	    "pix_fmt": "yuv420p10le", "color_transfer": "arib-std-b67",
	    "side_data_list": [{"rotation": -90}]
	  }],
	  "format": {"duration": "61.5", "tags": {"creation_time": "2026-07-21T14:50:55.000000Z"}}
	}`)
	r, err := parseProbe(out)
	if err != nil {
		t.Fatal(err)
	}
	if r.Duration != 61.5 || r.CreationTime.IsZero() {
		t.Errorf("format: %+v", r)
	}
	v := r.Video
	if v == nil {
		t.Fatal("no video info")
	}
	want := VideoInfo{Codec: "hevc", Tag: "hvc1", Profile: "Main 10", Width: 2160, Height: 3840, FPS: 59.94, BitDepth: 10, Transfer: "arib-std-b67"}
	if *v != want {
		t.Errorf("video:\n got %+v\nwant %+v", *v, want)
	}
}

func TestParseProbeNoVideo(t *testing.T) {
	r, err := parseProbe([]byte(`{"streams": [], "format": {"duration": "N/A"}}`))
	if err == nil || r.Video != nil {
		t.Errorf("want no-duration error and no video, got %+v, %v", r, err)
	}
}

func TestBitDepth(t *testing.T) {
	for _, c := range []struct {
		pix, raw string
		want     int
	}{
		{"yuv420p", "", 8},
		{"yuvj420p", "8", 8},
		{"yuv420p10le", "", 10},
		{"yuv422p12be", "", 12},
		{"p010le", "10", 10},
		{"", "", 0},
	} {
		if got := bitDepth(c.pix, c.raw); got != c.want {
			t.Errorf("bitDepth(%q, %q) = %d, want %d", c.pix, c.raw, got, c.want)
		}
	}
}

func TestLocateInPrefersBundled(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got := LocateIn(dir); got.FFmpeg != filepath.Join(dir, "ffmpeg") || got.FFprobe != filepath.Join(dir, "ffprobe") {
		t.Fatalf("bundled tools not used: %+v", got)
	}
	// With one of them missing, both come from the system.
	if err := os.Remove(filepath.Join(dir, "ffprobe")); err != nil {
		t.Fatal(err)
	}
	if got := LocateIn(dir); got.FFmpeg == filepath.Join(dir, "ffmpeg") {
		t.Fatalf("mixed bundled and system tools: %+v", got)
	}
}
