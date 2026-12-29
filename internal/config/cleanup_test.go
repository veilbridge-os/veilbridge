package config

import (
	"os"
	"path/filepath"
	"testing"
)

func checkTempError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestAbandonedTemp(t *testing.T) {
	dir := t.TempDir()
	checkTempError(t, os.Chmod(dir, 0700))
	path := func(name string) string { return filepath.Join(dir, name) }
	s := NewStore(path("config.json"))
	checkTempError(t, s.Save(Default()))
	before, err := os.ReadFile(s.path)
	checkTempError(t, err)
	f, err := os.CreateTemp(dir, ".config-*.tmp")
	checkTempError(t, err)
	name := filepath.Base(f.Name())
	checkTempError(t, f.Close())
	for _, n := range []string{name, "config.json"} {
		st, err := os.Stat(path(n))
		checkTempError(t, err)
		if st.Mode() != 0600 {
			t.Errorf("%s: mode %v", n, st.Mode())
		}
	}
	keep := []string{
		"config.json.bak", "pending-apply.json", ".config-.tmp", ".config--1.tmp",
		".config-01.tmp", ".config-+1.tmp", ".config-4294967296.tmp", ".config-5.tmp.bak",
		".config-6xtmp", ".config-text.tmp", ".config-unlocked-2.tmp",
	}
	for _, n := range keep {
		checkTempError(t, os.WriteFile(path(n), []byte("keep"), 0600))
	}
	for _, n := range []string{".config-0.tmp", ".config-4294967295.tmp", ".config-7.tmp"} {
		checkTempError(t, os.WriteFile(path(n), nil, 0600))
	}
	checkTempError(t, os.Chmod(path(".config-7.tmp"), 0644))
	checkTempError(t, os.Link(path("config.json.bak"), path(".config-8.tmp")))
	checkTempError(t, os.Symlink(path("config.json.bak"), path(".config-9.tmp")))
	checkTempError(t, os.Mkdir(path(".config-10.tmp"), 0700))
	checkTempError(t, os.Mkdir(path("snapshots"), 0700))
	checkTempError(t, os.WriteFile(path("snapshots/.config-3.tmp"), []byte("keep"), 0600))

	// A custom -config with the same basename does not reserve the namespace.
	s.CleanupTemps()
	if _, err := os.Stat(f.Name()); err != nil {
		t.Fatal(err)
	}
	s.cleanupTemps()
	for _, n := range []string{name, ".config-0.tmp", ".config-4294967295.tmp"} {
		if _, err := os.Lstat(path(n)); !os.IsNotExist(err) {
			t.Errorf("left %s", n)
		}
	}
	for _, n := range append(keep, ".config-8.tmp", "snapshots/.config-3.tmp") {
		b, err := os.ReadFile(path(n))
		if err != nil || string(b) != "keep" {
			t.Errorf("changed %s", n)
		}
	}
	for _, n := range []string{".config-7.tmp", ".config-10.tmp"} {
		_, err := os.Lstat(path(n))
		checkTempError(t, err)
	}
	_, err = os.Readlink(path(".config-9.tmp"))
	checkTempError(t, err)
	after, err := os.ReadFile(s.path)
	checkTempError(t, err)
	if string(after) != string(before) {
		t.Error("changed config")
	}
}

func TestCleanupSkipsWriterAndLinks(t *testing.T) {
	dir := t.TempDir()
	checkTempError(t, os.Chmod(dir, 0700))
	s := NewStore(filepath.Join(dir, "config.json"))
	lock, err := tempLock(dir, nil)
	checkTempError(t, err)
	defer lock.Close()
	f, err := os.CreateTemp(dir, ".config-*.tmp")
	checkTempError(t, err)
	defer f.Close()
	s.cleanupTemps()
	_, err = f.WriteString("{}")
	checkTempError(t, err)
	checkTempError(t, f.Close())
	checkTempError(t, os.Rename(f.Name(), s.path))
	checkTempError(t, lock.Close())

	candidate := filepath.Join(dir, ".config-12.tmp")
	checkTempError(t, os.WriteFile(candidate, nil, 0600))
	alias := filepath.Join(t.TempDir(), "alias")
	checkTempError(t, os.Symlink(dir, alias))
	NewStore(filepath.Join(alias, "config.json")).cleanupTemps()
	_, err = os.Stat(candidate)
	checkTempError(t, err)
	checkTempError(t, os.Chmod(dir, 0755))
	s.cleanupTemps()
	_, err = os.Stat(candidate)
	checkTempError(t, err)
	checkTempError(t, os.Chmod(dir, 0700))
	s.cleanupTemps()
	if _, err = os.Stat(candidate); !os.IsNotExist(err) {
		t.Error("did not clean after writer finished")
	}
}

func TestRedirectedConfigAndLock(t *testing.T) {
	for _, name := range []string{"config.json", ".config.lock"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			checkTempError(t, os.Chmod(dir, 0700))
			target := filepath.Join(dir, ".config-42.tmp")
			checkTempError(t, os.WriteFile(target, []byte("keep"), 0600))
			link := filepath.Join(dir, name)
			checkTempError(t, os.Symlink(target, link))
			NewStore(filepath.Join(dir, "config.json")).cleanupTemps()
			_, err := os.Readlink(link)
			checkTempError(t, err)
			body, err := os.ReadFile(target)
			if err != nil || string(body) != "keep" {
				t.Error("changed link target")
			}
		})
	}
}
