package trash

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dji-preview/internal/library"
)

// fakeTrash moves files into dir, failing for names in fail.
func fakeTrash(t *testing.T, dir string, fail map[string]bool) Mover {
	t.Helper()
	return func(path string) (string, error) {
		if fail[filepath.Base(path)] {
			return "", errors.New("permission denied")
		}
		to := filepath.Join(dir, filepath.Base(path))
		return to, os.Rename(path, to)
	}
}

func write(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestTrashAndUndo(t *testing.T) {
	card, bin := t.TempDir(), t.TempDir()
	seg1 := write(t, filepath.Join(card, "A_001.MP4"), "0123456789")
	lrf1 := write(t, filepath.Join(card, "A_001.LRF"), "xx")
	seg2 := write(t, filepath.Join(card, "A_002.MP4"), "01234")
	srt2 := write(t, filepath.Join(card, "A_002.SRT"), "s")
	jpg := write(t, filepath.Join(card, "P.JPG"), "jpg")
	dng := write(t, filepath.Join(card, "P.DNG"), "dngdng")

	clip := library.Item{Clip: &library.LogicalClip{ID: "c", TotalSize: 15, Segments: []library.VideoSegment{
		{Path: seg1, LRFPath: lrf1},
		{Path: seg2, SRTPath: srt2},
	}}}
	photo := library.Item{Photo: &library.Photo{ID: "p", Path: jpg, RawPath: dng}}

	tr := &Trasher{Move: fakeTrash(t, bin, nil)}
	res := tr.Trash([]library.Item{clip, photo})
	if len(res.Removed) != 2 || len(res.Failed) != 0 {
		t.Fatalf("result %+v", res)
	}
	if res.Freed != 10+2+5+1+3+6 {
		t.Errorf("freed %d", res.Freed)
	}
	for _, f := range []string{seg1, lrf1, seg2, srt2, jpg, dng} {
		if exists(f) {
			t.Errorf("%s still on the card", filepath.Base(f))
		}
	}
	if !tr.CanUndo() {
		t.Fatal("nothing to undo")
	}

	back, err := tr.Undo()
	if err != nil || len(back) != 2 {
		t.Fatalf("undo: %v %v", back, err)
	}
	for _, f := range []string{seg1, lrf1, seg2, srt2, jpg, dng} {
		if !exists(f) {
			t.Errorf("%s not restored", filepath.Base(f))
		}
	}
	if tr.CanUndo() {
		t.Error("undo stack not emptied")
	}
	if back, err := tr.Undo(); back != nil || err != nil {
		t.Errorf("second undo: %v %v", back, err)
	}
}

func TestTrashIsAllOrNothingPerItem(t *testing.T) {
	card, bin := t.TempDir(), t.TempDir()
	seg1 := write(t, filepath.Join(card, "A_001.MP4"), "1")
	seg2 := write(t, filepath.Join(card, "A_002.MP4"), "2")
	ok := write(t, filepath.Join(card, "B.JPG"), "3")
	clip := library.Item{Clip: &library.LogicalClip{ID: "a", Segments: []library.VideoSegment{{Path: seg1}, {Path: seg2}}}}
	photo := library.Item{Photo: &library.Photo{ID: "b", Path: ok}}

	tr := &Trasher{Move: fakeTrash(t, bin, map[string]bool{"A_002.MP4": true})}
	res := tr.Trash([]library.Item{clip, photo})
	if len(res.Removed) != 1 || res.Removed[0].ID() != "b" {
		t.Fatalf("removed %+v", res.Removed)
	}
	if len(res.Failed) != 1 || !strings.Contains(res.Failed[0], "A_002.MP4") {
		t.Fatalf("failed %q", res.Failed)
	}
	if !exists(seg1) || !exists(seg2) {
		t.Error("a half-trashed clip was not put back")
	}
	if exists(ok) {
		t.Error("the photo should be in the trash")
	}
}

func TestTrashSkipsMissingFiles(t *testing.T) {
	card, bin := t.TempDir(), t.TempDir()
	jpg := write(t, filepath.Join(card, "P.JPG"), "jpg")
	photo := library.Item{Photo: &library.Photo{ID: "p", Path: jpg, RawPath: filepath.Join(card, "P.DNG")}}
	tr := &Trasher{Move: fakeTrash(t, bin, nil)}
	if res := tr.Trash([]library.Item{photo}); len(res.Removed) != 1 {
		t.Fatalf("%+v", res)
	}
}

func TestUndoDoesNotOverwrite(t *testing.T) {
	card, bin := t.TempDir(), t.TempDir()
	jpg := write(t, filepath.Join(card, "P.JPG"), "old")
	tr := &Trasher{Move: fakeTrash(t, bin, nil)}
	tr.Trash([]library.Item{{Photo: &library.Photo{ID: "p", Path: jpg}}})
	write(t, jpg, "new")
	if _, err := tr.Undo(); err == nil {
		t.Fatal("expected an error")
	}
	if b, _ := os.ReadFile(jpg); string(b) != "new" {
		t.Errorf("overwritten: %q", b)
	}
}

func TestTrashAllMissingLeavesNoUndoBatch(t *testing.T) {
	card, bin := t.TempDir(), t.TempDir()
	photo := library.Item{Photo: &library.Photo{ID: "p", Path: filepath.Join(card, "GONE.JPG")}}
	tr := &Trasher{Move: fakeTrash(t, bin, nil)}
	res := tr.Trash([]library.Item{photo})
	if len(res.Removed) != 1 || res.Freed != 0 {
		t.Fatalf("result %+v", res)
	}
	if tr.CanUndo() {
		t.Error("empty move should not create an undo batch")
	}
}

func TestUndoRequiresPrimaryFiles(t *testing.T) {
	card, bin := t.TempDir(), t.TempDir()
	mp4 := write(t, filepath.Join(card, "A_001.MP4"), "video")
	lrf := write(t, filepath.Join(card, "A_001.LRF"), "proxy")
	clip := library.Item{Clip: &library.LogicalClip{ID: "c", Segments: []library.VideoSegment{{Path: mp4, LRFPath: lrf}}}}
	tr := &Trasher{Move: fakeTrash(t, bin, nil)}
	tr.Trash([]library.Item{clip})

	// Simulate the user emptying the .MP4 from the trash while leaving the .LRF behind.
	if err := os.Remove(filepath.Join(bin, "A_001.MP4")); err != nil {
		t.Fatal(err)
	}
	back, err := tr.Undo()
	if err == nil {
		t.Fatal("expected error for missing mp4")
	}
	if len(back) != 0 {
		t.Errorf("clip with missing primary mp4 should not be restored to library: %+v", back)
	}
	if !exists(lrf) {
		t.Error("lrf should still have been restored")
	}
}
