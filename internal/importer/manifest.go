package importer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// manifestName is a hidden file in the import folder that remembers what was
// imported, so that a later import recognizes it without reading it all
// again, and can tell a file deleted since from one never imported. The name
// is from before the app was renamed ActionPort; it stays so that folders
// imported by 1.0.0 keep their history.
const manifestName = ".dji-preview-import.json"

// record is one imported file.
type record struct {
	Path     string    `json:"path"` // relative to the import folder
	Size     int64     `json:"size"`
	ModTime  time.Time `json:"modTime"` // of the copy
	SHA256   string    `json:"sha256"`
	Imported time.Time `json:"imported"`
}

type manifest struct {
	path  string
	Files map[string]record `json:"files"` // by file.key
	saved time.Time
	dirty bool
}

// loadManifest reads dest's manifest. Without a readable one nothing is known
// to be imported, and files already there are compared instead.
func loadManifest(dest string) *manifest {
	m := &manifest{path: filepath.Join(dest, manifestName)}
	if b, err := os.ReadFile(m.path); err == nil {
		_ = json.Unmarshal(b, m)
	}
	if m.Files == nil {
		m.Files = map[string]record{}
	}
	return m
}

func (m *manifest) put(key string, r record) {
	m.Files[key] = r
	m.dirty = true
}

// save writes the manifest if it changed, at most every two seconds unless
// force is set.
func (m *manifest) save(force bool) error {
	if !m.dirty || !force && time.Since(m.saved) < 2*time.Second {
		return nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	tmp := m.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, m.path); err != nil {
		return err
	}
	m.saved, m.dirty = time.Now(), false
	return nil
}
