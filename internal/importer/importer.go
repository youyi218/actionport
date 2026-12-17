// Package importer copies a card's footage to the computer, into one folder
// per shooting day, and checks every copy against the card. It only ever
// reads the card.
package importer

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"dji-preview/internal/library"
)

// indexDir holds copies of the camera's own database, which has the
// favorites marked on the camera.
const indexDir = "相机索引"

var (
	videoExts = map[string]bool{".mp4": true, ".mov": true}
	photoExts = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".heic": true, ".dng": true}
)

// Count is a number of recordings, photos and files, and their size.
type Count struct {
	Videos int   `json:"videos"`
	Photos int   `json:"photos"`
	Files  int   `json:"files"`
	Size   int64 `json:"size"`
}

// Plan is what an import would do.
type Plan struct {
	Source string `json:"source"`
	Dest   string `json:"dest"`
	// Total is what the card has: New is not imported yet, Done is already
	// in Dest, and Missing was imported before but is no longer there.
	Total   Count `json:"total"`
	New     Count `json:"new"`
	Done    Count `json:"done"`
	Missing Count `json:"missing"`
	// Unchecked is the part of Done that was not imported by this app: a
	// file of the same name and size is in Dest, but no one compared them.
	Unchecked Count `json:"unchecked"`
	// Days are the shooting days of what is new, as in "2026-07-20".
	Days []string `json:"days"`
	// Free is the space left for Dest, in bytes.
	Free int64 `json:"free"`
}

// Progress reports a running import.
type Progress struct {
	File string `json:"file"`
	// Checking is true while a copy is read back and compared.
	Checking bool `json:"checking"`
	// Copied of ToCopy bytes are on the computer.
	Copied int64 `json:"copied"`
	ToCopy int64 `json:"toCopy"`
	// Fraction is how much of the whole work, checks included, is done.
	Fraction float64 `json:"fraction"`
}

// Options tune an import.
type Options struct {
	// Again copies files that were imported before and deleted since.
	Again bool `json:"again"`
}

// Result reports an import.
type Result struct {
	Canceled bool   `json:"canceled"`
	Dest     string `json:"dest"`
	// Copied was copied and checked now; Done was there already; Missing was
	// imported before, has been deleted since and was left out.
	Copied  Count `json:"copied"`
	Done    Count `json:"done"`
	Missing Count `json:"missing"`
	// Failed has a message for each file that could not be imported.
	Failed []string `json:"failed"`
	// Stopped says why the import ended early, such as a removed card, or "".
	Stopped string `json:"stopped"`
	// Complete is true when every file on the card is in Dest, or was there
	// and then deleted by the user (Missing).
	Complete bool `json:"complete"`
}

// file is one file on the card.
type file struct {
	path    string
	name    string
	size    int64
	modTime time.Time
	key     string // identifies it in the manifest
	item    string // the recording or photo it is, or "" for other files
	video   bool
}

// group is the files that share a name apart from the extension, such as a
// video with its proxy. They stay together.
type group struct {
	day   string
	sub   string // folders below the day's, for panoramas and the like
	files []file
}

// state is what is known about a file before its contents are compared.
type state int

const (
	isNew     state = iota
	isDone          // imported, and the copy is untouched
	isMissing       // imported, but the copy is gone
	isThere         // a file of that name and size is there: compare it
)

