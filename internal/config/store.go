package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/crypto/bcrypt"
)

// DefaultPath is where the config lives when no explicit path is given.
const DefaultPath = "/etc/veilbridge/config.json"

// Store loads and saves the config document at a fixed path. Writes are atomic:
// a temp file in the same directory is written, fsync'd, then renamed over the
// target, so a crash mid-write never corrupts the live config (D-4).
type Store struct {
	path string
}

// NewStore returns a Store backed by path (DefaultPath if empty).
func NewStore(path string) *Store {
	if path == "" {
		path = DefaultPath
	}
	return &Store{path: path}
}

// Path returns the file path this store uses.
func (s *Store) Path() string { return s.path }

// Load reads the document. If the file does not exist, it returns Default() and
// no error — first run is not a failure.
func (s *Store) Load() (*Document, error) { return s.load(true) }

// A live tunnel must distinguish first-run defaults from an explicit deselection.
func (s *Store) LoadSelection() (*Document, error) { return s.load(false) }

func (s *Store) load(firstRun bool) (*Document, error) {
	b, err := os.ReadFile(s.path)
	if firstRun && errors.Is(err, os.ErrNotExist) {
		return Default(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("config: read %s: %w", s.path, err)
	}
	// An empty or whitespace-only file is first run, not corruption: a truncated
	// write or an external `touch` must not wedge the daemon (same as missing).
	if firstRun && len(bytes.TrimSpace(b)) == 0 {
		return Default(), nil
	}
	var d Document
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("config: parse %s: %w", s.path, err)
	}
	if !firstRun && d.Version != Version {
		return nil, errors.New("config: missing or unsupported version")
	}
	if d.Version == "" {
		d.Version = Version
	}
	return &d, nil
}

// Save writes the document atomically (temp file + rename within the same dir).
func (s *Store) Save(d *Document) error {
	if d == nil {
		return errors.New("config: cannot save nil document")
	}
	if d.Version == "" {
		d.Version = Version
	}
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return fmt.Errorf("config: marshal: %w", err)
	}

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("config: mkdir %s: %w", dir, err)
	}

	pattern := ".config-*.tmp"
	if managedDirectory(dir) {
		lock, err := tempLock(dir, nil)
		if err != nil {
			// Keep saves working even when the lock itself is unavailable.
			// Startup never sweeps this alternate namespace.
			pattern = ".config-unlocked-*.tmp"
		} else {
			defer lock.Close()
		}
	}
	tmp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return fmt.Errorf("config: temp file: %w", err)
	}
	tmpName := tmp.Name()
	// Best-effort cleanup if we bail before the rename.
	defer func() { _ = os.Remove(tmpName) }()

	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("config: chmod temp: %w", err)
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return fmt.Errorf("config: write temp: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("config: sync temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("config: close temp: %w", err)
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return fmt.Errorf("config: rename into place: %w", err)
	}
	return nil
}

// fileLocks serialises read-modify-write per file, not per Store: the daemon
// builds more than one Store on the same path (the API and the adapter each
// hold one), and a lock inside a Store would let them overwrite each other.
var fileLocks sync.Map // path -> *sync.Mutex

// Update loads the document, lets change modify it and saves it, with no
// other Update on the same file in between. If change returns an error,
// nothing is written.
func (s *Store) Update(change func(*Document) error) error {
	return s.update(change, false)
}

// RestoreBackup allows a complete replacement over syntactically broken JSON.
func (s *Store) RestoreBackup(change func(*Document) error) error {
	return s.update(change, true)
}

func (s *Store) update(change func(*Document) error, repair bool) error {
	mu := s.mutex()
	mu.Lock()
	defer mu.Unlock()
	d, err := s.Load()
	if _, broken := errors.AsType[*json.SyntaxError](err); repair && broken {
		d = Default()
	} else if err != nil {
		return err
	}
	if err := change(d); err != nil {
		return err
	}
	return s.Save(d)
}

func (d *Document) ValidateBackup() error {
	if err := d.SingleExit(); err != nil {
		return err
	}
	if _, err := bcrypt.Cost([]byte(d.Settings.PasswordHash)); err != nil || d.Version != Version {
		return errors.New("invalid backup")
	}
	ids := map[string]bool{}
	for _, node := range d.Nodes {
		if node.ID == "" || ids[node.ID] {
			return errors.New("invalid profile ID")
		}
		ids[node.ID] = true
	}
	if id := d.Settings.ActiveNodeID; id != "" && !ids[id] {
		return errors.New("unknown active profile")
	}
	return nil
}

// SetPassword stores the bcrypt hash of password in the document's settings.
func (d *Document) SetPassword(password string) error {
	if password == "" {
		return errors.New("config: empty password")
	}
	h, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("config: hash password: %w", err)
	}
	d.Settings.PasswordHash = string(h)
	return nil
}

// VerifyPassword reports whether password matches the stored hash. It returns
// false (no error) when no password has been set yet.
func (d *Document) VerifyPassword(password string) bool {
	if d.Settings.PasswordHash == "" {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(d.Settings.PasswordHash), []byte(password)) == nil
}
