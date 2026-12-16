package library

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dji-preview/internal/ff"
)

func TestParseDJIName(t *testing.T) {
	loc := time.UTC
	tests := []struct {
		name     string
		ok       bool
		recNo    int
		seg      int
		groupKey string
		time     string
	}{
		{"DJI_20260721225055_0004_D_002.MP4", true, 4, 2, "DJI_20260721225055_0004_D", "2026-07-21 22:50:55"},
		{"DJI_20260721225055_0004_D_025.LRF", true, 4, 25, "DJI_20260721225055_0004_D", "2026-07-21 22:50:55"},
		{"DJI_20261202230243_0017_D.JPG", true, 17, 1, "DJI_20261202230243_0017_D", "2026-12-02 23:02:43"},
		{"dji_20260720163449_0003_d_001.mp4", true, 3, 1, "dji_20260720163449_0003_d", "2026-07-20 16:34:49"},
		{"DJI_0001.MP4", false, 0, 1, "DJI_0001", ""},
		{"GX010123.MP4", false, 0, 1, "GX010123", ""},
		{"DJI_2026072122505X_0004_D_001.MP4", false, 0, 1, "DJI_2026072122505X_0004_D_001", ""},
	}
	for _, tt := range tests {
		n := ParseDJIName(tt.name, loc)
		if n.OK != tt.ok || n.RecordNo != tt.recNo || n.SegIndex != tt.seg || n.GroupKey != tt.groupKey {
			t.Errorf("%s: got %+v", tt.name, n)
		}
		if tt.ok && n.RecordTime.Format("2006-01-02 15:04:05") != tt.time {
			t.Errorf("%s: time %v", tt.name, n.RecordTime)
		}
	}
}

// fakeProber returns durations from a map of base names; unknown files fail.
type fakeProber map[string]float64