// scan lists every file below source. Folders and files that cannot be read
// are returned as problems.
func scan(ctx context.Context, source string) (groups []*group, problems []string, err error) {
	byStem := map[string]*group{}
	var order []string
	err = filepath.WalkDir(source, func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if path == source {
				return err
			}
			problems = append(problems, "无法读取 "+err.Error())
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		// Hidden files are macOS's own: "._x", .DS_Store, .Trashes.
		if strings.HasPrefix(d.Name(), ".") && path != source {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		st, err := d.Info()
		if err != nil {
			problems = append(problems, "无法读取 "+err.Error())
			return nil
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		f := file{path: path, name: d.Name(), size: st.Size(), modTime: st.ModTime()}
		ext := strings.ToLower(filepath.Ext(f.name))
		stem := strings.ToLower(strings.TrimSuffix(rel, filepath.Ext(rel)))
		n := library.ParseDJIName(f.name, time.Local)
		// A DJI name has the time of the recording in it. Other names are
		// used again once the camera's counter restarts, so those need the
		// file's date too.
		f.key = fmt.Sprintf("%s|%d", filepath.ToSlash(rel), f.size)
		if !n.OK {
			f.key += fmt.Sprintf("|%d", f.modTime.Unix())
		}
		switch {
		case videoExts[ext]:
			f.video = true
			f.item = filepath.Join(filepath.Dir(rel), n.GroupKey) // all segments are one recording
		case photoExts[ext]:
			f.item = stem
		}

		g := byStem[stem]
		if g == nil {
			g = &group{}
			// DCIM/DJI_001/x goes straight into the day's folder; deeper
			// folders, such as one per panorama, are kept.
			if parts := strings.Split(filepath.Dir(rel), string(filepath.Separator)); len(parts) > 1 {
				g.sub = filepath.Join(parts[1:]...)
			}
			byStem[stem] = g
			order = append(order, stem)
		}
		day := f.modTime.Local()
		if n.OK {
			day = n.RecordTime
		}
		if s := day.Format("2006-01-02"); g.day == "" || s < g.day {
			g.day = s
		}
		g.files = append(g.files, f)
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	for _, stem := range order {
		groups = append(groups, byStem[stem])
	}
	slices.SortStableFunc(groups, func(a, b *group) int { return strings.Compare(a.day, b.day) })
	return groups, problems, nil
}

// target looks things up in the import folder.
type target struct {
	dest string
	man  *manifest
}

// dayDirs returns the names of the folders for day: "2026-07-20", and that
// with anything after it, as the user may rename it "2026-07-20 巴黎".
func (t *target) dayDirs(day string) []string {
	entries, _ := os.ReadDir(t.dest)
	var dirs []string
	for _, e := range entries {
		rest, ok := strings.CutPrefix(e.Name(), day)
		if !ok || !e.IsDir() || rest != "" && rest[0] >= '0' && rest[0] <= '9' {
			continue
		}
		dirs = append(dirs, e.Name())
	}
	return dirs // sorted, so the plain name comes first
}

// find returns what is known about f, and where its copy is if there is one.
func (t *target) find(g *group, f file) (state, string) {
	dirs := t.dayDirs(g.day)
	if r, ok := t.man.Files[f.key]; ok {
		paths := []string{r.Path}
		_, rest, _ := strings.Cut(r.Path, string(filepath.Separator))
		for _, d := range dirs {
			paths = append(paths, filepath.Join(d, rest))
		}
		changed := ""
		for _, p := range paths {
			p = filepath.Join(t.dest, p)
			st, err := os.Stat(p)
			if err != nil {
				continue
			}
			// exFAT rounds times to two seconds.
			if st.Size() == r.Size && st.ModTime().Sub(r.ModTime).Abs() <= 2*time.Second {
				return isDone, p
			}
			changed = p
		}
		if changed == "" {
			return isMissing, ""
		}
	}
	for _, d := range dirs {
		p := filepath.Join(t.dest, d, g.sub, f.name)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Size() == f.size {
			return isThere, p
		}
	}
	return isNew, ""
}

// tally counts files and the distinct recordings and photos among them.
type tally struct {
	c     Count
	items map[string]bool
}

func (t *tally) add(f file) {
	t.c.Files++
	t.c.Size += f.size
	if f.item == "" || t.items[f.item] {
		return
	}
	if t.items == nil {
		t.items = map[string]bool{}
	}
	t.items[f.item] = true
	if f.video {
		t.c.Videos++
	} else {
		t.c.Photos++
	}
}

// MakePlan tells what importing source, a card's DCIM folder, into dest would
// do, without reading any file's contents.
func MakePlan(ctx context.Context, source, dest string) (Plan, error) {
	p := Plan{Source: source, Dest: dest, Days: []string{}}
	if err := check(source, dest); err != nil {
		return p, err
	}
	groups, _, err := scan(ctx, source)
	if err != nil {
		return p, fmt.Errorf("无法读取存储卡：%w", err)
	}
	t := &target{dest: dest, man: loadManifest(dest)}
	var total, fresh, done, missing, unchecked tally
	for _, g := range groups {
		for _, f := range g.files {
			total.add(f)
			switch s, _ := t.find(g, f); s {
			case isNew:
				fresh.add(f)
				if !slices.Contains(p.Days, g.day) {
					p.Days = append(p.Days, g.day)
				}
			case isMissing:
				missing.add(f)
			case isThere:
				done.add(f)
				unchecked.add(f)
			default:
				done.add(f)
			}
		}
	}
	p.Total, p.New, p.Done, p.Missing, p.Unchecked = total.c, fresh.c, done.c, missing.c, unchecked.c
	p.Free, err = FreeSpace(dest)
	if err != nil {
		return p, fmt.Errorf("无法访问目标文件夹：%w", err)
	}
	return p, nil
}

// check refuses folders that cannot work.
func check(source, dest string) error {
	if _, err := os.Stat(source); err != nil {
		return errors.New("找不到存储卡，可能已拔出")
	}
	if !filepath.IsAbs(dest) {
		return errors.New("没有选择目标文件夹")
	}
	// Creating the folder of a volume that is not there would fail, or fill
	// the startup disk instead.
	if rest, ok := strings.CutPrefix(dest, "/Volumes/"); ok {
		name, _, _ := strings.Cut(rest, "/")
		if _, err := os.Stat("/Volumes/" + name); err != nil {
			return fmt.Errorf("目标硬盘「%s」没有连接", name)
		}
	}
	if strings.HasPrefix(source, "/Volumes/") && sameVolume(source, dest) {
		return errors.New("不能导入到存储卡自己里面，请选择电脑或移动硬盘上的文件夹")
	}
	if rel, err := filepath.Rel(source, dest); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
		return errors.New("目标文件夹不能在素材目录里面")
	}
	return nil
}

// errStop ends an import early; its text is for the user.
type errStop struct{ msg string }

func (e errStop) Error() string { return e.msg }

// Run imports source into dest. Files in dest are never overwritten or
// removed. A canceled or stopped import keeps what it finished, and the next
// one goes on from there.
func Run(ctx context.Context, source, dest string, opts Options, progress func(Progress)) (Result, error) {
	res := Result{Dest: dest, Failed: []string{}}
	if err := check(source, dest); err != nil {
		return res, err
	}
	groups, problems, err := scan(ctx, source)
	if err != nil {
		if ctx.Err() != nil {
			res.Canceled = true
			return res, nil
		}
		return res, fmt.Errorf("无法读取存储卡：%w", err)
	}
	res.Failed = append(res.Failed, problems...)
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return res, fmt.Errorf("无法创建目标文件夹：%w", err)
	}

	r := &run{
		ctx: ctx, source: source, opts: opts, send: progress, res: &res,
		target: target{dest: dest, man: loadManifest(dest)},
	}
	for _, g := range groups {
		for _, f := range g.files {
			switch s, _ := r.find(g, f); {
			case s == isNew || s == isMissing && opts.Again:
				r.p.ToCopy += f.size
				r.work += 2 * f.size
			case s == isThere:
				r.work += f.size
			}
		}
	}
	if free, err := FreeSpace(dest); err == nil && free < r.p.ToCopy {
		return res, fmt.Errorf("目标磁盘空间不足：需要 %s，只剩 %s", size(r.p.ToCopy), size(free))
	}

	r.report(true)
	for _, g := range groups {
		if err = r.group(g); err != nil {
			break
		}
		_ = r.man.save(false)
	}
	if err == nil {
		err = r.cameraIndex()
	}
	// Failing to save only costs the next import a full comparison.
	_ = r.man.save(true)
	res.Copied, res.Done, res.Missing = r.copied.c, r.done.c, r.missing.c
	var stop errStop
	switch {
	case ctx.Err() != nil:
		res.Canceled = true
	case errors.As(err, &stop):
		res.Stopped = stop.msg
	case err != nil:
		return res, err
	}
	res.Complete = !res.Canceled && res.Stopped == "" && len(res.Failed) == 0
	return res, nil
}

type run struct {
	target
	ctx    context.Context
	source string
	opts   Options
	res    *Result

	copied, done, missing tally

	p        Progress
	send     func(Progress)
	lastSent time.Time
	work     int64 // bytes to handle: two per byte copied, one per byte compared
	worked   int64
}

func (r *run) report(force bool) {
	if r.send == nil || !force && time.Since(r.lastSent) < 150*time.Millisecond {
		return
	}
	r.lastSent = time.Now()
	r.p.Fraction = 1
	if r.work > 0 {
		r.p.Fraction = min(1, float64(r.worked)/float64(r.work))
	}
	r.send(r.p)
}

// group imports the files of g that are not in the import folder yet.
func (r *run) group(g *group) error {
	var todo []file
	known := "" // the copy of another file of the group
	for _, f := range g.files {
		s, path := r.find(g, f)
		switch {
		case s == isDone:
			r.done.add(f)
			known = path
		case s == isMissing && !r.opts.Again:
			r.missing.add(f)
		default:
			todo = append(todo, f)
		}
	}
	if len(todo) == 0 {
		return nil
	}

	dir, stem := r.place(g, todo, known)
	names, same, err := r.names(dir, stem, todo)
	if err != nil {
		for _, f := range todo {
			if err := r.fail(f, err); err != nil {
				return err
			}
		}
		return nil
	}
	for i, f := range todo {
		dst := filepath.Join(dir, names[i])
		if hash, ok := same[i]; ok {
			r.remember(f, dst, hash)
			r.done.add(f)
			continue
		}
		r.p.File, r.p.Checking = f.name, false
		r.report(false)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return r.fail(f, err)
		}
		hash, err := copyVerified(r.ctx, f, dst, func(n int64, checking bool) {
			r.worked += n
			if !checking {
				r.p.Copied += n
			}
			r.p.Checking = checking
			r.report(false)
		})
		if err != nil {
			if err := r.fail(f, err); err != nil {
				return err
			}
			continue
		}
		r.remember(f, dst, hash)
		r.copied.add(f)
	}
	return nil
}

