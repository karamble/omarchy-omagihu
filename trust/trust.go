// Package trust records the checkouts the user has said git may run in.
//
// Git reads a repository's own .git/config, and several of its settings name
// a program for git to run: core.fsmonitor on every status, core.sshCommand and
// credential helpers on every fetch, filter drivers, hooks. A clone never
// carries those over from the remote, but a checkout copied or unpacked with
// its .git directory does. Discovery finds every checkout under the roots;
// this list is what decides which of them git is ever run in.
//
// The list is written only by the helper on the user's say, never by the
// daemon, its HTTP API or its MCP tools: holding the bearer token is not the
// same as being the user, and an agent must not be able to widen it.
package trust

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"

	"github.com/karamble/omarchy-omagihu/store"
)

// FileName is the list's name inside the configuration directory.
const FileName = "trusted.json"

// List is the trusted checkouts, as the absolute paths discovery reports.
type List struct {
	Version int      `json:"version"`
	Repos   []string `json:"repos"`
}

// PathFor places the list beside the account store, so a daemon started with
// --config reads the list that belongs with it.
func PathFor(accountsPath string) string {
	return filepath.Join(filepath.Dir(accountsPath), FileName)
}

// Load reads the list at path. A missing file is an empty list: nothing is
// trusted until the user says so. A file that is not private, or is a link,
// is refused rather than read.
func Load(path string) (*List, error) {
	dir, err := store.Shared(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	raw, err := dir.Read(filepath.Base(path), 0o600)
	if errors.Is(err, fs.ErrNotExist) {
		return &List{Version: 1}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	var l List
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	// Anything that is not a clean absolute path cannot match a discovered
	// checkout, so it is dropped rather than carried along.
	kept := l.Repos[:0]
	for _, p := range l.Repos {
		if filepath.IsAbs(p) && filepath.Clean(p) == p {
			kept = append(kept, p)
		}
	}
	l.Repos = kept
	l.normalise()
	return &l, nil
}

// Save writes the list atomically at 0600 through the open configuration
// directory.
func (l *List) Save(path string) error {
	l.normalise()
	if l.Version == 0 {
		l.Version = 1
	}
	raw, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding the trust list: %w", err)
	}
	raw = append(raw, '\n')
	dir, err := store.Shared(filepath.Dir(path))
	if err != nil {
		return err
	}
	return dir.Write(filepath.Base(path), raw, 0o600)
}

// Has reports whether path is trusted.
func (l *List) Has(path string) bool {
	_, found := slices.BinarySearch(l.Repos, path)
	return found
}

// Add trusts each path and returns the ones that were not trusted already.
// A path must be absolute and clean, the form discovery reports.
func (l *List) Add(paths ...string) ([]string, error) {
	var added []string
	for _, p := range paths {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return nil, fmt.Errorf("%q is not a clean absolute path", p)
		}
	}
	for _, p := range paths {
		if l.Has(p) || slices.Contains(added, p) {
			continue
		}
		added = append(added, p)
	}
	l.Repos = append(l.Repos, added...)
	l.normalise()
	return added, nil
}

// Remove withdraws trust from each path and returns the ones that had it.
func (l *List) Remove(paths ...string) []string {
	var removed []string
	l.Repos = slices.DeleteFunc(l.Repos, func(p string) bool {
		if slices.Contains(paths, p) {
			removed = append(removed, p)
			return true
		}
		return false
	})
	return removed
}

func (l *List) normalise() {
	slices.Sort(l.Repos)
	l.Repos = slices.Compact(l.Repos)
	if l.Repos == nil {
		l.Repos = []string{}
	}
}
