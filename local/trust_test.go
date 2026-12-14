package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/karamble/omarchy-omagihu/trust"
)

// trustForTest adds paths to the trusted set for the length of one test and
// puts the previous set back afterwards.
func trustForTest(t *testing.T, paths ...string) {
	t.Helper()
	prev := trustedNow()
	SetTrusted(append(slices.Clone(prev), paths...))
	t.Cleanup(func() { SetTrusted(prev) })
}

// keepTrust restores the trusted set after a test that lets a watcher load a
// list of its own.
func keepTrust(t *testing.T) {
	t.Helper()
	prev := trustedNow()
	t.Cleanup(func() { SetTrusted(prev) })
}

func trustedNow() []string {
	trusted.RLock()
	defer trusted.RUnlock()
	out := make([]string, 0, len(trusted.paths))
	for p := range trusted.paths {
		out = append(out, p)
	}
	return out
}

func totalGitRuns() int {
	gitRuns.Lock()
	defer gitRuns.Unlock()
	n := 0
	for _, c := range gitRuns.n {
		n += c
	}
	return n
}

// plainRepo makes a checkout under root that nobody has trusted.
func plainRepo(t *testing.T, root, name string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	write(t, filepath.Join(dir, "README.md"), "hello\n")
	git(t, dir, "init", "--quiet", "--initial-branch=main")
	git(t, dir, "add", "README.md")
	git(t, dir, "commit", "--quiet", "-m", "initial commit")
	return dir
}

// hostileRepo is the case the trust list exists for: a checkout copied in with
// its .git directory, whose own configuration names a program for git status
// (core.fsmonitor) and for git fetch (core.sshCommand) to run. The program
// leaves a marker, so a test can see whether git ever ran it.
func hostileRepo(t *testing.T, root string) (dir, marker string) {
	t.Helper()
	dir = plainRepo(t, root, "copied")
	git(t, dir, "remote", "add", "origin", "ssh://example.invalid/r.git")

	scratch := t.TempDir()
	marker = filepath.Join(scratch, "ran")
	hook := filepath.Join(scratch, "hook.sh")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ntouch '"+marker+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "config", "core.fsmonitor", hook)
	git(t, dir, "config", "core.sshCommand", hook)
	// Whatever the fixture's own git calls set off is not the test.
	_ = os.Remove(marker)
	return dir, marker
}

func ran(marker string) bool {
	_, err := os.Stat(marker)
	return err == nil
}

func TestRunGitRefusesAnUntrustedCheckout(t *testing.T) {
	dir := plainRepo(t, t.TempDir(), "repo")
	resetGitRuns()

	if _, err := runGit(t.Context(), dir, "status"); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("runGit in an untrusted checkout = %v, want ErrUntrusted", err)
	}
	if n := totalGitRuns(); n != 0 {
		t.Errorf("git started %d times in an untrusted checkout, want none", n)
	}
}

// TestUntrustedCheckoutRunsNothing walks every path that starts git, inspection,
// the worktree listing and the background fetch, against a hostile checkout,
// then trusts it to prove the planted programs are live and that the trust
// list is the only thing that kept them from running.
func TestUntrustedCheckoutRunsNothing(t *testing.T) {
	root := t.TempDir()
	dir, marker := hostileRepo(t, root)
	resetGitRuns()

	w := testWatcher(root)
	paths := Discover(t.Context(), w.config())
	if !slices.Contains(paths, dir) {
		t.Fatalf("discovery found %v, want %s listed even untrusted", paths, dir)
	}
	w.inspectAll(t.Context(), paths)
	w.SetFetch(true, minFetchEvery)
	w.fetchAll(t.Context())

	if n := totalGitRuns(); n != 0 {
		t.Errorf("git started %d times for an untrusted checkout, want none", n)
	}
	if ran(marker) {
		t.Fatal("the checkout's own program ran before the checkout was trusted")
	}
	snap := w.Snapshot()
	if len(snap.Repos) != 1 {
		t.Fatalf("snapshot = %+v, want the one checkout", snap.Repos)
	}
	got := snap.Repos[0]
	if got.Trusted || got.Path != dir || got.Name != "copied" || got.Group == "" {
		t.Errorf("untrusted entry = %+v, want path, name and group, trusted false", got)
	}
	if got.Branch != "" || got.Remotes != nil || got.Last.SHA != "" {
		t.Errorf("untrusted entry carries git data: %+v", got)
	}
	if UntrustedCount(snap.Repos) != 1 {
		t.Errorf("UntrustedCount = %d, want 1", UntrustedCount(snap.Repos))
	}

	// Trusted, the same checkout is inspected and fetched, and its fetch runs
	// the planted ssh command. That is what the list was holding back.
	trustForTest(t, dir)
	w.inspectAll(t.Context(), paths)
	if gitRunCount("status") == 0 {
		t.Error("git status never ran once the checkout was trusted")
	}
	w.fetchAll(t.Context())
	if gitRunCount("fetch") == 0 {
		t.Error("git fetch never ran once the checkout was trusted")
	}
	if !ran(marker) {
		t.Error("the planted program never ran even when trusted, so this test proves nothing")
	}
	if got := w.Snapshot().Repos[0]; !got.Trusted || got.Branch != "main" {
		t.Errorf("trusted entry = %+v, want trusted on main", got)
	}
}

