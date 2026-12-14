package remote

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// HostsCacheName is the inventory snapshot the daemon keeps in its state
// directory for the PreToolUse guard (`adhoc hook`), which must answer
// within its latency budget without parsing ssh configs or dialing the
// daemon.
const HostsCacheName = "hosts-cache.json"

// hostsCacheVersion is bumped when the file's meaning changes; readers
// reject other versions.
const hostsCacheVersion = 1

// maxHostsCache bounds what ReadHostsCache reads (a corrupt or hostile
// file must not stall the hook).
const maxHostsCache = 8 << 20

// HostsCache is the content of <StateDir>/hosts-cache.json.
type HostsCache struct {
	Version int       `json:"version"`
	Written time.Time `json:"written"`
	Hosts   []Host    `json:"hosts"`
	// Sources and Globs are the inventory's source files and Include
	// patterns (Inventory.Files/Globs). The guard protects them without
	// parsing the ssh config, and treats the cache as stale when one
	// changed. A cache written without them (before v0.10) is stale.
	Sources []string `json:"sources,omitempty"`
	Globs   []string `json:"globs,omitempty"`
}

// HostsCacheFile is the cache path under stateDir (paths.Paths.StateDir).
func HostsCacheFile(stateDir string) string { return filepath.Join(stateDir, HostsCacheName) }

// WriteHostsCache is WriteHostsCacheAt stamped now.
func WriteHostsCache(path string, hosts []Host) error {
	return WriteHostsCacheAt(path, hosts, time.Now())
}

// WriteHostsCacheAt atomically replaces path with hosts (a temp file in
// the same directory, synced and renamed over it, mode 0600), so a
// concurrent reader sees either the old or the new inventory, never a
// torn file. loaded is when the caller started reading the source files:
// readers trust the cache only while it is newer than every source, so a
// source edited during the load must not look older than the cache.
func WriteHostsCacheAt(path string, hosts []Host, loaded time.Time) error {
	return writeHostsCache(path, HostsCache{Hosts: hosts}, loaded)
}

// WriteInventoryCache is WriteHostsCacheAt for a whole inventory: it also
// records the inventory's source files and Include patterns. Only the
// daemon writes the cache: the sync can take seconds on a busy disk.
func WriteInventoryCache(path string, inv Inventory, loaded time.Time) error {
	sweepHostsCacheTemps(filepath.Dir(path), time.Now())
	return writeHostsCache(path, HostsCache{Hosts: inv.Hosts, Sources: inv.Files, Globs: inv.Globs}, loaded)
}

// hostsCacheTemp is the os.CreateTemp pattern of a cache being written.
const hostsCacheTemp = ".hosts-cache-*"

// hostsCacheTempAge is how old a temp file must be to count as left
// behind: no write takes this long.
const hostsCacheTempAge = 10 * time.Minute

// sweepHostsCacheTemps removes the temp files that writers killed before
// their rename left in dir (up to v0.11.2 the guard hook wrote the cache
// too, and left one at every timeout). Best effort.
func sweepHostsCacheTemps(dir string, now time.Time) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if ok, _ := filepath.Match(hostsCacheTemp, e.Name()); !ok || !e.Type().IsRegular() {
			continue
		}
		if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > hostsCacheTempAge {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func writeHostsCache(path string, c HostsCache, loaded time.Time) error {
	if c.Hosts == nil {
		c.Hosts = []Host{}
	}
	c.Version, c.Written = hostsCacheVersion, loaded.UTC()
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, hostsCacheTemp)
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(append(data, '\n'))
	if werr == nil {
		werr = f.Sync()
	}
	cerr := f.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, 0o600)
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return werr
	}
	return nil
}

// ReadHostsCache reads a cache written by WriteHostsCache. A missing file
// is an error satisfying errors.Is(err, fs.ErrNotExist); callers (the
// guard) then check commands against an empty inventory.
func ReadHostsCache(path string) (HostsCache, error) {
	f, err := os.Open(path)
	if err != nil {
		return HostsCache{}, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil {
		return HostsCache{}, err
	} else if !st.Mode().IsRegular() || st.Size() > maxHostsCache {
		return HostsCache{}, fmt.Errorf("remote: %s is not a regular file of at most %d bytes", path, maxHostsCache)
	}
	var c HostsCache
	if err := json.NewDecoder(f).Decode(&c); err != nil {
		return HostsCache{}, fmt.Errorf("remote: %s: %w", path, err)
	}
	if c.Version != hostsCacheVersion {
		return HostsCache{}, fmt.Errorf("remote: %s: unsupported version %d", path, c.Version)
	}
	return c, nil
}
