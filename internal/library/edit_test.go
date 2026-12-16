package library

import "testing"

func TestWithoutAndWith(t *testing.T) {
	lib := &Library{
		Clips: []LogicalClip{
			{ID: "c1", StartTime: 10, TotalSize: 5, Segments: []VideoSegment{{Path: "/a.MP4", LRFPath: "/a.LRF", SRTPath: "/a.SRT"}, {Path: "/b.MP4"}}},
			{ID: "c2", StartTime: 20},
		},
		Photos: []Photo{{ID: "p1", TakenTime: 5, Path: "/p.JPG", RawPath: "/p.DNG"}, {ID: "p2", TakenTime: 6}},
	}

	c1, ok := lib.Find("c1")
	if !ok || c1.Clip == nil || c1.Size() != 5 {
		t.Fatalf("find c1: %+v", c1)
	}
	if got := c1.Files(); len(got) != 4 || got[1] != "/a.LRF" || got[3] != "/b.MP4" {
		t.Errorf("clip files %q", got)
	}
	p1, _ := lib.Find("p1")
	if got := p1.Files(); len(got) != 2 || got[1] != "/p.DNG" {
		t.Errorf("photo files %q", got)
	}
	if _, ok := lib.Find("nope"); ok {
		t.Error("found a missing id")
	}

	less := lib.Without(map[string]bool{"c1": true, "p1": true})
	if len(less.Clips) != 1 || less.Clips[0].ID != "c2" || len(less.Photos) != 1 || less.Photos[0].ID != "p2" {
		t.Fatalf("without: %+v", less)
	}
	if len(lib.Clips) != 2 || lib.Clips[0].ID != "c1" || len(lib.Photos) != 2 {
		t.Fatal("Without changed the original")
	}

	back := less.With([]Item{c1, p1, c1})
	if len(back.Clips) != 2 || back.Clips[0].ID != "c1" || back.Clips[1].ID != "c2" {
		t.Errorf("clips not back in order: %+v", back.Clips)
	}
	if len(back.Photos) != 2 || back.Photos[0].ID != "p1" {
		t.Errorf("photos not back in order: %+v", back.Photos)
	}
}