// place picks the folder for g's files and their name without extension:
// next to a file of the group that is there already, else in the day's folder.
func (r *run) place(g *group, todo []file, known string) (dir, stem string) {
	if known != "" {
		return filepath.Dir(known), strings.TrimSuffix(filepath.Base(known), filepath.Ext(known))
	}
	stem = strings.TrimSuffix(todo[0].name, filepath.Ext(todo[0].name))
	dirs := r.dayDirs(g.day)
	for _, d := range dirs {
		for _, f := range todo {
			if _, err := os.Stat(filepath.Join(r.dest, d, g.sub, f.name)); err == nil {
				return filepath.Join(r.dest, d, g.sub), stem
			}
		}
	}
	if len(dirs) == 0 {
		dirs = []string{g.day}
	}
	return filepath.Join(r.dest, dirs[0], g.sub), stem
}

// names returns what to call files in dir, and the hashes of those that are
// there already with the same contents, by index. When a different file has
// the name, all get " (2)", " (3)"… before the extension.
func (r *run) names(dir, stem string, files []file) ([]string, map[int]string, error) {
next:
	for n := 1; ; n++ {
		names := make([]string, len(files))
		same := map[int]string{}
		for i, f := range files {
			names[i] = stem + filepath.Ext(f.name)
			if n > 1 {
				names[i] = fmt.Sprintf("%s (%d)%s", stem, n, filepath.Ext(f.name))
			}
			path := filepath.Join(dir, names[i])
			st, err := os.Stat(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, nil, err
			}
			if !st.Mode().IsRegular() || st.Size() != f.size {
				continue next
			}
			r.p.File, r.p.Checking = f.name, true
			hash, ok, err := sameContent(r.ctx, f.path, path, func(n int64) {
				r.worked += n
				r.report(false)
			})
			if err != nil {
				return nil, nil, err
			}
			if !ok {
				if n == 1 { // counted on it being the same
					r.p.ToCopy += f.size
					r.work += 2 * f.size
				}
				continue next
			}
			same[i] = hash
		}
		return names, same, nil
	}
}

