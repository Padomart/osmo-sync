// Package config persists osmo-sync's identity and per-camera Wi-Fi credentials in
// ~/.config/osmo-sync/config.json (directory 0700, file 0600).
package config

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// OsmosisIdentifier is the fixed identifier Osmosis presents to every camera.
// $SRC/duml/Payloads.kt:38 (via --osmosis-identifier).
const OsmosisIdentifier = "284ae5b8d76b3375a04a6417ad71bea3"

// Camera is what we remember about one camera, keyed by its BLE ID.
type Camera struct {
	Name     string    `json:"name"`
	SSID     string    `json:"ssid,omitempty"`
	Password string    `json:"password,omitempty"`
	PairedAt time.Time `json:"paired_at,omitempty"`
	// Identifier is the identity the camera approved; pairing again with it is silent.
	Identifier string `json:"identifier,omitempty"`
}

// Config is the whole file.
type Config struct {
	// Identifier is this install's own pairing identity, minted once.
	Identifier string             `json:"identifier"`
	Cameras    map[string]*Camera `json:"cameras,omitempty"`

	path string
}

// Dir returns ~/.config/osmo-sync (or $OSMO_SYNC_CONFIG_DIR, for tests).
func Dir() (string, error) {
	if d := os.Getenv("OSMO_SYNC_CONFIG_DIR"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "osmo-sync"), nil
}

// Load reads the config, creating a fresh one (with a new identifier) if absent.
// A file with permissions wider than 0600 is tightened.
func Load() (*Config, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	c := &Config{path: filepath.Join(dir, "config.json")}
	b, err := os.ReadFile(c.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(b, c); err != nil {
			return nil, fmt.Errorf("%s: %w", c.path, err)
		}
		if st, err := os.Stat(c.path); err == nil && st.Mode().Perm() != 0o600 {
			if err := os.Chmod(c.path, 0o600); err != nil {
				return nil, err
			}
		}
	}
	if c.Cameras == nil {
		c.Cameras = map[string]*Camera{}
	}
	if c.Identifier == "" {
		id, err := NewIdentifier()
		if err != nil {
			return nil, err
		}
		c.Identifier = id
		if err := c.Save(); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// Path is the config file location.
func (c *Config) Path() string { return c.path }

// Save writes the file atomically with mode 0600 inside a 0700 directory.
func (c *Config) Save() error {
	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(dir, 0o700)
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".config-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), c.path)
}

// Camera returns the entry for a BLE ID, creating it.
func (c *Config) Camera(id string) *Camera {
	cam := c.Cameras[id]
	if cam == nil {
		cam = &Camera{}
		c.Cameras[id] = cam
	}
	return cam
}

// NewIdentifier mints a per-install identity in the shape Osmosis uses for its own:
// a random UUID string truncated to 32 characters (8-4-4-4-8).
// $SRC/duml/Payloads.kt:47-60 (newInstallIdentity = randomUUID().toString().take(32)).
// It must be minted once and persisted: a new one per run would ask for approval on
// every connect and use up a remembered-pairing slot each time.
func NewIdentifier() (string, error) {
	var u [16]byte
	if _, err := rand.Read(u[:]); err != nil {
		return "", err
	}
	u[6] = u[6]&0x0f | 0x40 // version 4
	u[8] = u[8]&0x3f | 0x80 // RFC 4122 variant
	s := fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
	return s[:32], nil
}
