package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

func (s *Store) mutex() *sync.Mutex {
	l, _ := fileLocks.LoadOrStore(s.path, &sync.Mutex{})
	return l.(*sync.Mutex)
}

// A custom path can share the default directory, even via an alias.
func managedDirectory(dir string) bool {
	home := filepath.Dir(DefaultPath)
	if dir == home {
		return true
	}
	info, err := os.Stat(home)
	if err != nil {
		return false
	}
	other, err := os.Stat(dir)
	return err == nil && os.SameFile(info, other)
}

// A command such as -set-password can run in another process. Keep a
// separate lock: the network journal may already hold the directory lock.
// Writers share it from before CreateTemp through rename or error cleanup.
func tempLock(dir string, sweep *os.File) (*os.File, error) {
	parent, name, how := unix.AT_FDCWD, filepath.Join(dir, ".config.lock"), unix.LOCK_SH
	if sweep != nil {
		parent, name, how = int(sweep.Fd()), ".config.lock", unix.LOCK_EX|unix.LOCK_NB
	}
	fd, err := unix.Openat(parent, name, unix.O_CREAT|unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	var st unix.Stat_t
	if err = unix.Fstat(int(f.Fd()), &st); err != nil || st.Mode != unix.S_IFREG|0600 || st.Uid != uint32(os.Geteuid()) || st.Nlink != 1 {
		f.Close()
		return nil, os.ErrPermission
	}
	if err = unix.Flock(int(f.Fd()), how); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// os.CreateTemp substitutes a decimal uint32 without leading zeroes.
func configTemp(name string) bool {
	digits, ok := strings.CutPrefix(name, ".config-")
	if !ok {
		return false
	}
	digits, ok = strings.CutSuffix(digits, ".tmp")
	if !ok {
		return false
	}
	n, err := strconv.ParseUint(digits, 10, 32)
	return err == nil && strconv.FormatUint(n, 10) == digits
}

// CleanupTemps is best effort. Only the default private directory reserves
// these names. An arbitrary -config may share a directory with other apps.
func (s *Store) CleanupTemps() {
	if s.path != DefaultPath {
		return
	}
	s.cleanupTemps()
}

func (s *Store) cleanupTemps() {
	mu := s.mutex()
	mu.Lock()
	defer mu.Unlock()
	dir := filepath.Dir(s.path)
	d, err := os.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return
	}
	defer d.Close()
	fd := int(d.Fd())
	var stat unix.Stat_t
	if unix.Fstat(fd, &stat) != nil || stat.Mode != unix.S_IFDIR|0700 || stat.Uid != uint32(os.Geteuid()) {
		return
	}
	// Never remove a possible referent of a redirected live config.
	err = unix.Fstatat(fd, filepath.Base(s.path), &stat, unix.AT_SYMLINK_NOFOLLOW)
	if err != unix.ENOENT && (err != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG) {
		return
	}

	lock, err := tempLock(dir, d)
	if err != nil {
		return
	}
	defer lock.Close()
	names, err := d.Readdirnames(-1)
	if err != nil {
		return
	}
	for _, name := range names {
		if !configTemp(name) {
			continue
		}
		var st unix.Stat_t
		if unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || st.Mode != unix.S_IFREG|0600 || st.Nlink != 1 || st.Uid != uint32(os.Geteuid()) {
			continue
		}
		_ = unix.Unlinkat(fd, name, 0)
	}
}
