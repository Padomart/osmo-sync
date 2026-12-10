// Package config persists osmo-sync's identity and per-camera Wi-Fi credentials in
// <user config dir>/osmo-sync/config.json (directory 0700, file 0600). The user config
// dir is os.UserConfigDir: ~/.config on Linux, ~/Library/Application Support on macOS,
// %AppData% on Windows.
package config

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// SharedIdentifier is a fixed pairing identifier that third-party DJI clients present
// to every camera (--shared-identifier). A camera that already approved it pairs silently.
const SharedIdentifier = "284ae5b8d76b3375a04a6417ad71bea3"

// Camera is what we remember about one camera, keyed by its BLE ID.
type Camera struct {
	Name     string    `json:"name"`
	SSID     string    `json:"ssid,omitempty"`
	Password string    `json:"password,omitempty"`
	PairedAt time.Time `json:"paired_at,omitempty"`
	// Identifier is the identity the camera approved; pairing again with it is silent.
	Identifier string `json:"identifier,omitempty"`
	// LastSync is when the last successful sync with this camera ended (this
	// computer's clock).
	LastSync time.Time `json:"last_sync,omitzero"`
	// SyncedThrough is the capture time of the newest file on the camera at that sync,
	// in the camera's clock: the next sync takes files from this time on.
	SyncedThrough time.Time `json:"synced_through,omitzero"`
	// SyncedNumbers is the highest file number (the NNNN in DJI_<time>_NNNN_D.MP4) per
	// storage and folder at that sync.
	SyncedNumbers map[string]int `json:"synced_numbers,omitempty"`
	// RemoteApprovedAt is when the camera last accepted this install as a remote
	// (R-SDK); zero if it never did. With it set, connecting asks to reconnect
	// instead of to pair.
	RemoteApprovedAt time.Time `json:"remote_approved_at,omitzero"`
}

// Remote is this install's identity as a Bluetooth remote (R-SDK): a random device
// id and a random locally administered MAC, minted once. It identifies this computer
// to the camera; it is never logged.
type Remote struct {
	DeviceID uint32 `json:"device_id"`
	MAC      string `json:"mac"` // 12 hex digits
}

// Settings are the user's preferences, set in the terminal UI.
type Settings struct {
	Dest    string `json:"dest,omitempty"`    // destination folder; "" = the default
	Storage string `json:"storage,omitempty"` // storage shown first: "", "sd" or "internal"
	Debug   bool   `json:"debug,omitempty"`   // write a debug log
}

// Config is the whole file.
type Config struct {
	// Identifier is this install's own pairing identity, minted once.
	Identifier string             `json:"identifier"`
	Cameras    map[string]*Camera `json:"cameras,omitempty"`
	// Remote is minted on the first use of a remote (status) command.
	Remote   *Remote  `json:"remote,omitempty"`
	Settings Settings `json:"settings,omitzero"`

	path string
}

// Dir returns <user config dir>/osmo-sync, or $OSMO_SYNC_CONFIG_DIR if set (tests).
func Dir() (string, error) {
	if d := os.Getenv("OSMO_SYNC_CONFIG_DIR"); d != "" {
		return d, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "osmo-sync"), nil
}

// legacyDir is where versions before the switch to os.UserConfigDir kept the config
// on every OS. On Linux it is usually the same directory as Dir.
var legacyDir = func() (string, error) {
	if os.Getenv("OSMO_SYNC_CONFIG_DIR") != "" {
		return "", errors.New("config dir overridden")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "osmo-sync"), nil
}

// migrateLegacy moves a config from legacyDir to path once, so the pairing identity
// (and the camera's approval of it) survives the move. It reports whether it moved one.
func migrateLegacy(path string) (bool, error) {
	dir, err := legacyDir()
	if err != nil {
		return false, nil
	}
	old := filepath.Join(dir, "config.json")
	if filepath.Clean(old) == filepath.Clean(path) {
		return false, nil
	}
	b, err := os.ReadFile(old)
	if err != nil {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, err
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return false, err
	}
	os.Remove(old) // it holds the camera's Wi-Fi password: do not leave a copy behind
	os.Remove(dir) // only if empty
	return true, nil
}

// Load reads the config, creating a fresh one (with a new identifier) if absent.
// A file with permissions wider than 0600 is tightened.
func Load() (*Config, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	return load(dir, true)
}

// LoadDir is Load from config.json in dir. It never moves a legacy config there.
func LoadDir(dir string) (*Config, error) { return load(dir, false) }

func load(dir string, migrate bool) (*Config, error) {
	c := &Config{path: filepath.Join(dir, "config.json")}
	if _, err := os.Stat(c.path); migrate && errors.Is(err, fs.ErrNotExist) {
		if _, err := migrateLegacy(c.path); err != nil {
			return nil, fmt.Errorf("moving the config to %s: %w", c.path, err)
		}
	}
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
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(c.path, append(b, '\n'))
}

// WriteFileAtomic writes b to path with mode 0600 through a temporary file and a
// rename, so a reader never sees half a file. The directory is created 0700.
func WriteFileAtomic(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(dir, 0o700)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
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

// NewIdentifier mints a per-install identity: a random UUID string truncated to 32
// characters (8-4-4-4-8). The camera accepts any 32-character ASCII identifier.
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

// RemoteIdentity returns the remote identity, minting and saving it on first use.
func (c *Config) RemoteIdentity() (deviceID uint32, mac [6]byte, err error) {
	if c.Remote != nil {
		b, err := hex.DecodeString(c.Remote.MAC)
		if err == nil && len(b) == 6 && c.Remote.DeviceID != 0 {
			copy(mac[:], b)
			return c.Remote.DeviceID, mac, nil
		}
	}
	r, err := NewRemote()
	if err != nil {
		return 0, mac, err
	}
	c.Remote = r
	if err := c.Save(); err != nil {
		return 0, mac, err
	}
	return c.RemoteIdentity()
}

// NewRemote mints a remote identity: a non-zero random device id and a random
// unicast, locally administered MAC (it names no real adapter).
func NewRemote() (*Remote, error) {
	var b [10]byte
	for {
		if _, err := rand.Read(b[:]); err != nil {
			return nil, err
		}
		if id := binary.LittleEndian.Uint32(b[:4]); id != 0 {
			mac := b[4:10]
			mac[0] = mac[0]&^0x01 | 0x02
			return &Remote{DeviceID: id, MAC: hex.EncodeToString(mac)}, nil
		}
	}
}
