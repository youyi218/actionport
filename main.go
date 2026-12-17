package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"

	"dji-preview/internal/disk"
	"dji-preview/internal/exif"
	"dji-preview/internal/export"
	"dji-preview/internal/ff"
	"dji-preview/internal/importer"
	"dji-preview/internal/library"
	"dji-preview/internal/server"
	"dji-preview/internal/trash"
)

// Card is what the page calls: it finds cards, scans them, serves their
// media and moves what the user deletes to the trash.
type Card struct {
	tools  ff.Tools
	media  *server.Server
	prober *library.CachedProber
	trash  *trash.Trasher

	mu          sync.Mutex
	lib         *library.Library // the latest scan, minus what was deleted
	libGen      uint64           // incremented each time a scan replaces lib
	scanSeq     int
	scanCancel  context.CancelFunc
	win         *mygo.Window
	confirmItem *mygo.MenuItem
	// opMu keeps deletions and undos one at a time.
	opMu sync.Mutex

	// exportMu allows one export run at a time; exportCancel stops it and
	// exportDone closes once the run has cleaned up.
	exportMu     sync.Mutex
	exportCancel context.CancelFunc
	exportDone   chan struct{}
	exportRoot   string // the folder the running export reads from
	// The same for imports, which can run next to an export.
	importMu     sync.Mutex
	importCancel context.CancelFunc
	importDone   chan struct{}
	// formatMu allows one format at a time; formatting is the card's mount
	// point while it is being formatted, when nothing may start on it.
	formatMu   sync.Mutex
	formatting string

	closingPrompt bool
	sessionEnding bool
}

var (
	// actionEvent delivers menu commands to the page: "undo", "trash",
	// "selectAll", "import" and "format".
	actionEvent = mygo.NewEvent[string]("card:action")
	// confirmTrashEvent tells the page when "删除前确认" is toggled from the menu bar.
	confirmTrashEvent = mygo.NewEvent[bool]("card:confirm-trash")
	// fullScreenEvent tells the page when the window enters (true) or leaves
	// (false) full screen, however that happened.
	fullScreenEvent = mygo.NewEvent[bool]("card:fullscreen")
)

// TrashResult reports a Trash call.
type TrashResult struct {
	// Canceled is true when the user declined the confirmation.
	Canceled bool `json:"canceled"`
	// DontAskAgain is the state of the confirmation's checkbox.
	DontAskAgain bool `json:"dontAskAgain"`
	// Removed are the IDs of the clips and photos now in the trash.
	Removed []string `json:"removed"`
	// Failed has a message for each item left in place.
	Failed []string `json:"failed"`
	// Freed is the bytes moved to the trash.
	Freed int64 `json:"freed"`
	// Library is the library without the removed items.
	Library *library.Library `json:"library"`
}

// UndoResult reports an Undo call.
type UndoResult struct {
	// Restored is how many clips and photos came back; 0 when there was
	// nothing to undo.
	Restored int `json:"restored"`
	// Problem describes files that could not be put back, or "".
	Problem string `json:"problem"`
	// CanUndo tells whether an earlier deletion can still be undone.
	CanUndo bool `json:"canUndo"`
	// Library is the library with the restored items, nil when unchanged.
	Library *library.Library `json:"library"`
}

// Status tells the page whether ffmpeg is available and where media lives.
type Status struct {
	FFmpeg  string `json:"ffmpeg"`
	FFprobe string `json:"ffprobe"`
	// Ready is false when ffmpeg or ffprobe is missing.
	Ready bool `json:"ready"`
	// MediaBase prefixes media URLs: MediaBase + "media/<id>[?q=lrf]" and
	// MediaBase + "thumb/<id>".
	MediaBase string `json:"mediaBase"`
}

// Volume is a mounted volume with a DCIM folder.
type Volume struct {
	Name string `json:"name"`
	Path string `json:"path"` // the DCIM folder
}

// ScanProgress reports ffprobe progress during a scan.
type ScanProgress struct {
	Done  int `json:"done"`
	Total int `json:"total"`
}

