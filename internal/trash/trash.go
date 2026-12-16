// Package trash moves the files of library items to the system trash, all
// of an item's files or none, and puts them back on undo.
package trash

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"dji-preview/internal/library"
)

// Mover moves a file to the trash and returns where it landed there.
type Mover func(path string) (string, error)

// Moved is one file in the trash.
type Moved struct {
	From string // where the file was
	To   string // where it is in the trash
}

// Batch is what one Trash call removed, enough to undo it.
type Batch struct {
	Items []library.Item
	Moved []Moved
}

// Result reports a Trash call.
type Result struct {
	Removed []library.Item // items whose files are all in the trash now
	Failed  []string       // one message per item left in place
	Freed   int64          // bytes of the removed items' files
}

// Trasher moves items to the trash and remembers recent batches for undo.
type Trasher struct {
	Move Mover
	// Keep is how many batches Undo can take back; default 20.
	Keep int

	mu      sync.Mutex
	batches []Batch
}

// Trash moves every file of each item to the trash. An item whose files
// cannot all be moved is put back the way it was and reported in Failed.
// Files already gone from disk are skipped, so an item deleted elsewhere
// still leaves the library.
func (t *Trasher) Trash(items []library.Item) Result {
	var res Result
	var batch Batch
	for _, it := range items {
		moved, freed, err := t.trashItem(it)
		if err != nil {
			res.Failed = append(res.Failed, err.Error())
			continue
		}
		res.Removed = append(res.Removed, it)
		res.Freed += freed
		batch.Items = append(batch.Items, it)
		batch.Moved = append(batch.Moved, moved...)
	}
	if len(batch.Moved) > 0 {
		t.mu.Lock()
		t.batches = append(t.batches, batch)
		keep := t.Keep
		if keep <= 0 {
			keep = 20
		}
		if len(t.batches) > keep {
			t.batches = t.batches[len(t.batches)-keep:]
		}
		t.mu.Unlock()
	}
	return res
}

func (t *Trasher) trashItem(it library.Item) ([]Moved, int64, error) {
	var moved []Moved
	var freed int64
	for _, f := range it.Files() {
		st, err := os.Stat(f)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil {
			freed += st.Size()
		}
		to, err := t.Move(f)
		if err != nil {
			// All or nothing: put back what this item already moved.
			if rerr := restore(moved); rerr != nil {
				err = fmt.Errorf("%w; restoring the others: %v", err, rerr)
			}
			return nil, 0, fmt.Errorf("%s: %w", filepath.Base(f), err)
		}
		moved = append(moved, Moved{From: f, To: to})
	}
	return moved, freed, nil
}

// CanUndo reports whether there is a batch to undo.
func (t *Trasher) CanUndo() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.batches) > 0
}

// Undo puts the files of the latest batch back where they were and returns
// its items. Items none of whose files came back are left out; a nil slice
// with a nil error means there was nothing to undo.
func (t *Trasher) Undo() ([]library.Item, error) {
	t.mu.Lock()
	if len(t.batches) == 0 {
		t.mu.Unlock()
		return nil, nil
	}
	b := t.batches[len(t.batches)-1]
	t.batches = t.batches[:len(t.batches)-1]
	t.mu.Unlock()

	err := restore(b.Moved)
	var back []library.Item
	for _, it := range b.Items {
		primaries := it.PrimaryFiles()
		if len(primaries) == 0 {
			continue
		}
		ok := true
		for _, f := range primaries {
			if _, serr := os.Stat(f); serr != nil {
				ok = false
				break
			}
		}
		if ok {
			back = append(back, it)
		}
	}
	return back, err
}

// Forget drops every batch, as when another folder is opened.
func (t *Trasher) Forget() {
	t.mu.Lock()
	t.batches = nil
	t.mu.Unlock()
}

// restore moves files back from the trash, newest first, and never over a
// file that has since appeared in their place.
func restore(moved []Moved) error {
	var errs []error
	for i := len(moved) - 1; i >= 0; i-- {
		m := moved[i]
		if _, err := os.Lstat(m.From); err == nil {
			errs = append(errs, fmt.Errorf("%s: a file of that name is already there", filepath.Base(m.From)))
			continue
		}
		if err := os.MkdirAll(filepath.Dir(m.From), 0o755); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := os.Rename(m.To, m.From); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", filepath.Base(m.From), err))
		}
	}
	return errors.Join(errs...)
}