func (r *run) remember(f file, dst, hash string) {
	st, err := os.Stat(dst)
	if err != nil {
		return
	}
	rel, err := filepath.Rel(r.dest, dst)
	if err != nil {
		return
	}
	r.man.put(f.key, record{Path: rel, Size: f.size, ModTime: st.ModTime(), SHA256: hash, Imported: time.Now()})
}

// fail notes that f could not be imported. It returns an error when there is
// no point in going on with the next file.
func (r *run) fail(f file, err error) error {
	if r.ctx.Err() != nil {
		return r.ctx.Err()
	}
	if _, e := os.Stat(r.source); e != nil {
		return errStop{"存储卡已拔出或断开"}
	}
	if _, e := os.Stat(r.dest); e != nil {
		return errStop{"目标文件夹已无法访问，硬盘可能已断开"}
	}
	if errors.Is(err, syscall.ENOSPC) {
		return errStop{"目标磁盘空间不足"}
	}
	var pe *fs.PathError
	if errors.As(err, &pe) {
		err = pe.Err // the message names the file already
	}
	msg := err.Error()
	switch {
	case errors.Is(err, syscall.EIO):
		msg = "读写出错，存储卡或读卡器可能有问题"
	case errors.Is(err, syscall.EFBIG):
		msg = "目标硬盘的格式不支持这么大的文件"
	case errors.Is(err, os.ErrNotExist):
		msg = "文件已不在卡上"
	}
	r.res.Failed = append(r.res.Failed, f.name+"："+msg)
	return nil
}