// Status returns the tools found and the media server's base URL.
func (c *Card) Status() Status {
	return Status{FFmpeg: c.tools.FFmpeg, FFprobe: c.tools.FFprobe, Ready: c.tools.OK(), MediaBase: c.media.BaseURL()}
}

// Volumes lists mounted volumes under /Volumes that have a DCIM folder.
func (c *Card) Volumes() []Volume {
	entries, err := os.ReadDir("/Volumes")
	if err != nil {
		return []Volume{}
	}
	vols := []Volume{}
	for _, e := range entries {
		dcim := filepath.Join("/Volumes", e.Name(), "DCIM")
		if st, err := os.Stat(dcim); err == nil && st.IsDir() {
			vols = append(vols, Volume{Name: e.Name(), Path: dcim})
		}
	}
	sort.Slice(vols, func(i, j int) bool { return vols[i].Name < vols[j].Name })
	return vols
}

// ChooseDirectory asks for a folder; "" when canceled.
func (c *Card) ChooseDirectory(ctx context.Context) (string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent:    mygo.CallerWindow(ctx),
		Title:     "选择素材目录",
		Directory: true,
	})
	if err != nil || len(paths) == 0 {
		return "", err
	}
	return paths[0], nil
}

// Scan scans dir, folding split recordings into clips, and makes their
// media reachable from the page.
func (c *Card) Scan(ctx context.Context, dir string, progress *mygo.Channel[ScanProgress]) (*library.Library, error) {
	if !c.tools.OK() {
		return nil, errors.New("未找到 ffmpeg / ffprobe，请先执行 brew install ffmpeg")
	}
	// A newer scan supersedes this one: the older one stops reading the
	// card, and its result is never served.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c.mu.Lock()
	if c.scanCancel != nil {
		c.scanCancel()
	}
	c.scanSeq++
	seq := c.scanSeq
	c.scanCancel = cancel
	c.mu.Unlock()

	lib, err := library.Scan(ctx, dir, library.Options{
		Prober:      c.prober,
		Concurrency: 6,
		Progress: func(done, total int) {
			_ = progress.Send(ScanProgress{Done: done, Total: total})
		},
	})
	if err != nil {
		return nil, err
	}
	if err := c.prober.Save(); err != nil {
		log.Printf("probe cache: %v", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if seq != c.scanSeq {
		return nil, context.Canceled
	}
	c.scanCancel = nil
	if c.lib == nil || c.lib.Root != lib.Root {
		// Undo stays within one folder.
		c.trash.Forget()
	}
	c.lib = lib
	c.libGen++
	c.media.SetLibrary(lib)
	return lib, nil
}

// SetConfirmTrash updates the "删除前确认" checkmark in the application menu.
func (c *Card) SetConfirmTrash(confirm bool) {
	c.mu.Lock()
	item := c.confirmItem
	c.mu.Unlock()
	if item != nil {
		item.SetChecked(confirm)
	}
}

// Trash moves the given clips and photos to the trash, with every file that
// belongs to them: all segments of a clip with their .LRF and .SRT files, a
// photo with its .DNG. When confirm is true it first asks the user.
func (c *Card) Trash(ctx context.Context, ids []string, confirm bool) (TrashResult, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()

	c.mu.Lock()
	lib := c.lib
	gen := c.libGen
	c.mu.Unlock()
	if lib == nil {
		return TrashResult{}, errors.New("还没有扫描任何目录")
	}
	if _, err := os.Stat(lib.Root); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return TrashResult{}, errors.New("目录不可访问，存储卡可能已拔出")
		}
		return TrashResult{}, fmt.Errorf("无法访问目录：%w", err)
	}
	var items []library.Item
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		if it, ok := lib.Find(id); ok {
			items = append(items, it)
		}
	}
	if len(items) == 0 {
		return TrashResult{Removed: []string{}, Failed: []string{}, Library: lib}, nil
	}

	res := TrashResult{Removed: []string{}, Failed: []string{}}
	if confirm {
		r, err := mygo.Dialog.Message(confirmOptions(mygo.CallerWindow(ctx), items, lib.Root))
		if err != nil {
			return TrashResult{}, err
		}
		res.DontAskAgain = r.CheckboxChecked
		if r.Button != 0 {
			res.Canceled = true
			res.Library = lib
			return res, nil
		}
		if r.CheckboxChecked {
			c.SetConfirmTrash(false)
		}
	}

	// Abort if another directory was scanned while waiting for confirmation.
	c.mu.Lock()
	if c.libGen != gen {
		cur := c.lib
		c.mu.Unlock()
		res.Canceled = true
		res.Library = cur
		return res, nil
	}
	c.mu.Unlock()

	tr := c.trash.Trash(items)
	res.Failed = append(res.Failed, tr.Failed...)
	res.Freed = tr.Freed
	gone := map[string]bool{}
	for _, it := range tr.Removed {
		gone[it.ID()] = true
		res.Removed = append(res.Removed, it.ID())
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lib != nil {
		if c.lib.Root == lib.Root {
			c.lib = c.lib.Without(gone)
			c.media.SetLibrary(c.lib)
		} else {
			// Directory switched during trash; keep the new directory's undo stack clean.
			c.trash.Forget()
		}
	}
	res.Library = c.lib
	return res, nil
}

