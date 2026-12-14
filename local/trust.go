package local

import (
	"errors"
	"path/filepath"
	"sync"
	"time"
)

// ErrUntrusted is what runGit answers for a checkout that is not on the trust
// list. Git reads a repository's own configuration, and some of it names a
// program to run, so git is never started in a checkout the user has not
// trusted, whoever asked.
var ErrUntrusted = errors.New("not run: this checkout is not trusted")

// trusted is the set of checkouts git may run in, as the exact paths
// discovery reports. It starts empty, so a process that never loads a list
// runs git nowhere.
var trusted struct {
	sync.RWMutex
	paths map[string]struct{}
}

// SetTrusted replaces the set of checkouts git may run in.
func SetTrusted(paths []string) {
	next := make(map[string]struct{}, len(paths))
	for _, p := range paths {
		next[filepath.Clean(p)] = struct{}{}
	}
	trusted.Lock()
	trusted.paths = next
	trusted.Unlock()
}

// Trusted reports whether git may run in path.
func Trusted(path string) bool {
	trusted.RLock()
	defer trusted.RUnlock()
	_, ok := trusted.paths[filepath.Clean(path)]
	return ok
}

// untrustedRepo is what an untrusted checkout reports: where it is and which
// repository it belongs to, both read from disk without starting git, and
// nothing that only git could have said.
func untrustedRepo(path string) Repo {
	r := Repo{
		Path:       path,
		Name:       filepath.Base(path),
		ObservedAt: time.Now(),
	}
	r.Group, r.Main = commonDir(path)
	return r
}

// UntrustedCount is how many checkouts are listed without having been
// inspected, because nobody has trusted them yet. Stale registrations do not
// count: they have no directory to trust.
func UntrustedCount(repos []Repo) int {
	n := 0
	for _, r := range repos {
		if !r.Trusted && r.Prunable == "" {
			n++
		}
	}
	return n
}
