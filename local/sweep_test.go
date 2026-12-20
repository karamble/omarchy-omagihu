package local

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

// resetGitPeak starts a fresh high-water mark of git processes running at once.
func resetGitPeak() {
	gitRuns.Lock()
	defer gitRuns.Unlock()
	gitRuns.peak = gitRuns.inFlight
}

func gitPeak() int {
	gitRuns.Lock()
	defer gitRuns.Unlock()
	return gitRuns.peak
}

// rhythmNudged reports whether a new pass length is waiting for the run loop,
// consuming it.
func rhythmNudged(w *Watcher) bool {
	select {
	case <-w.rhythm:
		return true
	default:
		return false
	}
}

func followingWatcher(roots ...string) *Watcher {
	return NewWatcher(Config{Roots: roots, MaxDepth: 2}, slog.New(slog.DiscardHandler), 0, time.Hour)
}

// TestSweepStepSharesThePassOverTrustedCheckouts pins the pacing: one pass
// takes the rhythm, shared out over the checkouts git actually runs in, never
// closer than the floor, and a rhythm change reaches a running loop.
func TestSweepStepSharesThePassOverTrustedCheckouts(t *testing.T) {
	keepTrust(t)
	SetTrusted([]string{"/t/a", "/t/b"})
	w := followingWatcher()

	paths := []string{"/t/a", "/t/untrusted", "/t/b"}
	if got := w.sweepStep(paths); got != DefaultRefresh/2 {
		t.Errorf("step over two trusted of three = %v, want %v", got, DefaultRefresh/2)
	}

	w.SetIntervalMinutes(5)
	if !rhythmNudged(w) {
		t.Error("a new rhythm did not nudge the run loop")
	}
	if got := w.sweepStep(paths); got != 5*time.Minute/2 {
		t.Errorf("step at 5m = %v, want %v", got, 5*time.Minute/2)
	}
	w.SetIntervalMinutes(5)
	if rhythmNudged(w) {
		t.Error("the same rhythm again nudged the run loop for nothing")
	}
	w.SetIntervalMinutes(0)
	if got := w.sweepStep(paths); got != 5*time.Minute/2 {
		t.Errorf("a rhythm of zero moved the step to %v; Off pauses, it does not pace", got)
	}

	if got := w.sweepStep([]string{"/t/untrusted"}); got != 5*time.Minute {
		t.Errorf("with nothing trusted the step = %v, want the whole pass", got)
	}

	many := make([]string, 1000)
	for i := range many {
		many[i] = "/t/many/" + strconv.Itoa(i)
	}
	SetTrusted(many)
	w.SetIntervalMinutes(1)
	if got := w.sweepStep(many); got != minSweepStep {
		t.Errorf("step over a thousand checkouts = %v, want the %v floor", got, minSweepStep)
	}

	pinned := NewWatcher(Config{}, slog.New(slog.DiscardHandler), time.Minute, time.Hour)
	pinned.SetIntervalMinutes(60)
	if rhythmNudged(pinned) || time.Duration(pinned.pass.Load()) != time.Minute {
		t.Errorf("a pinned pass moved to %v", time.Duration(pinned.pass.Load()))
	}
}

// TestSweepVisitIsOneStatusAtATime is the field report in a test: a sweep
// stop runs git status and nothing else, passes over an untrusted checkout
// without spending a step on it, never has two git processes running, and
// still sees a working tree edit, which is what the sweep is for.
func TestSweepVisitIsOneStatusAtATime(t *testing.T) {
	a, b := newClone(t), newClone(t)
	untrusted := plainRepo(t, t.TempDir(), "nobody-trusted-this")
	paths := []string{a, untrusted, b}

	w := testWatcher(t.TempDir())
	w.inspectAll(t.Context(), paths)
	write(t, filepath.Join(b, "notes.txt"), "an editor save\n")

	resetGitRuns()
	resetGitPeak()
	cursor := w.sweepVisit(t.Context(), paths, 0, true)
	cursor = w.sweepVisit(t.Context(), paths, cursor, true)

	if n := gitRunCount("status"); n != 2 {
		t.Errorf("two stops ran git status %d times, want 2", n)
	}
	if n := totalGitRuns(); n != 2 {
		t.Errorf("two stops ran %d git processes, want only the 2 status reads", n)
	}
	if p := gitPeak(); p != 1 {
		t.Errorf("%d git processes ran at once, want 1", p)
	}
	if r, _ := repoAt(w, b); r.Untracked != 1 {
		t.Errorf("Untracked = %d after the sweep reached %s, want the edit seen", r.Untracked, b)
	}
	if cursor != len(paths) {
		t.Errorf("cursor = %d, want %d: the untrusted checkout is passed over, not visited", cursor, len(paths))
	}

	// The next stop wraps round to the first checkout.
	resetGitRuns()
	w.sweepVisit(t.Context(), paths, cursor, true)
	if r, _ := repoAt(w, a); gitRunCount("status") != 1 || r.Error != "" {
		t.Errorf("wrapping round ran status %d times on %+v", gitRunCount("status"), r)
	}
}