// Undo puts the files of the latest deletion back from the trash.
func (c *Card) Undo() (UndoResult, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()

	items, err := c.trash.Undo()
	res := UndoResult{Restored: len(items), CanUndo: c.trash.CanUndo()}
	if err != nil {
		res.Problem = err.Error()
	}
	if len(items) == 0 {
		return res, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lib != nil {
		c.lib = c.lib.With(items)
		c.media.SetLibrary(c.lib)
		res.Library = c.lib
	}
	return res, nil
}

func confirmOptions(parent *mygo.Window, items []library.Item, root string) mygo.MessageOptions {
	var clips, photos, files int
	var size int64
	for _, it := range items {
		if it.Clip != nil {
			clips++
		} else {
			photos++
		}
		for _, f := range it.Files() {
			if st, err := os.Stat(f); err == nil {
				files++
				size += st.Size()
			}
		}
	}
	var what []string
	if clips > 0 {
		what = append(what, fmt.Sprintf("%d 个视频", clips))
	}
	if photos > 0 {
		what = append(what, fmt.Sprintf("%d 张照片", photos))
	}
	msg := fmt.Sprintf("将%s移到废纸篓？", strings.Join(what, "和 "))
	if len(items) == 1 {
		if c := items[0].Clip; c != nil {
			msg = fmt.Sprintf("将视频「%s」移到废纸篓？", c.Title)
		} else {
			msg = fmt.Sprintf("将照片「%s」移到废纸篓？", items[0].Photo.FileName)
		}
	}
	detail := fmt.Sprintf("共 %d 个文件，%s（含分段、.LRF 代理、.SRT 和 .DNG 文件）。可以按 ⌘Z 撤销，或从废纸篓中找回。", files, formatSize(size))
	if strings.HasPrefix(root, "/Volumes/") {
		detail += "\n清空废纸篓后才会释放存储卡空间。"
	}
	return mygo.MessageOptions{
		Parent:             parent,
		Type:               mygo.MessageWarning,
		Message:            msg,
		Detail:             detail,
		Buttons:            []string{"移到废纸篓", "取消"},
		DefaultButton:      0,
		CancelButton:       1,
		DestructiveButtons: []int{0},
		CheckboxLabel:      "不再询问",
	}
}

func formatSize(b int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	v := float64(b)
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if i == 0 || v >= 100 {
		return fmt.Sprintf("%.0f %s", v, units[i])
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

// SetFullScreen puts the calling window in or out of full screen.
func (c *Card) SetFullScreen(ctx context.Context, on bool) {
	w := mygo.CallerWindow(ctx)
	if w == nil {
		c.mu.Lock()
		w = c.win
		c.mu.Unlock()
	}
	if w != nil && w.IsFullScreen() != on {
		w.SetFullScreen(on)
	}
}

// IsFullScreen reports whether the calling window is in full screen.
func (c *Card) IsFullScreen(ctx context.Context) bool {
	w := mygo.CallerWindow(ctx)
	return w != nil && w.IsFullScreen()
}

// ExportProgress reports an export run: which clip of how many, and how far
// along that clip is, from 0 to 1.
type ExportProgress struct {
	Index    int     `json:"index"`
	Count    int     `json:"count"`
	Title    string  `json:"title"`
	Fraction float64 `json:"fraction"`
}

// ExportResult reports an export run.
type ExportResult struct {
	// Canceled is true when the user closed the save dialog or stopped the
	// run; Files then lists what was finished before.
	Canceled bool `json:"canceled"`
	// Files are the exported files.
	Files []string `json:"files"`
	// Size is how big Files are together, and SourceSize how big the footage
	// they were made from is, in bytes.
	Size       int64 `json:"size"`
	SourceSize int64 `json:"sourceSize"`
	// Failed has a message for each clip that could not be exported.
	Failed []string `json:"failed"`
}

// exportDirForTests, set only in e2e builds, replaces the save and folder
// dialogs of Export with this folder.
var exportDirForTests string

// ExportPresets lists the formats clips can be exported to, the default first.
func (c *Card) ExportPresets() []export.Preset {
	return export.Presets
}

// EstimateExport estimates how big the clips would be in each format.
func (c *Card) EstimateExport(ids []string, opts export.Options) []export.Estimate {
	res := []export.Estimate{}
	clips := c.findClips(ids)
	if len(clips) == 0 {
		return res
	}
	for _, p := range export.Presets {
		res = append(res, export.EstimateSize(clips, p, opts))
	}
	return res
}

// findClips returns the scanned clips with those IDs, skipping unknown ones.
func (c *Card) findClips(ids []string) []*library.LogicalClip {
	c.mu.Lock()
	lib := c.lib
	c.mu.Unlock()
	if lib == nil {
		return nil
	}
	var clips []*library.LogicalClip
	for _, id := range ids {
		if it, ok := lib.Find(id); ok && it.Clip != nil {
			clips = append(clips, it.Clip)
		}
	}
	return clips
}

// Export joins each clip's segments into one file in the chosen format. For
// one clip it asks where to save the file; for several, which folder to put
// them in. It returns once all are done; CancelExport stops it.
func (c *Card) Export(ctx context.Context, ids []string, presetID string, opts export.Options, progress *mygo.Channel[ExportProgress]) (ExportResult, error) {
	res := ExportResult{Files: []string{}, Failed: []string{}}
	preset, ok := export.Find(presetID)
	if !ok {
		return res, fmt.Errorf("未知的导出格式 %q", presetID)
	}
	if !c.exportMu.TryLock() {
		return res, errors.New("正在导出其他视频，请等它完成或取消后再试")
	}
	defer c.exportMu.Unlock()

	c.mu.Lock()
	lib := c.lib
	c.mu.Unlock()
	if lib == nil {
		return res, errors.New("还没有扫描任何目录")
	}
	clips := c.findClips(ids)
	if len(clips) == 0 {
		return res, errors.New("没有可导出的视频")
	}
	if opts.Trimmed() && len(clips) > 1 {
		return res, errors.New("只能剪切单个视频")
	}

	// Where to: a file for one clip, a folder for several.
	parent := mygo.CallerWindow(ctx)
	home, _ := os.UserHomeDir()
	movies := filepath.Join(home, "Movies")
	outs := make([]string, len(clips))
	if exportDirForTests != "" {
		for i, clip := range clips {
			outs[i] = export.FreeName(filepath.Join(exportDirForTests, export.FileName(clip, preset, opts)))
		}
	} else if len(clips) == 1 {
		out, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
			Parent:            parent,
			Title:             "导出视频",
			Message:           preset.Label,
			DefaultPath:       filepath.Join(movies, export.FileName(clips[0], preset, opts)),
			ButtonLabel:       "导出",
			Filters:           []mygo.FileFilter{{Name: "MP4 视频", Extensions: []string{"mp4"}}},
			CreateDirectories: true,
		})
		if err != nil {
			return res, err
		}
		if out == "" {
			res.Canceled = true
			return res, nil
		}
		if filepath.Ext(out) == "" {
			out += ".mp4"
		}
		outs[0] = out
	} else {
		dirs, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:            parent,
			Title:             "导出到文件夹",
			Message:           fmt.Sprintf("将 %d 个视频导出为 %s", len(clips), preset.Label),
			DefaultPath:       movies,
			ButtonLabel:       "导出到这里",
			Directory:         true,
			CreateDirectories: true,
		})
		if err != nil {
			return res, err
		}
		if len(dirs) == 0 {
			res.Canceled = true
			return res, nil
		}
		for i, clip := range clips {
			outs[i] = filepath.Join(dirs[0], export.FileName(clip, preset, opts))
		}
	}

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	c.mu.Lock()
	if c.formatting != "" && within(lib.Root, c.formatting) {
		c.mu.Unlock()
		return res, errors.New("存储卡正在格式化")
	}
	c.exportCancel = cancel
	c.exportDone = done
	c.exportRoot = lib.Root
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.exportCancel = nil
		c.exportDone = nil
		c.exportRoot = ""
		c.mu.Unlock()
		close(done)
	}()

	for i, clip := range clips {
		if runCtx.Err() != nil {
			break
		}
		out := outs[i]
		if len(clips) > 1 {
			out = export.FreeName(out)
		}
		send := func(f float64) {
			_ = progress.Send(ExportProgress{Index: i, Count: len(clips), Title: clip.Title, Fraction: f})
		}
		send(0)
		err := export.Run(runCtx, c.tools, clip, preset, opts, out, send)
		switch {
		case err == nil:
			res.Files = append(res.Files, out)
			if st, err := os.Stat(out); err == nil {
				res.Size += st.Size()
				res.SourceSize += export.SourceSize(clip, opts)
			}
		case runCtx.Err() != nil:
		default:
			log.Printf("export %s: %v", clip.Title, err)
			res.Failed = append(res.Failed, fmt.Sprintf("%s：%v", clip.Title, err))
		}
	}
	res.Canceled = runCtx.Err() != nil
	return res, nil
}

