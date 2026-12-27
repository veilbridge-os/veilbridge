package openwrt

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/veilbridge-os/veilbridge/internal/core"
)

type durableFile interface {
	io.WriteCloser
	Sync() error
	Name() string
	Chmod(os.FileMode) error
}

// The zero value uses the filesystem. Tests inject failures at each barrier.
type storage struct {
	create  func(string, string) (durableFile, error)
	rename  func(string, string) error
	syncDir func(string) error
}

func syncPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func (s storage) sync(path string) error {
	if s.syncDir != nil {
		return s.syncDir(path)
	}
	return syncPath(path)
}

func ensureDir(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	// Both the state directory and its snapshots child may be new.
	return syncPath(filepath.Dir(dir))
}

func (s storage) replace(path string, data []byte, mode os.FileMode) (err error) {
	return s.replaceAfter(path, data, mode, nil)
}

// Stage and flush all dependent files before publishing any of them.
// A full filesystem during staging leaves the previous generation intact.
func (s storage) replaceAfter(path string, data []byte, mode os.FileMode, before func() error) (err error) {
	dir := filepath.Dir(path)
	create := s.create
	if create == nil {
		create = func(dir, pattern string) (durableFile, error) { return os.CreateTemp(dir, pattern) }
	}
	f, err := create(dir, ".vb-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	published := false
	defer func() {
		if !published {
			err = errors.Join(err, os.Remove(tmp))
		}
	}()
	n, err := f.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if before != nil {
		if err := before(); err != nil {
			return err
		}
	}
	rename := s.rename
	if rename == nil {
		rename = os.Rename
	}
	if err = rename(tmp, path); err != nil {
		return err
	}
	published = true
	if err = s.sync(dir); err != nil {
		return errors.Join(core.ErrUncertain, err)
	}
	return nil
}
