package importer

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var shot = time.Date(2026, 7, 20, 13, 19, 44, 0, time.Local)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, shot, shot); err != nil {
		t.Fatal(err)
	}
}

// card makes a card with a two-segment recording, a photo from the next day
// and the files that go with them.
func card(t *testing.T) (dcim, dest string) {
	root := t.TempDir()
	dcim = filepath.Join(root, "card", "DCIM")
	for name, content := range map[string]string{
		"DJI_001/DJI_20260720131943_0001_D_001.MP4":   "video one",
		"DJI_001/DJI_20260720131943_0001_D_001.LRF":   "proxy one",
		"DJI_001/DJI_20260720131943_0001_D_002.MP4":   "video two",
		"DJI_001/DJI_20260721225055_0002_D.JPG":       "photo",
		"DJI_001/DJI_20260721225055_0002_D.DNG":       "raw photo",
		"DJI_001/notes.xyz":                           "unknown kind",
		"DJI_001/._DJI_20260720131943_0001_D_001.MP4": "apple double",
		"PANORAMA/001_0007/DJI_0001.JPG":              "pano a",
		"PANORAMA/001_0008/DJI_0001.JPG":              "pano b",
	} {
		write(t, filepath.Join(dcim, name), content)
	}
	write(t, filepath.Join(root, "card", "MISC", "AC004.db"), "index")
	return dcim, filepath.Join(root, "dest")
}