// cameraIndex copies the camera's database from MISC, next to DCIM. Each
// version is kept under a name made from its contents.
func (r *run) cameraIndex() error {
	if filepath.Base(r.source) != "DCIM" {
		return nil
	}
	dbs, _ := filepath.Glob(filepath.Join(filepath.Dir(r.source), "MISC", "*.db"))
	for _, path := range dbs {
		name := filepath.Base(path)
		st, err := os.Stat(path)
		if err != nil || strings.HasPrefix(name, ".") {
			continue
		}
		f := file{path: path, name: name, size: st.Size(), modTime: st.ModTime()}
		hash, err := hashFile(r.ctx, path, func(int64) {})
		if err == nil {
			ext := filepath.Ext(name)
			dst := filepath.Join(r.dest, indexDir, fmt.Sprintf("%s-%s%s", strings.TrimSuffix(name, ext), hash[:8], ext))
			if _, e := os.Stat(dst); e == nil {
				continue
			}
			if err = os.MkdirAll(filepath.Dir(dst), 0o755); err == nil {
				_, err = copyVerified(r.ctx, f, dst, func(int64, bool) {})
			}
		}
		if err != nil {
			if err := r.fail(f, err); err != nil {
				return err
			}
		}
	}
	return nil
}

func size(b int64) string {
	return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
}