// CancelExport stops the running export; its unfinished file is removed.
func (c *Card) CancelExport() {
	c.mu.Lock()
	cancel := c.exportCancel
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// DefaultImportDir is where imports go until the user picks another folder.
func (c *Card) DefaultImportDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Movies", "DJI 素材"), nil
}

// ChooseImportDir asks for the folder imports go to; "" when canceled.
func (c *Card) ChooseImportDir(ctx context.Context, current string) (string, error) {
	// The panel opens at the closest folder that exists.
	for current != "" && filepath.Dir(current) != current {
		if st, err := os.Stat(current); err == nil && st.IsDir() {
			break
		}
		current = filepath.Dir(current)
	}
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent:            mygo.CallerWindow(ctx),
		Title:             "导入到文件夹",
		Message:           "素材会按拍摄日期放进这个文件夹",
		DefaultPath:       current,
		ButtonLabel:       "导入到这里",
		Directory:         true,
		CreateDirectories: true,
	})
	if err != nil || len(paths) == 0 {
		return "", err
	}
	return paths[0], nil
}

// PlanImport tells what importing the card at source into dest would copy.
func (c *Card) PlanImport(ctx context.Context, source, dest string) (importer.Plan, error) {
	return importer.MakePlan(ctx, source, dest)
}