func (f fakeProber) Probe(_ context.Context, path string) (ff.ProbeResult, error) {
	d, ok := f[filepath.Base(path)]
	if !ok {
		return ff.ProbeResult{}, errors.New("corrupt " + filepath.Base(path))
	}
	return ff.ProbeResult{Duration: d}, nil
}

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScanGroupsSegments(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "DCIM", "DJI_001")
	files := []string{
		// Recording 0004: three segments, written out of order.
		"DJI_20260721225055_0004_D_003.MP4",
		"DJI_20260721225055_0004_D_001.MP4",
		"DJI_20260721225055_0004_D_002.MP4",
		"DJI_20260721225055_0004_D_001.LRF",
		"DJI_20260721225055_0004_D_002.LRF",
		"DJI_20260721225055_0004_D_003.LRF",
		"DJI_20260721225055_0004_D_001.SRT",
		// Recording 0003: single segment, no proxy.
		"DJI_20260720163449_0003_D_001.MP4",
		// Recording 0010: segment 002 lost.
		"DJI_20261202220129_0010_D_001.MP4",
		"DJI_20261202220129_0010_D_003.MP4",
		// Recording 0005: a corrupt file that cannot be probed.
		"DJI_20260722001757_0005_D_001.MP4",
		// AppleDouble junk and hidden folders are ignored.
		"._DJI_20260721225055_0004_D_001.MP4",
		"._DJI_20260721225055_0004_D_001.LRF",
		// Photos.
		"DJI_20260720131943_0001_D_013.JPG",
		"DJI_20261202230243_0017_D.JPG",
		"DJI_20261202230243_0017_D.DNG",
		// A non-DJI video.
		"clip.mp4",
	}
	for _, f := range files {
		touch(t, filepath.Join(dir, f))
	}
	touch(t, filepath.Join(root, ".Trashes", "DJI_20260101000000_0099_D_001.MP4"))
	// A later segment of 0004 rolled into the next folder.
	touch(t, filepath.Join(root, "DCIM", "DJI_002", "DJI_20260721225055_0004_D_004.MP4"))

	prober := fakeProber{
		"DJI_20260721225055_0004_D_001.MP4": 180.99,
		"DJI_20260721225055_0004_D_002.MP4": 180.01,
		"DJI_20260721225055_0004_D_003.MP4": 180.0,
		"DJI_20260721225055_0004_D_004.MP4": 42.5,
		"DJI_20260720163449_0003_D_001.MP4": 130.86,
		"DJI_20261202220129_0010_D_001.MP4": 60,
		"DJI_20261202220129_0010_D_003.MP4": 30,
		"clip.mp4":                          10,
	}
	var progressCalls int
	lib, err := Scan(context.Background(), root, Options{
		Prober:   prober,
		Location: time.UTC,
		Progress: func(done, total int) { progressCalls++ },
	})
	if err != nil {
		t.Fatal(err)
	}
	if progressCalls != 9 {
		t.Errorf("progress calls = %d, want 9", progressCalls)
	}

	byRec := map[int]LogicalClip{}
	var other *LogicalClip
	for i, c := range lib.Clips {
		if c.RecordNo == 0 {
			other = &lib.Clips[i]
		} else {
			byRec[c.RecordNo] = c
		}
	}
	if len(lib.Clips) != 4 {
		t.Fatalf("got %d clips, want 4 (0003, 0004, 0010, clip.mp4): %+v", len(lib.Clips), lib.Clips)
	}

	c4 := byRec[4]
	if len(c4.Segments) != 4 {
		t.Fatalf("0004 has %d segments, want 4", len(c4.Segments))
	}
	for i, s := range c4.Segments {
		if s.SeqNum != i+1 {
			t.Errorf("0004 segment %d has SeqNum %d", i, s.SeqNum)
		}
	}
	if got := c4.TotalDuration; got < 583.49 || got > 583.51 {
		t.Errorf("0004 total duration = %v", got)
	}
	if c4.Segments[1].Offset != 180.99 || c4.Segments[2].Offset != 180.99+180.01 {
		t.Errorf("offsets %v %v", c4.Segments[1].Offset, c4.Segments[2].Offset)
	}
	if c4.Title != "2026-07-21 22:50:55" {
		t.Errorf("title %q", c4.Title)
	}
	if c4.HasLRF {
		t.Error("0004 should not report HasLRF: segment 004 has no proxy")
	}
	if c4.Segments[0].LRFPath == "" || c4.Segments[0].SRTPath == "" || c4.Segments[1].SRTPath != "" {
		t.Errorf("companions wrong: %+v", c4.Segments[:2])
	}
	if strings.HasPrefix(filepath.Base(c4.Segments[0].LRFPath), "._") {
		t.Error("AppleDouble LRF picked as companion")
	}

	if c3 := byRec[3]; len(c3.Segments) != 1 || c3.HasLRF {
		t.Errorf("0003: %+v", c3)
	}
	if c10 := byRec[10]; len(c10.Segments) != 2 || c10.TotalDuration != 90 {
		t.Errorf("0010: %+v", c10)
	}
	if _, ok := byRec[5]; ok {
		t.Error("corrupt 0005 should be left out")
	}
	if _, ok := byRec[99]; ok {
		t.Error("hidden .Trashes folder was scanned")
	}
	if other == nil || other.Segments[0].FileName != "clip.mp4" {
		t.Errorf("non-DJI clip missing: %+v", other)
	}

	// Sorted by start time.
	for i := 1; i < len(lib.Clips); i++ {
		if lib.Clips[i-1].StartTime > lib.Clips[i].StartTime {
			t.Errorf("clips not sorted by time")
		}
	}

	if len(lib.Photos) != 2 {
		t.Fatalf("photos = %+v", lib.Photos)
	}
	if lib.Photos[0].RecordNo != 1 || lib.Photos[1].RecordNo != 17 || lib.Photos[1].RawPath == "" {
		t.Errorf("photos = %+v", lib.Photos)
	}

	joined := strings.Join(lib.Warnings, "\n")
	if !strings.Contains(joined, "missing segment(s) 002") {
		t.Errorf("no gap warning: %q", joined)
	}
	if !strings.Contains(joined, "corrupt DJI_20260722001757_0005_D_001.MP4") {
		t.Errorf("no probe warning: %q", joined)
	}
}

func TestScanMissingRoot(t *testing.T) {
	if _, err := Scan(context.Background(), filepath.Join(t.TempDir(), "nope"), Options{}); err == nil {
		t.Fatal("expected error")
	}
}
