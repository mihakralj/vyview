// Package settings keeps vyview's own settings.json beside vyview.ring. It
// never touches router configuration; see docs/architecture/storage-format.md §8.
package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Version is the newest schema this binary writes. Version 2 adds the
// router-wide speed-test provider switches to the version 1 user records.
const Version = 2

// MaxFileBytes bounds the file read at startup and every write.
const MaxFileBytes = 256 << 10

// FileName is the settings file in the data directory.
const FileName = "settings.json"

// ErrNewerVersion refuses writes to a file saved by a newer vyview, so a
// downgrade cannot discard its settings.
var ErrNewerVersion = errors.New("settings.json was saved by a newer vyview")

type document struct {
	Version   int             `json:"version"`
	Users     json.RawMessage `json:"users,omitempty"`
	SpeedTest *speedTest      `json:"speedtest,omitempty"`
}

type speedTest struct {
	// Providers maps each configured provider to whether it runs.
	Providers map[string]bool `json:"providers"`
}

// Store is the in-memory copy of settings.json and its only writer.
type Store struct {
	mu       sync.Mutex
	path     string // empty keeps settings in memory
	doc      document
	readOnly bool
}

// Memory returns a store that is never written to disk.
func Memory() *Store { return &Store{doc: document{Version: Version}} }

// Open loads dir/settings.json. A missing file starts with defaults; a file
// that does not parse is renamed to settings.json.<UTC time>.corrupt.
func Open(dir string) (*Store, error) {
	s := &Store{path: filepath.Join(dir, FileName), doc: document{Version: Version}}
	f, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	_ = f.Close()
	if err != nil {
		return nil, err
	}
	var doc document
	if len(data) > MaxFileBytes || json.Unmarshal(data, &doc) != nil || doc.Version < 1 {
		corrupt := s.path + "." + time.Now().UTC().Format("20060102T150405Z") + ".corrupt"
		if err := os.Rename(s.path, corrupt); err != nil {
			return nil, fmt.Errorf("set aside unreadable %s: %w", s.path, err)
		}
		log.Printf("settings: %s was unreadable; moved to %s and started with defaults", s.path, corrupt)
		return s, nil
	}
	if doc.Version > Version {
		s.readOnly = true
		log.Printf("settings: %s is version %d, newer than %d; applying known keys and refusing writes", s.path, doc.Version, Version)
	}
	s.doc = doc
	return s, nil
}

// Persistent reports whether changes survive a restart.
func (s *Store) Persistent() bool { return s.path != "" && !s.readOnly }

// SpeedTestProviders returns the saved provider switches; a provider absent
// from the map runs.
func (s *Store) SpeedTestProviders() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.doc.SpeedTest == nil {
		return nil
	}
	return maps.Clone(s.doc.SpeedTest.Providers)
}

// SetSpeedTestProviders saves the switch of every configured provider.
// Nothing changes when the write fails.
func (s *Store) SetSpeedTestProviders(providers map[string]bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readOnly {
		return ErrNewerVersion
	}
	doc := s.doc
	doc.Version = max(doc.Version, Version)
	doc.SpeedTest = &speedTest{Providers: maps.Clone(providers)}
	if s.path != "" {
		if err := write(s.path, doc); err != nil {
			return err
		}
	}
	s.doc = doc
	return nil
}

// write replaces path atomically: a power cut leaves the old or the new file.
func write(path string, doc document) error {
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(data) > MaxFileBytes {
		return fmt.Errorf("settings.json would exceed %d bytes", MaxFileBytes)
	}
	dir := filepath.Dir(path)
	tmp, err := os.OpenFile(path+".tmp", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // G304: settings.json path configured by CLI flag
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(path+".tmp", path)
	}
	if err != nil {
		_ = os.Remove(path + ".tmp")
		return err
	}
	if d, err := os.Open(dir); err == nil { //nolint:gosec // G304: settings.json parent dir configured by CLI flag
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
