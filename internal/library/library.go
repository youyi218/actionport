// Package library scans a DJI card (or any folder) and folds split video
// segments back into logical clips.
package library

import (
	"cmp"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"dji-preview/internal/ff"
)

// VideoSegment is one .MP4 file on the card.
type VideoSegment struct {
	ID        string  `json:"id"`
	Path      string  `json:"path"`    // the original .MP4
	LRFPath   string  `json:"lrfPath"` // same-name low-res proxy, or ""
	SRTPath   string  `json:"srtPath"` // same-name telemetry subtitles, or ""
	FileName  string  `json:"fileName"`
	StartTime int64   `json:"startTime"` // unix seconds
	Duration  float64 `json:"duration"`  // seconds
	Size      int64   `json:"size"`
	SeqNum    int     `json:"seqNum"` // segment index: last "_" field of the name
	// Offset is where the segment starts on its clip's timeline, in seconds.
	Offset float64 `json:"offset"`
	// Video describes the .MP4's video stream; nil when unknown.
	Video *ff.VideoInfo `json:"video"`
}

// LogicalClip is one recording: its segments in order.
type LogicalClip struct {
	ID            string         `json:"id"`
	Title         string         `json:"title"` // "2026-12-09 14:30:12"
	StartTime     int64          `json:"startTime"`
	RecordNo      int            `json:"recordNo"` // DJI record number, 0 if unknown
	TotalDuration float64        `json:"totalDuration"`
	TotalSize     int64          `json:"totalSize"`
	Segments      []VideoSegment `json:"segments"`
	HasLRF        bool           `json:"hasLrf"` // every segment has a proxy
	AnyLRF        bool           `json:"anyLrf"` // at least one segment has a proxy
	// Video describes the first segment's video stream; nil when unknown.
	Video *ff.VideoInfo `json:"video"`
}

// Photo is a still image on the card.
type Photo struct {
	ID        string `json:"id"`
	Path      string `json:"path"`
	RawPath   string `json:"rawPath"` // same-name .DNG, or ""
	FileName  string `json:"fileName"`
	Title     string `json:"title"`
	TakenTime int64  `json:"takenTime"`
	RecordNo  int    `json:"recordNo"`
	Size      int64  `json:"size"`
}

// Library is the result of a scan.
type Library struct {
	Root     string        `json:"root"`
	Clips    []LogicalClip `json:"clips"`
	Photos   []Photo       `json:"photos"`
	Warnings []string      `json:"warnings"`
}

// Prober reads a video file's duration.
type Prober interface {
	Probe(ctx context.Context, path string) (ff.ProbeResult, error)
}

// Options tune a scan.
type Options struct {
	Prober      Prober
	Concurrency int            // ffprobe calls at once; default 6
	Location    *time.Location // time zone of names; default time.Local
	// Progress, if set, is called after each probe with done/total.
	Progress func(done, total int)
}

// MakeID derives a stable short ID from a path.
func MakeID(path string) string {
	sum := sha1.Sum([]byte(path))
	return hex.EncodeToString(sum[:8])
}

var photoExts = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".heic": true}

type fileInfo struct {
	path    string
	name    string
	size    int64
	modTime time.Time
}

