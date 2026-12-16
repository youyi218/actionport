package library

import (
	"cmp"
	"slices"
	"strings"
)

// Item is one clip or one photo of a library, as removed by Without and put
// back by With.
type Item struct {
	Clip  *LogicalClip
	Photo *Photo
}

// ID is the clip's or photo's ID.
func (it Item) ID() string {
	if it.Clip != nil {
		return it.Clip.ID
	}
	return it.Photo.ID
}

// Files lists every file on disk that belongs to the item: all segments of a
// clip with their .LRF proxies and .SRT telemetry, or a photo and its .DNG.
func (it Item) Files() []string {
	var files []string
	add := func(p string) {
		if p != "" {
			files = append(files, p)
		}
	}
	if c := it.Clip; c != nil {
		for _, s := range c.Segments {
			add(s.Path)
			add(s.LRFPath)
			add(s.SRTPath)
		}
	} else if p := it.Photo; p != nil {
		add(p.Path)
		add(p.RawPath)
	}
	return files
}

// PrimaryFiles lists the playable/viewable files of the item (each segment's
// .MP4 for a clip, or the main image for a photo), excluding companions.
func (it Item) PrimaryFiles() []string {
	var files []string
	if c := it.Clip; c != nil {
		for _, s := range c.Segments {
			if s.Path != "" {
				files = append(files, s.Path)
			}
		}
	} else if p := it.Photo; p != nil && p.Path != "" {
		files = append(files, p.Path)
	}
	return files
}

// Size is the total size of the clip's segments or of the photo, not
// counting proxies, telemetry or raw files.
func (it Item) Size() int64 {
	if it.Clip != nil {
		return it.Clip.TotalSize
	}
	return it.Photo.Size
}

// Find returns the clip or photo with the given ID.
func (l *Library) Find(id string) (Item, bool) {
	for i := range l.Clips {
		if l.Clips[i].ID == id {
			c := l.Clips[i]
			return Item{Clip: &c}, true
		}
	}
	for i := range l.Photos {
		if l.Photos[i].ID == id {
			p := l.Photos[i]
			return Item{Photo: &p}, true
		}
	}
	return Item{}, false
}

// Without returns a copy of the library without the clips and photos whose
// IDs are in ids. l itself is not changed.
func (l *Library) Without(ids map[string]bool) *Library {
	out := l.shallowCopy()
	out.Clips = slices.DeleteFunc(slices.Clone(l.Clips), func(c LogicalClip) bool { return ids[c.ID] })
	out.Photos = slices.DeleteFunc(slices.Clone(l.Photos), func(p Photo) bool { return ids[p.ID] })
	return out
}

// With returns a copy of the library with items added back in their sorted
// places; items already present are not added twice. l itself is not
// changed.
func (l *Library) With(items []Item) *Library {
	out := l.shallowCopy()
	out.Clips = slices.Clone(l.Clips)
	out.Photos = slices.Clone(l.Photos)
	have := map[string]bool{}
	for _, c := range out.Clips {
		have[c.ID] = true
	}
	for _, p := range out.Photos {
		have[p.ID] = true
	}
	for _, it := range items {
		if have[it.ID()] {
			continue
		}
		have[it.ID()] = true
		if it.Clip != nil {
			out.Clips = append(out.Clips, *it.Clip)
		} else {
			out.Photos = append(out.Photos, *it.Photo)
		}
	}
	sortClips(out.Clips)
	sortPhotos(out.Photos)
	return out
}

func (l *Library) shallowCopy() *Library {
	out := *l
	out.Warnings = slices.Clone(l.Warnings)
	if out.Warnings == nil {
		out.Warnings = []string{}
	}
	return &out
}

func sortClips(clips []LogicalClip) {
	slices.SortFunc(clips, func(a, b LogicalClip) int {
		return cmp.Or(cmp.Compare(a.StartTime, b.StartTime), cmp.Compare(a.RecordNo, b.RecordNo), strings.Compare(a.ID, b.ID))
	})
}

func sortPhotos(photos []Photo) {
	slices.SortFunc(photos, func(a, b Photo) int {
		return cmp.Or(cmp.Compare(a.TakenTime, b.TakenTime), cmp.Compare(a.RecordNo, b.RecordNo), strings.Compare(a.FileName, b.FileName))
	})
}
