package server

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dji-preview/internal/ff"
	"dji-preview/internal/library"
)

func TestMediaRangeAndToken(t *testing.T) {
	dir := t.TempDir()
	mp4 := filepath.Join(dir, "DJI_20260721225055_0004_D_001.MP4")
	lrf := filepath.Join(dir, "DJI_20260721225055_0004_D_001.LRF")
	srt := filepath.Join(dir, "DJI_20260721225055_0004_D_001.SRT")
	os.WriteFile(srt, []byte("1\n00:00:00,000 --> 00:00:00,033\nISO 100\n"), 0o644)
	os.WriteFile(mp4, []byte("0123456789"), 0o644)
	os.WriteFile(lrf, []byte("abcdefghij"), 0o644)
	secret := filepath.Join(dir, "secret.txt")
	os.WriteFile(secret, []byte("nope"), 0o644)

	s, err := Start(ff.Tools{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	seg := library.VideoSegment{ID: "seg1", Path: mp4, LRFPath: lrf, SRTPath: srt}
	s.SetLibrary(&library.Library{Clips: []library.LogicalClip{{ID: "clip1", Segments: []library.VideoSegment{seg}}}})

	get := func(url, rng string) (*http.Response, string) {
		req, _ := http.NewRequest("GET", url, nil)
		if rng != "" {
			req.Header.Set("Range", rng)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}

	resp, body := get(s.BaseURL()+"media/seg1", "bytes=2-4")
	if resp.StatusCode != http.StatusPartialContent || body != "234" {
		t.Errorf("range: %d %q", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "video/mp4" {
		t.Errorf("content type %q", ct)
	}
	resp, body = get(s.BaseURL()+"media/seg1?q=lrf", "bytes=8-")
	if resp.StatusCode != http.StatusPartialContent || body != "ij" || resp.Header.Get("Content-Type") != "video/mp4" {
		t.Errorf("lrf range: %d %q %q", resp.StatusCode, body, resp.Header.Get("Content-Type"))
	}

	resp, body = get(s.BaseURL()+"srt/seg1", "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "ISO 100") || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") {
		t.Errorf("srt: %d %q %q", resp.StatusCode, body, resp.Header.Get("Content-Type"))
	}
	if resp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Error("srt is not readable by the page's fetch")
	}
	if resp, _ := get(s.BaseURL()+"srt/clip1", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("srt of a clip without one: %d", resp.StatusCode)
	}

	wrongToken := strings.Replace(s.BaseURL(), s.token, "deadbeef", 1)
	if resp, _ := get(wrongToken+"media/seg1", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("wrong token served: %d", resp.StatusCode)
	}
	if resp, _ := get(s.BaseURL()+"media/"+library.MakeID(secret), ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unscanned file served: %d", resp.StatusCode)
	}
}