func run1(t *testing.T, dcim, dest string, opts Options) Result {
	t.Helper()
	res, err := Run(context.Background(), dcim, dest, opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func tree(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			files = append(files, rel)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestImport(t *testing.T) {
	dcim, dest := card(t)
	before := tree(t, filepath.Dir(dcim))

	p, err := MakePlan(context.Background(), dcim, dest)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Count{Videos: 1, Photos: 3, Files: 8, Size: 65}); p.New != want || p.Total != want {
		t.Errorf("plan: new %+v total %+v, want %+v", p.New, p.Total, want)
	}
	if !slices.Equal(p.Days, []string{"2026-07-20", "2026-07-21"}) || p.Free <= 0 {
		t.Errorf("plan: days %v free %d", p.Days, p.Free)
	}
	if _, err := os.Stat(dest); err == nil {
		t.Error("planning created the folder")
	}

	res := run1(t, dcim, dest, Options{})
	if !res.Complete || res.Copied != p.New || res.Done.Files != 0 {
		t.Errorf("result: %+v", res)
	}
	want := []string{
		manifestName,
		"2026-07-20/001_0007/DJI_0001.JPG",
		"2026-07-20/001_0008/DJI_0001.JPG",
		"2026-07-20/DJI_20260720131943_0001_D_001.LRF",
		"2026-07-20/DJI_20260720131943_0001_D_001.MP4",
		"2026-07-20/DJI_20260720131943_0001_D_002.MP4",
		"2026-07-20/notes.xyz",
		"2026-07-21/DJI_20260721225055_0002_D.DNG",
		"2026-07-21/DJI_20260721225055_0002_D.JPG",
		"相机索引/AC004-1bc04b52.db",
	}
	got := tree(t, dest)
	slices.Sort(got)
	slices.Sort(want)
	// The index's name has a hash of its contents.
	for i, f := range got {
		if strings.HasPrefix(f, indexDir+"/AC004-") && strings.HasSuffix(f, ".db") {
			got[i] = "相机索引/AC004-1bc04b52.db"
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("files:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if s := read(t, filepath.Join(dest, "2026-07-20/001_0008/DJI_0001.JPG")); s != "pano b" {
		t.Errorf("content %q", s)
	}
	if st, _ := os.Stat(filepath.Join(dest, "2026-07-20/notes.xyz")); !st.ModTime().Equal(shot) {
		t.Errorf("time not kept: %v", st.ModTime())
	}
	if !slices.Equal(tree(t, filepath.Dir(dcim)), before) {
		t.Error("the card was changed")
	}
}

func TestImportAgain(t *testing.T) {
	dcim, dest := card(t)
	first := run1(t, dcim, dest, Options{})

	// Nothing new, also after the user names a day.
	if err := os.Rename(filepath.Join(dest, "2026-07-20"), filepath.Join(dest, "2026-07-20 巴黎")); err != nil {
		t.Fatal(err)
	}
	res := run1(t, dcim, dest, Options{})
	if !res.Complete || res.Copied.Files != 0 || res.Done != first.Copied {
		t.Errorf("second import: %+v", res)
	}

	// New footage of that day joins the renamed folder.
	write(t, filepath.Join(dcim, "DJI_001/DJI_20260720180000_0003_D_001.MP4"), "evening")
	// What the user deleted after importing stays deleted…
	gone := filepath.Join(dest, "2026-07-20 巴黎/DJI_20260720131943_0001_D_002.MP4")
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	res = run1(t, dcim, dest, Options{})
	if !res.Complete || res.Copied.Files != 1 || res.Missing.Files != 1 || res.Missing.Videos != 1 {
		t.Errorf("third import: %+v", res)
	}
	if s := read(t, filepath.Join(dest, "2026-07-20 巴黎/DJI_20260720180000_0003_D_001.MP4")); s != "evening" {
		t.Errorf("content %q", s)
	}
	if _, err := os.Stat(filepath.Join(dest, "2026-07-20")); err == nil {
		t.Error("made a second folder for the day")
	}
	// …unless asked for again.
	res = run1(t, dcim, dest, Options{Again: true})
	if res.Copied.Files != 1 || res.Missing.Files != 0 || read(t, gone) != "video two" {
		t.Errorf("import with Again: %+v", res)
	}
}

// Files there without a record, say copied in Finder, are compared: the same
// contents count as imported, others are kept next to the card's.
func TestImportComparesUnknownFiles(t *testing.T) {
	dcim, dest := card(t)
	day := filepath.Join(dest, "2026-07-20")
	write(t, filepath.Join(day, "DJI_20260720131943_0001_D_001.MP4"), "video one")
	write(t, filepath.Join(day, "DJI_20260720131943_0001_D_002.MP4"), "VIDEO TWO") // same size
	write(t, filepath.Join(day, "notes.xyz"), "longer than the card's file")

	// Files the app did not import itself may look done, but are not checked.
	plan, err := MakePlan(context.Background(), dcim, dest)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Unchecked.Files != 2 || plan.Done.Files != 2 {
		t.Errorf("plan: done %+v, unchecked %+v", plan.Done, plan.Unchecked)
	}

	res := run1(t, dcim, dest, Options{})
	if !res.Complete || res.Done.Files != 1 || res.Copied.Files != 7 {
		t.Errorf("result: %+v", res)
	}
	for name, want := range map[string]string{
		"DJI_20260720131943_0001_D_002.MP4":     "VIDEO TWO",
		"DJI_20260720131943_0001_D_002 (2).MP4": "video two",
		"notes.xyz":                             "longer than the card's file",
		"notes (2).xyz":                         "unknown kind",
	} {
		if s := read(t, filepath.Join(day, name)); s != want {
			t.Errorf("%s: %q, want %q", name, s, want)
		}
	}
	// Without the manifest everything is recognized by its contents.
	if err := os.Remove(filepath.Join(dest, manifestName)); err != nil {
		t.Fatal(err)
	}
	n := len(tree(t, dest))
	if res := run1(t, dcim, dest, Options{}); !res.Complete || res.Copied.Files != 0 || len(tree(t, dest)) != n+1 {
		t.Errorf("import without manifest: %+v", res)
	}
}

// A damaged copy that still has its size is not trusted.
func TestImportReplacesNothingDamaged(t *testing.T) {
	dcim, dest := card(t)
	run1(t, dcim, dest, Options{})
	p := filepath.Join(dest, "2026-07-20/notes.xyz")
	if err := os.WriteFile(p, []byte("unknown KIND"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := run1(t, dcim, dest, Options{})
	if res.Copied.Files != 1 || read(t, filepath.Join(dest, "2026-07-20/notes (2).xyz")) != "unknown kind" {
		t.Errorf("result: %+v", res)
	}
}

func TestImportCancel(t *testing.T) {
	dcim, dest := card(t)
	ctx, cancel := context.WithCancel(context.Background())
	res, err := Run(ctx, dcim, dest, Options{}, func(Progress) { cancel() })
	if err != nil || !res.Canceled || res.Complete {
		t.Fatalf("result: %+v, %v", res, err)
	}
	for _, f := range tree(t, dest) {
		if strings.HasSuffix(f, ".partial") {
			t.Errorf("left %s", f)
		}
	}
	if res := run1(t, dcim, dest, Options{}); !res.Complete || res.Copied.Files+res.Done.Files != 8 {
		t.Errorf("going on: %+v", res)
	}
}

func TestImportFailure(t *testing.T) {
	dcim, dest := card(t)
	bad := filepath.Join(dcim, "DJI_001/DJI_20260720131943_0001_D_002.MP4")
	if err := os.Chmod(bad, 0); err != nil {
		t.Fatal(err)
	}
	res := run1(t, dcim, dest, Options{})
	if res.Complete || len(res.Failed) != 1 || !strings.HasPrefix(res.Failed[0], filepath.Base(bad)) || res.Copied.Files != 7 {
		t.Errorf("result: %+v", res)
	}
	// The same goes for a folder that cannot be listed.
	locked := filepath.Join(dcim, "PANORAMA")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(locked, 0o755)
	if res := run1(t, dcim, dest, Options{}); res.Complete || len(res.Failed) != 2 {
		t.Errorf("with a locked folder: %+v", res)
	}
}

func TestImportCardRemoved(t *testing.T) {
	dcim, dest := card(t)
	res, err := Run(context.Background(), dcim, dest, Options{}, func(Progress) {
		_ = os.RemoveAll(dcim)
	})
	if err != nil || res.Complete || res.Stopped == "" {
		t.Errorf("result: %+v, %v", res, err)
	}
}

func TestImportRefuses(t *testing.T) {
	dcim, _ := card(t)
	for _, dest := range []string{"", dcim, filepath.Join(dcim, "backup"), "/Volumes/no-such-disk-here/x"} {
		if _, err := MakePlan(context.Background(), dcim, dest); err == nil {
			t.Errorf("plan into %q allowed", dest)
		}
		if _, err := Run(context.Background(), dcim, dest, Options{}, nil); err == nil {
			t.Errorf("import into %q allowed", dest)
		}
	}
}

func TestCopyVerified(t *testing.T) {
	dir := t.TempDir()
	data := bytes.Repeat([]byte("0123456789"), 1<<20) // several chunks
	path := filepath.Join(dir, "a.MP4")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	src := file{path: path, name: "a.MP4", size: int64(len(data)), modTime: shot}
	dst := filepath.Join(dir, "b.MP4")

	// damage flips a byte of the copy after it was written, n times.
	copyWith := func(n int) (int64, error) {
		var written, total int64
		_, err := copyVerified(context.Background(), src, dst, func(b int64, checking bool) {
			total += b
			if checking {
				return
			}
			if written += b; written == src.size && n > 0 {
				n--
				f, err := os.OpenFile(filepath.Join(dir, ".b.MP4.partial"), os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				if _, err := f.WriteAt([]byte{'X'}, 12345); err != nil {
					t.Fatal(err)
				}
			}
		})
		return total, err
	}
	if _, err := copyWith(2); !errors.Is(err, errVerify) {
		t.Errorf("damaged copy: %v", err)
	}
	if files := tree(t, dir); len(files) != 1 {
		t.Errorf("damaged copy left %v", files)
	}
	total, err := copyWith(1)
	if err != nil || total != 2*src.size {
		t.Errorf("second try: %d, %v", total, err)
	}
	if got, _ := os.ReadFile(dst); !bytes.Equal(got, data) {
		t.Error("contents differ")
	}
}
