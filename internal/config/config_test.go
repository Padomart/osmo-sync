package config

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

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
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("config mode %v, want 0600", st.Mode().Perm())
	}
	if d, _ := os.Stat(dir); d.Mode().Perm() != 0o700 {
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
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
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