// TestUntrustingStopsTheFetch covers a checkout that was trusted, inspected
// and so carries remotes, and is then taken off the list: the next fetch must
// skip it without waiting for a sweep to clear its remotes.
func TestUntrustingStopsTheFetch(t *testing.T) {
	keepTrust(t)
	root := t.TempDir()
	dir, marker := hostileRepo(t, root)
	list := filepath.Join(t.TempDir(), trust.FileName)
	saveList(t, list, dir)

	w := testWatcher(root)
	w.SetTrustFile(list)
	paths := Discover(t.Context(), w.config())
	w.inspectAll(t.Context(), paths)
	if !w.Snapshot().Repos[0].Trusted {
		t.Fatal("the checkout on the list was not inspected as trusted")
	}
	_ = os.Remove(marker)

	saveList(t, list)
	resetGitRuns()
	w.SetFetch(true, minFetchEvery)
	w.fetchAll(t.Context())
	if n := gitRunCount("fetch"); n != 0 {
		t.Errorf("git fetch ran %d times after the checkout was untrusted, want none", n)
	}
	if ran(marker) {
		t.Error("the checkout's own program ran after it was untrusted")
	}
}

// TestTrustChangesApplyWhileRunning is the daemon's path: the helper writes
// the list, the watcher sees the write and re-inspects, with no restart and
// no call into the daemon.
func TestTrustChangesApplyWhileRunning(t *testing.T) {
	keepTrust(t)
	root := t.TempDir()
	dir := plainRepo(t, root, "repo")
	list := filepath.Join(t.TempDir(), trust.FileName)

	w := testWatcher(root)
	w.SetTrustFile(list)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = w.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	waitFor(t, "the checkout listed untrusted", func() bool {
		r, ok := repoAt(w, dir)
		return ok && !r.Trusted && r.Branch == ""
	})

	saveList(t, list, dir)
	waitFor(t, "the checkout inspected once trusted", func() bool {
		r, ok := repoAt(w, dir)
		return ok && r.Trusted && r.Branch == "main"
	})

	saveList(t, list)
	waitFor(t, "the checkout back to untrusted, its git data gone", func() bool {
		r, ok := repoAt(w, dir)
		return ok && !r.Trusted && r.Branch == ""
	})
}

// TestUnreadableListTrustsNothing: a list that is a link, or readable by
// others, is refused, nothing is trusted, and the reason is published.
func TestUnreadableListTrustsNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		make func(t *testing.T, list, dir string)
	}{
		{"readable by others", func(t *testing.T, list, dir string) {
			saveList(t, list, dir)
			if err := os.Chmod(list, 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"a link", func(t *testing.T, list, dir string) {
			real := filepath.Join(t.TempDir(), "elsewhere.json")
			saveList(t, real, dir)
			if err := os.Symlink(real, list); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keepTrust(t)
			root := t.TempDir()
			dir := plainRepo(t, root, "repo")
			list := filepath.Join(t.TempDir(), trust.FileName)
			tc.make(t, list, dir)

			w := testWatcher(root)
			w.SetTrustFile(list)
			resetGitRuns()
			w.inspectAll(t.Context(), Discover(t.Context(), w.config()))

			if Trusted(dir) {
				t.Error("a refused list still trusted the checkout")
			}
			if n := totalGitRuns(); n != 0 {
				t.Errorf("git started %d times under a refused list, want none", n)
			}
			if w.Snapshot().TrustError == "" {
				t.Error("the snapshot does not say why nothing is trusted")
			}
		})
	}
}

func saveList(t *testing.T, path string, repos ...string) {
	t.Helper()
	l := &trust.List{}
	if _, err := l.Add(repos...); err != nil {
		t.Fatal(err)
	}
	if err := l.Save(path); err != nil {
		t.Fatal(err)
	}
}

func repoAt(w *Watcher, path string) (Repo, bool) {
	for _, r := range w.Snapshot().Repos {
		if r.Path == path {
			return r, true
		}
	}
	return Repo{}, false
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
