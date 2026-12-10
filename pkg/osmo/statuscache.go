package osmo

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Padomart/osmo-sync/internal/config"
)

// How often the status cache is written while statuses keep coming (a change of
// mode, state, recording, sleep or heat is written at once), and how often State
// looks whether another process wrote it.
var (
	cacheEvery = 30 * time.Second
	cacheStat  = time.Second
)

// statusCache keeps each camera's last status in <config dir>/status/<id>.json, so
// State can show it (with its age) when no link is open, in this process or a
// later one. Files are 0600, written atomically.
type statusCache struct {
	dir string

	mu      sync.Mutex
	entries map[string]*cacheEntry
}

type cacheEntry struct {
	have    bool
	ks      KnownStatus // Live false
	mod     time.Time   // of the file when read or written
	size    int64       // likewise: two writes within one mtime tick differ in size, mostly
	checked time.Time   // when the file was last looked at

	written time.Time
	pending *KnownStatus // newer than the file, written by timer
	timer   *time.Timer
}

// cacheFile is what a cache file holds.
type cacheFile struct {
	Status CameraStatus `json:"status"`
	Seen   time.Time    `json:"seen"`
}

func newStatusCache(configDir string) *statusCache {
	return &statusCache{dir: filepath.Join(configDir, "status"), entries: map[string]*cacheEntry{}}
}

// path is the cache file of camera id. Identifiers are UUIDs or MAC addresses; any
// character a file name may not hold is replaced.
func (sc *statusCache) path(id string) string {
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return '_'
	}, id)
	return filepath.Join(sc.dir, name+".json")
}

func (sc *statusCache) entry(id string) *cacheEntry {
	e := sc.entries[id]
	if e == nil {
		e = &cacheEntry{}
		sc.entries[id] = e
	}
	return e
}

// get is the cached status of camera id, read again if the file changed.
func (sc *statusCache) get(id string) (KnownStatus, bool) {
	if sc == nil || id == "" {
		return KnownStatus{}, false
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	e := sc.entry(id)
	if e.pending != nil {
		return *e.pending, true
	}
	if now := time.Now(); now.Sub(e.checked) >= cacheStat {
		e.checked = now
		sc.loadLocked(id, e)
	}
	return e.ks, e.have
}

// loadLocked reads the file if it changed since it was last read. mu is held.
func (sc *statusCache) loadLocked(id string, e *cacheEntry) {
	st, err := os.Stat(sc.path(id))
	if err != nil || st.ModTime().Equal(e.mod) && st.Size() == e.size {
		return
	}
	b, err := os.ReadFile(sc.path(id))
	if err != nil {
		return
	}
	var f cacheFile
	if json.Unmarshal(b, &f) != nil || f.Seen.IsZero() {
		return
	}
	e.mod, e.size = st.ModTime(), st.Size()
	e.ks, e.have = KnownStatus{CameraStatus: f.Status, Seen: f.Seen}, true
}

// put records a status of camera id: written at once if it differs in what matters
// or the file is old, else by a timer.
func (sc *statusCache) put(id string, ks KnownStatus) {
	if sc == nil || id == "" {
		return
	}
	ks.Live = false
	sc.mu.Lock()
	defer sc.mu.Unlock()
	e := sc.entry(id)
	prev := e.ks
	if e.pending != nil {
		prev = *e.pending
	}
	if !e.have || significant(prev.CameraStatus, ks.CameraStatus) || time.Since(e.written) >= cacheEvery {
		e.pending = nil
		if e.timer != nil {
			e.timer.Stop()
			e.timer = nil
		}
		sc.writeLocked(id, e, ks)
		return
	}
	e.pending = &ks
	if e.timer == nil {
		e.timer = time.AfterFunc(time.Until(e.written.Add(cacheEvery)), func() { sc.flushOne(id) })
	}
}

// flush writes every pending status.
func (sc *statusCache) flush() {
	if sc == nil {
		return
	}
	sc.mu.Lock()
	var ids []string
	for id := range sc.entries {
		ids = append(ids, id)
	}
	sc.mu.Unlock()
	for _, id := range ids {
		sc.flushOne(id)
	}
}

func (sc *statusCache) flushOne(id string) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	e := sc.entry(id)
	if e.timer != nil {
		e.timer.Stop()
		e.timer = nil
	}
	if e.pending != nil {
		ks := *e.pending
		e.pending = nil
		sc.writeLocked(id, e, ks)
	}
}

// writeLocked writes ks to the file. A failure only costs the cache; it is tried
// again like any write (on a significant change, else after cacheEvery). mu is held.
func (sc *statusCache) writeLocked(id string, e *cacheEntry, ks KnownStatus) {
	e.ks, e.have = ks, true
	b, err := json.Marshal(cacheFile{Status: ks.CameraStatus, Seen: ks.Seen})
	if err != nil {
		return
	}
	p := sc.path(id)
	// On Windows the rename fails while another process reads the file: retry.
	for try := 0; ; try++ {
		if err = config.WriteFileAtomic(p, append(b, '\n')); err == nil || try == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.written = time.Now() // a failure, too, waits for the next change or cacheEvery
	if err != nil {
		return
	}
	if st, err := os.Stat(p); err == nil {
		e.mod, e.size = st.ModTime(), st.Size()
	}
}

// significant reports whether b differs from a in what a user interface shows
// first, or in what decides whether a media operation may run.
func significant(a, b CameraStatus) bool {
	return a.Mode != b.Mode || a.State != b.State || a.Recording != b.Recording || a.Asleep != b.Asleep ||
		a.Overheat != b.Overheat
}