// TestSweepReadsInFullWhenStatusShowsAMove pins when carrying .git facts over
// stops being safe: a commit, a branch switch and a fetch that moves the
// upstream each make the next stop a full inspection, and the counts that
// depend on them come out right.
func TestSweepReadsInFullWhenStatusShowsAMove(t *testing.T) {
	dir := newClone(t)
	origin := strings.TrimSpace(git(t, dir, "remote", "get-url", "origin"))
	paths := []string{dir}
	w := testWatcher(t.TempDir())
	w.inspectAll(t.Context(), paths)

	stop := func(what string) Repo {
		t.Helper()
		resetGitRuns()
		w.sweepVisit(t.Context(), paths, 0, true)
		if gitRunCount("log") != 1 {
			t.Errorf("after %s the stop ran log %d times, want a full inspection", what, gitRunCount("log"))
		}
		r, _ := repoAt(w, dir)
		return r
	}

	resetGitRuns()
	w.sweepVisit(t.Context(), paths, 0, true)
	if gitRunCount("log") != 0 {
		t.Fatal("a stop with nothing moved ran a full inspection")
	}

	write(t, filepath.Join(dir, "mine.txt"), "mine\n")
	git(t, dir, "add", "mine.txt")
	git(t, dir, "commit", "--quiet", "-m", "local work")
	if r := stop("a commit"); r.Unpushed != 1 {
		t.Errorf("Unpushed = %d after a commit, want 1", r.Unpushed)
	}

	git(t, dir, "checkout", "--quiet", "-b", "topic")
	if r := stop("a branch switch"); r.Branch != "topic" {
		t.Errorf("Branch = %q after switching, want topic", r.Branch)
	}

	// topic has no upstream, so status has no ahead count that could change:
	// only HEAD moving says the unpushed count did.
	write(t, filepath.Join(dir, "more.txt"), "more\n")
	git(t, dir, "add", "more.txt")
	git(t, dir, "commit", "--quiet", "-m", "more local work")
	if r := stop("a commit on a branch with no upstream"); r.Unpushed != 2 {
		t.Errorf("Unpushed = %d after a second commit, want 2", r.Unpushed)
	}

	git(t, dir, "checkout", "--quiet", "main")
	stop("switching back")
	write(t, filepath.Join(origin, "theirs.txt"), "theirs\n")
	git(t, origin, "add", "theirs.txt")
	git(t, origin, "commit", "--quiet", "-m", "upstream work")
	git(t, dir, "fetch", "--quiet")
	if r := stop("a fetch that moved the upstream"); r.Behind != 1 || r.BaseBehind != 1 {
		t.Errorf("Behind = %d, BaseBehind = %d after the fetch, want 1 and 1", r.Behind, r.BaseBehind)
	}
}

// TestSweepBackstopReadsInFull pins the bound on carrying over: once the last
// full inspection is fullEvery old, the next stop reads everything again, in
// case fsnotify dropped an event. The clock is moved, not waited on.
func TestSweepBackstopReadsInFull(t *testing.T) {
	dir := newClone(t)
	paths := []string{dir}
	w := testWatcher(t.TempDir())
	w.inspectAll(t.Context(), paths)

	resetGitRuns()
	w.sweepVisit(t.Context(), paths, 0, true)
	if gitRunCount("log") != 0 {
		t.Fatal("a fresh checkout was read in full on the very next stop")
	}

	later := time.Now().Add(fullEvery + time.Minute)
	w.now = func() time.Time { return later }
	resetGitRuns()
	w.sweepVisit(t.Context(), paths, 0, true)
	if gitRunCount("log") != 1 {
		t.Errorf("a stop %v after the last full read ran log %d times, want a full inspection",
			fullEvery+time.Minute, gitRunCount("log"))
	}
	resetGitRuns()
	w.sweepVisit(t.Context(), paths, 0, true)
	if gitRunCount("log") != 0 {
		t.Error("the backstop did not restart its clock after reading in full")
	}
}