// Import copies everything on the card at source, one of Volumes, into a
// folder per shooting day in dest and checks each copy. It only reads the
// card. CancelImport stops it.
func (c *Card) Import(source, dest string, opts importer.Options, progress *mygo.Channel[importer.Progress]) (importer.Result, error) {
	none := importer.Result{Dest: dest, Failed: []string{}}
	if !slices.ContainsFunc(c.Volumes(), func(v Volume) bool { return v.Path == source }) {
		return none, errors.New("找不到存储卡，可能已拔出")
	}
	if !c.importMu.TryLock() {
		return none, errors.New("正在导入，请等它完成或取消后再试")
	}
	defer c.importMu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	c.mu.Lock()
	if c.formatting != "" {
		c.mu.Unlock()
		return none, errors.New("存储卡正在格式化")
	}
	c.importCancel, c.importDone = cancel, done
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.importCancel, c.importDone = nil, nil
		c.mu.Unlock()
		close(done)
	}()
	defer keepAwake()()

	res, err := importer.Run(ctx, source, dest, opts, func(p importer.Progress) { _ = progress.Send(p) })
	for _, f := range res.Failed {
		log.Printf("import: %s", f)
	}
	return res, err
}

// CancelImport stops the running import; what it finished stays.
func (c *Card) CancelImport() {
	c.mu.Lock()
	cancel := c.importCancel
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// CardInfo describes a card that is about to be formatted.
type CardInfo struct {
	Name  string `json:"name"`
	Mount string `json:"mount"`
	Size  int64  `json:"size"`
	Used  int64  `json:"used"`
	// Trashed is how many files deleted from the card are still in its
	// trash; formatting removes them for good.
	Trashed int `json:"trashed"`
	// Problem says why the card cannot be formatted here, or is "".
	Problem string `json:"problem"`
}

// FormatResult reports a FormatCard call.
type FormatResult struct {
	Name string `json:"name"`
	// Mount is where the formatted card is mounted, "" if it is not.
	Mount string `json:"mount"`
	Free  int64  `json:"free"`
}

// within reports whether path is dir or inside it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

// cardMount is the mount point of the card whose DCIM folder is source, one
// of Volumes.
func (c *Card) cardMount(source string) (string, error) {
	if !slices.ContainsFunc(c.Volumes(), func(v Volume) bool { return v.Path == source }) {
		return "", errors.New("找不到存储卡，可能已拔出")
	}
	return filepath.Dir(source), nil
}

// CardInfo tells what formatting the card at source, one of Volumes, would
// erase, and whether it may be formatted.
func (c *Card) CardInfo(ctx context.Context, source string) (CardInfo, error) {
	mount, err := c.cardMount(source)
	if err != nil {
		return CardInfo{}, err
	}
	d, err := disk.Info(ctx, mount)
	if err != nil {
		return CardInfo{}, err
	}
	info := CardInfo{Name: filepath.Base(mount), Mount: mount, Size: d.Size, Used: max(0, d.Size-d.Free), Trashed: disk.Trashed(mount)}
	if err := d.Erasable(mount); err != nil {
		info.Problem = err.Error()
	}
	return info, nil
}

// FormatCard erases everything on the card at source, one of Volumes, and
// gives it a fresh file system of the same kind and name. It refuses while
// the card is being imported or exported from.
func (c *Card) FormatCard(ctx context.Context, source string) (FormatResult, error) {
	mount, err := c.cardMount(source)
	if err != nil {
		return FormatResult{}, err
	}
	if !c.formatMu.TryLock() {
		return FormatResult{}, errors.New("正在格式化，请稍候")
	}
	defer c.formatMu.Unlock()
	d, err := disk.Info(ctx, mount)
	if err != nil {
		return FormatResult{}, err
	}
	if err := d.Erasable(mount); err != nil {
		return FormatResult{}, err
	}

	// No deletion or undo may run on the card while it is erased.
	c.opMu.Lock()
	defer c.opMu.Unlock()
	c.mu.Lock()
	switch {
	case c.importCancel != nil:
		c.mu.Unlock()
		return FormatResult{}, errors.New("正在导入，请等导入完成后再格式化")
	case c.exportCancel != nil && within(c.exportRoot, mount):
		c.mu.Unlock()
		return FormatResult{}, errors.New("正在从这张卡导出视频，请等导出完成后再格式化")
	}
	c.formatting = mount
	// Let go of the card: stop a scan, and serve nothing from it.
	if c.scanCancel != nil {
		c.scanCancel()
	}
	if c.lib != nil && within(c.lib.Root, mount) {
		c.lib = &library.Library{Root: c.lib.Root, Clips: []library.LogicalClip{}, Photos: []library.Photo{}, Warnings: []string{}}
		c.libGen++
		c.media.SetLibrary(c.lib)
		c.trash.Forget() // what it moved to the card's trash is erased too
	}
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.formatting = ""
		c.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	after, err := disk.Erase(ctx, d)
	if err != nil {
		log.Printf("format %s: %v", mount, err)
		return FormatResult{}, err
	}
	log.Printf("formatted %s (%s)", mount, d.DeviceIdentifier)
	res := FormatResult{Name: d.Name(), Mount: after}
	if after != "" {
		if e, err := disk.Info(ctx, after); err == nil {
			res.Free = e.Free
		}
	}
	return res, nil
}

// EjectCard ejects the memory card mounted at mount.
func (c *Card) EjectCard(ctx context.Context, mount string) error {
	d, err := disk.Info(ctx, mount)
	if err != nil {
		return err
	}
	if filepath.Clean(d.MountPoint) != filepath.Clean(mount) || d.OSInternalMedia || !d.Ejectable {
		return errors.New("这不是可以推出的存储卡")
	}
	return disk.Eject(ctx, mount)
}

// keepAwake keeps the Mac from going to sleep by itself until the returned
// function is called or the app ends. Best effort.
func keepAwake() func() {
	cmd := exec.Command("/usr/bin/caffeinate", "-i", "-w", strconv.Itoa(os.Getpid()))
	if err := cmd.Start(); err != nil {
		log.Printf("caffeinate: %v", err)
		return func() {}
	}
	return func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
}

// stopRuns cancels any running export and import and waits briefly for them
// to clean up their temporary and partial files.
func (c *Card) stopRuns(timeout time.Duration) {
	c.mu.Lock()
	cancels := []context.CancelFunc{c.exportCancel, c.importCancel}
	dones := []chan struct{}{c.exportDone, c.importDone}
	c.mu.Unlock()
	for _, cancel := range cancels {
		if cancel != nil {
			cancel()
		}
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	for _, done := range dones {
		if done == nil {
			continue
		}
		select {
		case <-done:
		case <-t.C:
			return
		}
	}
}

func confirmCloseOptions(parent *mygo.Window, exporting, importing bool) mygo.MessageOptions {
	o := mygo.MessageOptions{
		Parent:             parent,
		Type:               mygo.MessageWarning,
		Message:            "正在导出视频，确定要关闭吗？",
		Detail:             "关闭窗口会中止当前导出，未完成的文件不会被保留。",
		Buttons:            []string{"继续导出", "中止并关闭"},
		DefaultButton:      0,
		CancelButton:       0,
		DestructiveButtons: []int{1},
	}
	if importing {
		o.Message = "正在导入素材，确定要关闭吗？"
		o.Detail = "关闭窗口会中止导入。已导入的文件会保留，下次导入时从中断的地方继续。在导入完成之前，请不要清空存储卡。"
		o.Buttons[0] = "继续导入"
		if exporting {
			o.Message = "正在导入素材和导出视频，确定要关闭吗？"
			o.Buttons[0] = "继续"
		}
	}
	return o
}

// confirmClose handles a window close request while an export or import is running.
// It returns true if the window may close, or false to keep it open.
func (c *Card) confirmClose(parent *mygo.Window, ask func(mygo.MessageOptions) (mygo.MessageResult, error)) bool {
	c.mu.Lock()
	exporting, importing := c.exportCancel != nil, c.importCancel != nil
	if !exporting && !importing {
		c.mu.Unlock()
		return true
	}
	if c.sessionEnding {
		c.mu.Unlock()
		c.stopRuns(2 * time.Second)
		return true
	}
	if c.closingPrompt {
		c.mu.Unlock()
		return false
	}
	c.closingPrompt = true
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		c.closingPrompt = false
		c.mu.Unlock()
	}()

	r, err := ask(confirmCloseOptions(parent, exporting, importing))
	if err != nil {
		c.stopRuns(2 * time.Second)
		return true
	}
	if r.Button != 1 {
		return false
	}
	c.stopRuns(2 * time.Second)
	return true
}

// PhotoInfo reads a photo's shooting details (camera, exposure, focal
// length, size) from its EXIF.
func (c *Card) PhotoInfo(id string) (exif.Info, error) {
	c.mu.Lock()
	lib := c.lib
	c.mu.Unlock()
	if lib == nil {
		return exif.Info{}, errors.New("还没有扫描任何目录")
	}
	it, ok := lib.Find(id)
	if !ok || it.Photo == nil {
		return exif.Info{}, errors.New("找不到这张照片")
	}
	return exif.ReadFile(it.Photo.Path)
}

// RevealInFinder selects path in a Finder window.
func (c *Card) RevealInFinder(path string) {
	mygo.Shell.ShowItemInFolder(path)
}

func main() {
	// The ffmpeg built in, from resources/darwin-arm64/bin, or Homebrew's.
	var bundled string
	if res, err := mygo.App.Path(mygo.PathResources); err == nil {
		bundled = filepath.Join(res, "bin")
	}
	tools := ff.LocateIn(bundled)
	log.Printf("ffmpeg: %s", tools.FFmpeg)
	cacheRoot, err := os.UserCacheDir()
	if err != nil {
		cacheRoot = os.TempDir()
	}
	cacheDir := filepath.Join(cacheRoot, "dji-preview")
	media, err := server.Start(tools, cacheDir)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("media server at %s", media.BaseURL())
	card := &Card{
		tools:  tools,
		media:  media,
		prober: library.NewCachedProber(tools, filepath.Join(cacheDir, "probe-cache.json")),
		trash:  &trash.Trasher{Move: mygo.Shell.TrashItemResult},
	}
	mygo.Bind(card)

	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
		if e.SessionEnding {
			card.mu.Lock()
			card.sessionEnding = true
			card.mu.Unlock()
		}
	})

	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:           "DJI Preview",
			Width:           1280,
			Height:          820,
			MinWidth:        720,
			MinHeight:       480,
			BackgroundColor: "#0b0b0d",
			StateKey:        "main",
			URL:             "/",
		})
		emitAction := func(action string) func(*mygo.MenuItem, *mygo.Window) {
			return func(_ *mygo.MenuItem, w *mygo.Window) {
				if w == nil {
					w = win
				}
				_ = actionEvent.Emit(w, action)
			}
		}
		confirmItem := &mygo.MenuItem{
			ID:      "confirm-trash",
			Label:   "删除前确认",
			Type:    mygo.MenuItemCheckbox,
			Checked: true,
			Click: func(item *mygo.MenuItem, w *mygo.Window) {
				if w == nil {
					w = win
				}
				_ = confirmTrashEvent.Emit(w, item.Checked)
			},
		}
		win.OnEnterFullScreen(func() { _ = fullScreenEvent.Emit(win, true) })
		win.OnLeaveFullScreen(func() { _ = fullScreenEvent.Emit(win, false) })
		win.OnClose(func(e *mygo.CloseEvent) {
			if !card.confirmClose(win, mygo.Dialog.Message) {
				e.PreventDefault()
			}
		})
		card.mu.Lock()
		card.win = win
		card.confirmItem = confirmItem
		card.mu.Unlock()

		mygo.App.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
			{Role: mygo.RoleAppMenu},
			{
				Label: "文件",
				Submenu: []*mygo.MenuItem{
					{ID: "import", Label: "从存储卡导入…", Accelerator: "CmdOrCtrl+I", Click: emitAction("import")},
					{ID: "format", Label: "清空存储卡（格式化）…", Click: emitAction("format")},
					mygo.Separator(),
					{Role: mygo.RoleClose},
				},
			},
			{
				Label: "编辑",
				Submenu: []*mygo.MenuItem{
					{ID: "undo-trash", Label: "撤销删除", Accelerator: "CmdOrCtrl+Z", Click: emitAction("undo")},
					mygo.Separator(),
					{Role: mygo.RoleCut},
					{Role: mygo.RoleCopy},
					{Role: mygo.RolePaste},
					{ID: "trash", Label: "移到废纸篓", Accelerator: "CmdOrCtrl+Backspace", Click: emitAction("trash")},
					{ID: "select-all", Label: "全选", Accelerator: "CmdOrCtrl+A", Click: emitAction("selectAll")},
					mygo.Separator(),
					confirmItem,
				},
			},
			{Role: mygo.RoleViewMenu},
			{Role: mygo.RoleWindowMenu},
		}))
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
