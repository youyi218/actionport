// Package server streams card media and thumbnails to the page over a
// loopback HTTP server. Every URL carries a random token, and only files of
// the current scan are reachable, by ID: other programs on the machine can
// reach a loopback port, but cannot guess the token or read arbitrary paths.
package server

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"dji-preview/internal/ff"
	"dji-preview/internal/library"
)

// entry is a file the page may load.
type entry struct {
	path  string // the original
	lrf   string // low-res proxy, for videos
	srt   string // telemetry subtitles, for videos
	thumb string // source of the thumbnail
	video bool
}

// Server serves media for the current library.
type Server struct {
	Tools    ff.Tools
	CacheDir string

	token string
	base  string

	mu      sync.RWMutex
	entries map[string]entry

	genMu   sync.Mutex
	genning map[string]*sync.Mutex
	genSem  chan struct{}
}

// Start listens on a free loopback port.
func Start(tools ff.Tools, cacheDir string) (*Server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	s := &Server{
		Tools:    tools,
		CacheDir: cacheDir,
		token:    hex.EncodeToString(b),
		entries:  map[string]entry{},
		genning:  map[string]*sync.Mutex{},
		genSem:   make(chan struct{}, 3),
	}
	s.base = fmt.Sprintf("http://%s/%s/", ln.Addr().String(), s.token)
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil {
			log.Printf("media server: %v", err)
		}
	}()
	return s, nil
}

// BaseURL is the prefix of every media URL, ending in "/".
func (s *Server) BaseURL() string { return s.base }

// SetLibrary replaces the files the server may serve.
func (s *Server) SetLibrary(lib *library.Library) {
	m := map[string]entry{}
	for _, c := range lib.Clips {
		for _, seg := range c.Segments {
			m[seg.ID] = entry{path: seg.Path, lrf: seg.LRFPath, srt: seg.SRTPath, video: true}
		}
		first := c.Segments[0]
		src := first.LRFPath
		if src == "" {
			src = first.Path
		}
		m[c.ID] = entry{path: first.Path, thumb: src, video: true}
	}
	for _, p := range lib.Photos {
		m[p.ID] = entry{path: p.Path, thumb: p.Path}
	}
	s.mu.Lock()
	s.entries = m
	s.mu.Unlock()
}

func (s *Server) lookup(id string) (entry, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.entries[id]
	return e, ok
}

// ServeHTTP routes /<token>/media/<id>[?q=lrf], /<token>/thumb/<id> and
// /<token>/srt/<id>.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if len(parts) != 3 || parts[0] != s.token {
		http.NotFound(w, r)
		return
	}
	e, ok := s.lookup(parts[2])
	if !ok {
		http.NotFound(w, r)
		return
	}
	switch parts[1] {
	case "media":
		s.serveMedia(w, r, e)
	case "thumb":
		s.serveThumb(w, r, e)
	case "srt":
		s.serveSRT(w, r, e)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) serveMedia(w http.ResponseWriter, r *http.Request, e entry) {
	path := e.path
	if r.URL.Query().Get("q") == "lrf" && e.lrf != "" {
		path = e.lrf
	}
	f, err := os.Open(path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if e.video {
		// .LRF is an MP4 under another extension.
		w.Header().Set("Content-Type", "video/mp4")
	}
	w.Header().Set("Cache-Control", "no-cache")
	// ServeContent answers Range requests, which seeking relies on.
	http.ServeContent(w, r, filepath.Base(path), st.ModTime(), f)
}

// serveSRT sends a segment's DJI telemetry subtitles.
func (s *Server) serveSRT(w http.ResponseWriter, r *http.Request, e entry) {
	if e.srt == "" {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(e.srt)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	// The page reads it with fetch from another origin than this server's;
	// the token in the URL is what guards it.
	w.Header().Set("Access-Control-Allow-Origin", "*")
	http.ServeContent(w, r, filepath.Base(e.srt), st.ModTime(), f)
}

func (s *Server) serveThumb(w http.ResponseWriter, r *http.Request, e entry) {
	if e.thumb == "" {
		http.NotFound(w, r)
		return
	}
	out, err := s.thumbnail(r.Context(), e.thumb, e.video)
	if err != nil {
		log.Print(err)
		http.Error(w, "thumbnail failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "max-age=86400")
	http.ServeFile(w, r, out)
}

// thumbnail returns the cached thumbnail of src, generating it once.
func (s *Server) thumbnail(ctx context.Context, src string, video bool) (string, error) {
	st, err := os.Stat(src)
	if err != nil {
		return "", err
	}
	sum := sha1.Sum(fmt.Appendf(nil, "%s|%d|%d", src, st.Size(), st.ModTime().UnixNano()))
	key := hex.EncodeToString(sum[:])
	out := filepath.Join(s.CacheDir, "thumbs", key+".jpg")
	if _, err := os.Stat(out); err == nil {
		return out, nil
	}

	// One generation per file, a few files at once.
	s.genMu.Lock()
	m := s.genning[key]
	if m == nil {
		m = &sync.Mutex{}
		s.genning[key] = m
	}
	s.genMu.Unlock()
	m.Lock()
	defer m.Unlock()
	if _, err := os.Stat(out); err == nil {
		return out, nil
	}
	select {
	case s.genSem <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-s.genSem }()
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return "", err
	}
	// Not tied to the request: a scrolled-away card should still leave a
	// finished thumbnail behind for next time.
	if err := s.Tools.Thumbnail(context.Background(), src, out, video); err != nil {
		return "", err
	}
	return out, nil
}