// TestRediscoveryInspectsOnlyNewCheckouts pins the second burst the report
// would have hit: the ten-minute rediscovery reads the checkouts it newly
// found and leaves the rest to the sweep, while waking still reads them all.
func TestRediscoveryInspectsOnlyNewCheckouts(t *testing.T) {
	root := t.TempDir()
	first := plainRepo(t, root, "first")
	second := plainRepo(t, root, "second")
	trustForTest(t, first, second)

	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fsw.Close() })
	w := testWatcher(root)
	paths := w.rescan(t.Context(), fsw, nil, true)

	third := plainRepo(t, root, "third")
	trustForTest(t, third)
	resetGitRuns()
	paths = w.rescan(t.Context(), fsw, paths, false)
	if n := gitRunCount("status"); n != 1 {
		t.Errorf("rediscovery ran git status %d times, want 1 for the one new checkout", n)
	}
	if _, ok := repoAt(w, third); !ok || len(paths) != 3 {
		t.Errorf("rediscovery found %v, want the new checkout listed", paths)
	}

	resetGitRuns()
	w.rescan(t.Context(), fsw, paths, true)
	if n := gitRunCount("status"); n != 3 {
		t.Errorf("waking ran git status %d times, want every checkout read", n)
	}
}

// TestUntrustedWorktreeAloneKeepsItsRepositorysRegistrations pins the trust
// decision the sweep depends on. Visiting one untrusted worktree on its own
// says nothing about its repository while the main checkout is trusted, so
// the registrations git reported through that checkout stay. Once no
// checkout of the repository is trusted, they go.
func TestUntrustedWorktreeAloneKeepsItsRepositorysRegistrations(t *testing.T) {
	f := newWorktreeFixture(t)
	if err := os.RemoveAll(f.wtB); err != nil {
		t.Fatal(err)
	}
	keepTrust(t)
	SetTrusted([]string{f.main})
	paths := Discover(t.Context(), Config{Roots: []string{f.root}, MaxDepth: 2})

	prunable := func(w *Watcher) int {
		n := 0
		for _, r := range w.Snapshot().Repos {
			if r.Prunable != "" {
				n++
			}
		}
		return n
	}

	w := testWatcher(f.root)
	w.inspectAll(t.Context(), paths)
	if prunable(w) != 1 {
		t.Fatalf("the trusted main checkout reported %d missing worktrees, want 1", prunable(w))
	}

	w.inspectAll(t.Context(), []string{f.wtA})
	if prunable(w) != 1 {
		t.Error("reading the untrusted worktree alone dropped its repository's registration")
	}

	SetTrusted(nil)
	w.inspectAll(t.Context(), paths)
	if prunable(w) != 0 {
		t.Error("with no checkout of the repository trusted, its registration was kept")
	}
}

// TestRunSweepCatchesAWorkingTreeEdit runs the loop itself: an edit that never
// touches .git is invisible to fsnotify, and the paced sweep is what finds
// it. The pass is pinned at its shortest, so the test waits seconds.
func TestRunSweepCatchesAWorkingTreeEdit(t *testing.T) {
	root := t.TempDir()
	dir := plainRepo(t, root, "edited")
	trustForTest(t, dir)
	w := NewWatcher(Config{Roots: []string{root}, MaxDepth: 2}, slog.New(slog.DiscardHandler), minRefresh, time.Hour)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _ = w.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	waitFor(t, "the first read", func() bool { _, ok := repoAt(w, dir); return ok })
	write(t, filepath.Join(dir, "draft.txt"), "unsaved thoughts\n")
	waitFor(t, "the sweep to see the edit", func() bool {
		r, _ := repoAt(w, dir)
		return r.Untracked == 1
	})
}
