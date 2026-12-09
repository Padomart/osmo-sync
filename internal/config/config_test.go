package config

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// unixModes: Windows has no Unix permission bits; os.Stat reports 0666 or 0444 there.
var unixModes = runtime.GOOS != "windows"

func TestLoadCreatesPrivateConfig(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "osmo-sync")
	t.Setenv("OSMO_SYNC_CONFIG_DIR", dir)

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{8}$`).MatchString(c.Identifier) || len(c.Identifier) != 32 {
		t.Fatalf("identifier %q has the wrong shape", c.Identifier)
	}
	st, err := os.Stat(c.Path())
	if err != nil {
		t.Fatal(err)
	}
	if unixModes && st.Mode().Perm() != 0o600 {
		t.Fatalf("config mode %v, want 0600", st.Mode().Perm())
	}
	if d, _ := os.Stat(dir); unixModes && d.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v, want 0700", d.Mode().Perm())
	}

	cam := c.Camera("ble-id")
	cam.SSID, cam.Password = "OsmoAction5Pro-ABCD", "pw"
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	c2, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c2.Identifier != c.Identifier {
		t.Fatal("identifier changed between loads")
	}
	if got := c2.Cameras["ble-id"]; got == nil || got.Password != "pw" || got.SSID != "OsmoAction5Pro-ABCD" {
		t.Fatalf("camera not persisted: %+v", got)
	}
}

func TestLoadTightensPermissions(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("OSMO_SYNC_CONFIG_DIR", dir)
	p := filepath.Join(dir, "config.json")
	if err := os.WriteFile(p, []byte(`{"identifier":"x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(p); unixModes && st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", st.Mode().Perm())
	}
}

func TestIdentifiersDiffer(t *testing.T) {
	a, _ := NewIdentifier()
	b, _ := NewIdentifier()
	if a == b {
		t.Fatal("two identifiers are equal")
	}
}

// A config in the old ~/.config/osmo-sync is moved to the new directory once, with its
// identifier, and the old copy (it holds a Wi-Fi password) is removed.
func TestMigratesLegacyConfig(t *testing.T) {
	root := t.TempDir()
	oldDir, newDir := filepath.Join(root, "old"), filepath.Join(root, "new")
	os.MkdirAll(oldDir, 0o700)
	os.WriteFile(filepath.Join(oldDir, "config.json"), []byte(`{"identifier":"abc","cameras":{}}`), 0o600)
	saved := legacyDir
	legacyDir = func() (string, error) { return oldDir, nil }
	defer func() { legacyDir = saved }()

	moved, err := migrateLegacy(filepath.Join(newDir, "config.json"))
	if err != nil || !moved {
		t.Fatalf("moved=%v err=%v", moved, err)
	}
	b, err := os.ReadFile(filepath.Join(newDir, "config.json"))
	if err != nil || !strings.Contains(string(b), `"identifier":"abc"`) {
		t.Fatalf("%s %v", b, err)
	}
	if st, _ := os.Stat(filepath.Join(newDir, "config.json")); unixModes && st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	if _, err := os.Stat(filepath.Join(oldDir, "config.json")); !os.IsNotExist(err) {
		t.Fatal("old config left behind")
	}
	if moved, _ := migrateLegacy(filepath.Join(newDir, "config.json")); moved {
		t.Fatal("moved twice")
	}
}

// The remote identity is minted once, saved with the file's mode, and kept.
func TestRemoteIdentity(t *testing.T) {
	dir := t.TempDir()
	c, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.Remote != nil {
		t.Fatal("minted before first use")
	}
	id, mac, err := c.RemoteIdentity()
	if err != nil || id == 0 || mac[0]&0x03 != 0x02 {
		t.Fatalf("id %08x mac %x err %v", id, mac, err)
	}
	c2, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	id2, mac2, err := c2.RemoteIdentity()
	if err != nil || id2 != id || mac2 != mac {
		t.Fatalf("not kept: %08x %x", id2, mac2)
	}
	if st, err := os.Stat(c.Path()); err != nil || (unixModes && st.Mode().Perm() != 0o600) {
		t.Fatalf("mode %v %v", st.Mode(), err)
	}
}
