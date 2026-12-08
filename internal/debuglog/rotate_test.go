package debuglog

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"testing"
	"time"
)

func TestCreateRotates(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	// 25 older logs, a log in a subdirectory's name, and files that are not ours.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Hour)
	var old []string
	for i := range 25 {
		name := fmt.Sprintf("osmo-sync-20261201-1000%02d.log", i)
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, base.Add(time.Duration(i)*time.Second), base.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
		old = append(old, name)
	}
	for _, name := range []string{"notes.txt", "osmo-sync-config.json", "other.log"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	l, err := Create(dir, 20)
	if err != nil {
		t.Fatal(err)
	}
	l.Eventf("hello")
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(l.Path()) != dir {
		t.Errorf("log at %s, want in %s", l.Path(), dir)
	}
	if runtime.GOOS != "windows" {
		for p, want := range map[string]os.FileMode{dir: 0o700, l.Path(): 0o600} {
			if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
				t.Errorf("%s: mode %v, want %v (%v)", p, fi.Mode().Perm(), want, err)
			}
		}
	}

	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	// Kept: the new log, the 19 newest old ones, and the files that are not logs.
	want := map[string]bool{filepath.Base(l.Path()): true, "notes.txt": true, "osmo-sync-config.json": true, "other.log": true}
	for _, n := range old[6:] {
		want[n] = true
	}
	if len(names) != len(want) {
		t.Errorf("%d files left, want %d: %v", len(names), len(want), names)
	}
	for _, n := range names {
		if !want[n] {
			t.Errorf("%s should have been rotated away", n)
		}
	}
}

func TestCreateSameSecond(t *testing.T) {
	dir := t.TempDir()
	a, err := Create(dir, 20)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Create(dir, 20)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if a.Path() == b.Path() {
		t.Fatalf("two logs share %s", a.Path())
	}
}