// Scan walks root and builds the library.
func Scan(ctx context.Context, root string, opts Options) (*Library, error) {
	if opts.Concurrency <= 0 {
		opts.Concurrency = 6
	}
	if opts.Location == nil {
		opts.Location = time.Local
	}
	lib := &Library{Root: root, Clips: []LogicalClip{}, Photos: []Photo{}, Warnings: []string{}}

	var videos, photos []fileInfo
	// companions: lower-case path without extension -> ext -> path
	companions := map[string]map[string]string{}

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == root {
				return err
			}
			lib.Warnings = append(lib.Warnings, err.Error())
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name := d.Name()
		// Hidden entries: AppleDouble "._x" files on exFAT, .Trashes,
		// .Spotlight-V100 and so on.
		if strings.HasPrefix(name, ".") && path != root {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(name))
		switch {
		case ext == ".mp4" || photoExts[ext]:
			st, err := d.Info()
			if err != nil {
				lib.Warnings = append(lib.Warnings, err.Error())
				return nil
			}
			fi := fileInfo{path: path, name: name, size: st.Size(), modTime: st.ModTime()}
			if ext == ".mp4" {
				videos = append(videos, fi)
			} else {
				photos = append(photos, fi)
			}
		case ext == ".lrf" || ext == ".srt" || ext == ".dng":
			key := strings.ToLower(strings.TrimSuffix(path, filepath.Ext(path)))
			if companions[key] == nil {
				companions[key] = map[string]string{}
			}
			companions[key][ext] = path
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	companion := func(path, ext string) string {
		return companions[strings.ToLower(strings.TrimSuffix(path, filepath.Ext(path)))][ext]
	}

	// Probe durations concurrently, a few at a time, so a card reader is
	// not flooded.
	segs := make([]VideoSegment, len(videos))
	names := make([]DJIName, len(videos))
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		done int
		sem  = make(chan struct{}, opts.Concurrency)
	)
	for i, v := range videos {
		names[i] = ParseDJIName(v.name, opts.Location)
		segs[i] = VideoSegment{
			ID:       MakeID(v.path),
			Path:     v.path,
			LRFPath:  companion(v.path, ".lrf"),
			SRTPath:  companion(v.path, ".srt"),
			FileName: v.name,
			Size:     v.size,
			SeqNum:   names[i].SegIndex,
		}
		if opts.Prober == nil {
			continue
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			r, err := opts.Prober.Probe(ctx, segs[i].Path)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				lib.Warnings = append(lib.Warnings, err.Error())
			} else {
				segs[i].Duration = r.Duration
				segs[i].Video = r.Video
			}
			done++
			if opts.Progress != nil {
				opts.Progress(done, len(videos))
			}
		}(i)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	lib.Clips = Group(segs, names, videos, opts.Location)
	for _, c := range lib.Clips {
		if w := Gaps(c); w != "" {
			lib.Warnings = append(lib.Warnings, w)
		}
	}

	for _, p := range photos {
		n := ParseDJIName(p.name, opts.Location)
		t := p.modTime
		if n.OK {
			t = n.RecordTime
		}
		lib.Photos = append(lib.Photos, Photo{
			ID:        MakeID(p.path),
			Path:      p.path,
			RawPath:   companion(p.path, ".dng"),
			FileName:  p.name,
			Title:     t.In(opts.Location).Format("2006-01-02 15:04:05"),
			TakenTime: t.Unix(),
			RecordNo:  n.RecordNo,
			Size:      p.size,
		})
	}
	sortPhotos(lib.Photos)
	return lib, nil
}

// Group folds segments into clips. Segments whose names parse as DJI names
// are grouped by their shared time stamp and record number and ordered by
// segment index; any other file is a clip of its own, timed from its
// modification time minus its duration. Segments with no known duration
// cannot be placed on a timeline and are left out.
func Group(segs []VideoSegment, names []DJIName, files []fileInfo, loc *time.Location) []LogicalClip {
	type group struct {
		key      string
		start    time.Time
		recordNo int
		segs     []VideoSegment
	}
	groups := map[string]*group{}
	var order []string
	for i, s := range segs {
		if s.Duration <= 0 {
			continue
		}
		n := names[i]
		key := "path:" + s.Path
		start := files[i].modTime.Add(-time.Duration(s.Duration * float64(time.Second)))
		if n.OK {
			key = "dji:" + n.GroupKey
			start = n.RecordTime
		}
		g := groups[key]
		if g == nil {
			g = &group{key: key, start: start, recordNo: n.RecordNo}
			groups[key] = g
			order = append(order, key)
		}
		g.segs = append(g.segs, s)
	}

	clips := make([]LogicalClip, 0, len(order))
	for _, key := range order {
		g := groups[key]
		slices.SortFunc(g.segs, func(a, b VideoSegment) int {
			return cmp.Or(cmp.Compare(a.SeqNum, b.SeqNum), strings.Compare(a.FileName, b.FileName))
		})
		c := LogicalClip{
			ID:        MakeID(key),
			Title:     g.start.In(loc).Format("2006-01-02 15:04:05"),
			StartTime: g.start.Unix(),
			RecordNo:  g.recordNo,
			HasLRF:    true,
		}
		offset := 0.0
		for _, s := range g.segs {
			s.Offset = offset
			s.StartTime = g.start.Unix() + int64(offset)
			offset += s.Duration
			c.TotalSize += s.Size
			if s.LRFPath == "" {
				c.HasLRF = false
			} else {
				c.AnyLRF = true
			}
			c.Segments = append(c.Segments, s)
		}
		c.TotalDuration = offset
		c.Video = c.Segments[0].Video
		clips = append(clips, c)
	}
	sortClips(clips)
	return clips
}

// Gaps reports segment indexes missing inside a clip, e.g. a card that lost
// _003 of _001.._005, as a human-readable warning or "".
func Gaps(c LogicalClip) string {
	var missing []string
	for i := 1; i < len(c.Segments); i++ {
		for n := c.Segments[i-1].SeqNum + 1; n < c.Segments[i].SeqNum; n++ {
			missing = append(missing, fmt.Sprintf("%03d", n))
		}
	}
	if len(missing) == 0 {
		return ""
	}
	return fmt.Sprintf("%s: missing segment(s) %s", c.Title, strings.Join(missing, ", "))
}
