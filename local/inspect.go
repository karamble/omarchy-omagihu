package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// gitTimeout bounds any single git invocation. A repository on a stalled network
// mount must not hold the watcher.
const gitTimeout = 10 * time.Second

// Inspect gathers the full state of one checkout. It never returns an error:
// a repository that cannot be read reports the problem in Repo.Error so one bad
// checkout cannot blank the whole view. A checkout that is not trusted is
// reported without starting git at all.
func Inspect(ctx context.Context, path string) Repo {
	if !Trusted(path) {
		return untrustedRepo(path)
	}
	repo := Repo{
		Path:       path,
		Name:       filepath.Base(path),
		Trusted:    true,
		ObservedAt: time.Now(),
	}

	repo.Group, repo.Main = commonDir(path)

	statusOut, err := runGit(ctx, path, "status", "--porcelain=v2", "-z", "--branch")
	if err != nil {
		repo.Error = err.Error()
		return repo
	}
	parseStatus(statusOut, &repo)

	repo.Remotes = parseRemotes(mustRun(ctx, path, "remote", "-v"))
	repo.Operation = detectOperation(path)
	repo.Stashes = countLines(mustRun(ctx, path, "stash", "list"))
	repo.Last = parseLastCommit(mustRun(ctx, path,
		"log", "-1", "--format=%H%x00%s%x00%an%x00%aI"))

	// How far this checkout trails the branch work opened from it would merge
	// into: the project a fork came from, and the repository it was cloned
	// from. Both read only refs already on disk, so Inspect stays free of
	// network calls; the background fetch is what keeps them honest.
	if _, forked := repo.Remotes["upstream"]; forked {
		repo.UpstreamBase, repo.UpstreamBehind = defaultBranchDistance(ctx, path, "upstream")
	}
	if _, cloned := repo.Remotes["origin"]; cloned {
		repo.BaseBranch, repo.BaseBehind = defaultBranchDistance(ctx, path, "origin")
	}

	// Unpushed is defined as commits reachable from HEAD but from no remote
	// tracking ref: work that exists only on this machine. With no remotes at
	// all there is nowhere to push, so the count would flag every scratch repo.
	if len(repo.Remotes) > 0 {
		if n, err := strconv.Atoi(strings.TrimSpace(
			mustRun(ctx, path, "rev-list", "--count", "HEAD", "--not", "--remotes"))); err == nil {
			repo.Unpushed = n
		}
		// The same question asked honestly for a detached HEAD: branches count
		// too, so a HEAD parked on the tip of an unpushed branch is not
		// stranded, because that branch still names the commit. Worth a second
		// rev-list only while HEAD is actually detached.
		if repo.Detached {
			if n, err := strconv.Atoi(strings.TrimSpace(
				mustRun(ctx, path, "rev-list", "--count", "HEAD", "--not", "--branches", "--remotes"))); err == nil {
				repo.Stranded = n
			}
		}
	}
	return repo
}

// RefreshStatus is the sweep's cheap visit: one git status instead of the
// seven or more git runs Inspect makes. Status reports the branch, its
// upstream, ahead and behind, and the working tree, which is the part fsnotify
// cannot see, since an editor save never touches .git. Everything else comes
// from .git, where fsnotify does see changes, so it is carried over from prev.
// The operation in progress is read again too: it costs a few stats and no git.
//
// needFull reports that carrying over is not safe, and the caller should run
// Inspect instead: prev was never a full inspection of this trusted checkout,
// or status shows HEAD, the branch, its upstream or the distance to it moved,
// which is when the unpushed and base counts can have changed with them. A
// status that fails is left to Inspect as well, so the error is recorded the
// way it always is.
func RefreshStatus(ctx context.Context, path string, prev Repo) (Repo, bool) {
	if !Trusted(path) {
		return untrustedRepo(path), false
	}
	if prev.Path != path || !prev.Trusted || prev.Error != "" || prev.Prunable != "" {
		return Repo{}, true
	}
	out, err := runGit(ctx, path, "status", "--porcelain=v2", "-z", "--branch")
	if err != nil {
		return Repo{}, true
	}
	var st Repo
	parseStatus(out, &st)
	if st.Branch != prev.Branch || st.Upstream != prev.Upstream || st.Detached != prev.Detached ||
		st.Ahead != prev.Ahead || st.Behind != prev.Behind || statusHead(out) != prev.Last.SHA {
		return Repo{}, true
	}

	next := prev
	next.Staged, next.Modified, next.Deleted = st.Staged, st.Modified, st.Deleted
	next.Untracked, next.Conflicted = st.Untracked, st.Conflicted
	next.Operation = detectOperation(path)
	next.ObservedAt = time.Now()
	return next, false
}

// statusHead is the commit HEAD names, from the "# branch.oid" header of
// git status --porcelain=v2 --branch. A branch with no commit yet says
// "(initial)", which is reported as no commit, the way Inspect's empty
// last-commit read reports it.
func statusHead(out string) string {
	for f := range strings.SplitSeq(out, "\x00") {
		if oid, ok := strings.CutPrefix(f, "# branch.oid "); ok {
			if oid == "(initial)" {
				return ""
			}
			return oid
		}
		if !strings.HasPrefix(f, "# ") {
			break
		}
	}
	return ""
}

// parseStatus reads git status --porcelain=v2 -z --branch.
//
// Header lines carry the branch, its upstream and the ahead/behind pair. Entry
// lines are one per path: "1" changed, "2" renamed or copied, "u" unmerged,
// "?" untracked. The two status characters are staged and worktree state, with
// "." meaning unmodified.
func parseStatus(out string, repo *Repo) {
	fields := strings.Split(out, "\x00")
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if f == "" {
			continue
		}
		switch {
		case strings.HasPrefix(f, "# branch.head "):
			head := strings.TrimPrefix(f, "# branch.head ")
			if head == "(detached)" {
				repo.Detached = true
			}
			repo.Branch = head
		case strings.HasPrefix(f, "# branch.upstream "):
			repo.Upstream = strings.TrimPrefix(f, "# branch.upstream ")
		case strings.HasPrefix(f, "# branch.ab "):
			repo.Ahead, repo.Behind = parseAheadBehind(strings.TrimPrefix(f, "# branch.ab "))
		case strings.HasPrefix(f, "# "):
			// other headers (oid, stash) are not needed
		case strings.HasPrefix(f, "? "):
			repo.Untracked++
		case strings.HasPrefix(f, "! "):
			// ignored, never counted
		case strings.HasPrefix(f, "u "):
			repo.Conflicted++
		case strings.HasPrefix(f, "1 "), strings.HasPrefix(f, "2 "):
			countEntry(f, repo)
			// A rename entry is followed by its original path as a separate
			// NUL-terminated field; skip it so it is not read as an entry.
			if strings.HasPrefix(f, "2 ") {
				i++
			}
		}
	}
	// A branch with no upstream cannot be ahead or behind anything.
	repo.NoUpstream = repo.Upstream == "" && !repo.Detached
}

// countEntry classifies one changed entry by its XY status characters.
func countEntry(entry string, repo *Repo) {
	parts := strings.SplitN(entry, " ", 3)
	if len(parts) < 2 || len(parts[1]) < 2 {
		return
	}
	staged, worktree := parts[1][0], parts[1][1]

	if staged != '.' {
		repo.Staged++
	}
	switch worktree {
	case 'M':
		repo.Modified++
	case 'D':
		repo.Deleted++
	}
	// A staged deletion with a clean worktree still removes a file.
	if staged == 'D' && worktree == '.' {
		repo.Deleted++
	}
}

func parseAheadBehind(ab string) (ahead, behind int) {
	for _, part := range strings.Fields(ab) {
		if len(part) < 2 {
			continue
		}
		n, err := strconv.Atoi(part[1:])
		if err != nil {
			continue
		}
		switch part[0] {
		case '+':
			ahead = n
		case '-':
			behind = n
		}
	}
	return ahead, behind
}

func parseRemotes(out string) map[string]string {
	remotes := make(map[string]string)
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		// "origin  git@github.com:o/r.git (fetch)", keeping the fetch url.
		if len(fields) >= 3 && fields[2] != "(fetch)" {
			continue
		}
		remotes[fields[0]] = fields[1]
	}
	if len(remotes) == 0 {
		return nil
	}
	return remotes
}

func parseLastCommit(out string) Commit {
	parts := strings.Split(strings.TrimSpace(out), "\x00")
	if len(parts) < 4 {
		return Commit{}
	}
	c := Commit{SHA: parts[0], Subject: parts[1], Author: parts[2]}
	if at, err := time.Parse(time.RFC3339, parts[3]); err == nil {
		c.At = at
	}
	return c
}

// detectOperation looks for the marker files git leaves behind when an
// operation is interrupted. These are the states people forget about.
func detectOperation(repoPath string) Operation {
	dir, err := resolveGitDir(repoPath)
	if err != nil {
		return OpNone
	}
	markers := []struct {
		path string
		op   Operation
	}{
		{"rebase-merge", OpRebase},
		{"rebase-apply", OpRebase},
		{"MERGE_HEAD", OpMerge},
		{"CHERRY_PICK_HEAD", OpCherryPick},
		{"REVERT_HEAD", OpRevert},
		{"BISECT_LOG", OpBisect},
	}
	for _, m := range markers {
		if _, err := os.Stat(filepath.Join(dir, m.path)); err == nil {
			// rebase-apply is shared by rebase and am; applying-mailbox has its
			// own marker inside.
			if m.op == OpRebase && m.path == "rebase-apply" {
				if _, err := os.Stat(filepath.Join(dir, "rebase-apply", "applying")); err == nil {
					return OpApplyMailbox
				}
			}
			return m.op
		}
	}
	return OpNone
}

// commonDir returns the git directory every worktree of a repository shares,
// which is what git rev-parse --git-common-dir answers, and whether this
// checkout owns it. A linked worktree's own git directory carries a commondir
// file pointing back at the owner's; anything else is its own common dir.
// Read from disk rather than asked, so grouping costs no process.
func commonDir(repoPath string) (common string, main bool) {
	dir, err := resolveGitDir(repoPath)
	if err != nil {
		return "", false
	}
	raw, err := readMetadata(filepath.Join(dir, "commondir"))
	if errors.Is(err, fs.ErrNotExist) {
		return realPath(dir), true
	}
	if err != nil {
		// Present but not a small regular file: the checkout is listed on its
		// own rather than grouped on something that could not be read safely.
		return "", false
	}
	target := strings.TrimSpace(string(raw))
	if !filepath.IsAbs(target) {
		target = filepath.Join(dir, target)
	}
	return realPath(target), false
}

// realPath resolves symlinks so the same directory reached two ways is one
// key, and one path compares equal to what git prints for it.
func realPath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return filepath.Clean(p)
}

// hasLinkedWorktrees reports whether a repository has ever registered a
// worktree, which is where git keeps them. A registration can outlive its
// directory, so this is checked on disk rather than inferred from discovery.
func hasLinkedWorktrees(common string) bool {
	entries, err := os.ReadDir(filepath.Join(common, "worktrees"))
	return err == nil && len(entries) > 0
}

// worktree is one entry of git worktree list --porcelain.
type worktree struct {
	Path     string
	Branch   string
	Main     bool
	Prunable string
}

// listWorktrees asks git which checkouts share a repository, from any one of
// them. The first entry is always the main worktree.
func listWorktrees(ctx context.Context, path string) ([]worktree, error) {
	out, err := runGit(ctx, path, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	return parseWorktrees(out), nil
}

// parseWorktrees reads the porcelain format: one attribute per line, a blank
// line between entries.
func parseWorktrees(out string) []worktree {
	var list []worktree
	var cur *worktree
	for line := range strings.SplitSeq(out, "\n") {
		key, value, _ := strings.Cut(line, " ")
		switch key {
		case "worktree":
			list = append(list, worktree{Path: realPath(value), Main: len(list) == 0})
			cur = &list[len(list)-1]
		case "branch":
			if cur != nil {
				cur.Branch = strings.TrimPrefix(value, "refs/heads/")
			}
		case "prunable":
			if cur != nil {
				cur.Prunable = value
			}
		}
	}
	return list
}

// maxMetadata is the most read from a git pointer or commondir file. Both
// hold one path; anything longer is not one.
const maxMetadata = 4096

var (
	errNotRegular = errors.New("not a regular file")
	errTooLarge   = errors.New("larger than a git pointer file")
)

// readMetadata reads one small git metadata file from a checkout nobody may
// have vouched for. Discovery reads these before the user has trusted the
// checkout, so the file is treated as hostile: a link is not followed, a pipe
// or device does not block the open, only a regular file is read, and never
// more than maxMetadata bytes, so a planted FIFO or a link to /dev/zero
// cannot hang the daemon or fill its memory.
func readMetadata(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", path, errNotRegular)
	}
	if info.Size() > maxMetadata {
		return nil, fmt.Errorf("%s: %w", path, errTooLarge)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxMetadata+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxMetadata {
		return nil, fmt.Errorf("%s: %w", path, errTooLarge)
	}
	return raw, nil
}

// resolveGitDir returns the real .git directory, following the "gitdir:"
// pointer file used by worktrees and submodules.
func resolveGitDir(repoPath string) (string, error) {
	p := filepath.Join(repoPath, ".git")
	info, err := os.Stat(p)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return p, nil
	}
	raw, err := readMetadata(p)
	if err != nil {
		return "", err
	}
	target, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir: ")
	if !ok {
		return "", errors.New("unrecognised .git file")
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(repoPath, target)
	}
	return target, nil
}

// gitRuns counts git invocations by subcommand, so a test can measure what a
// scan costs rather than assume it. inFlight and peak say how many ran at
// once, which is what a game in the foreground actually feels.
var gitRuns struct {
	sync.Mutex
	n        map[string]int
	inFlight int
	peak     int
}

// gitPath is git itself, named absolutely so a directory early on PATH cannot
// stand in for it.
const gitPath = "/usr/bin/git"

// gitNice is how far below normal priority git runs. Everything the watcher
// asks git can wait a moment; a game or a build in the foreground cannot.
const gitNice = 10

// runGit executes git in dir with its own deadline. Every git process this
// package starts goes through here, and here a checkout that is not on the
// trust list is refused before anything is started.
func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	if !Trusted(dir) {
		return "", ErrUntrusted
	}
	gitRuns.Lock()
	if gitRuns.n == nil {
		gitRuns.n = make(map[string]int)
	}
	gitRuns.n[args[0]]++
	gitRuns.inFlight++
	gitRuns.peak = max(gitRuns.peak, gitRuns.inFlight)
	gitRuns.Unlock()
	defer func() {
		gitRuns.Lock()
		gitRuns.inFlight--
		gitRuns.Unlock()
	}()

	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, gitPath, args...)
	cmd.Dir = dir
	// Keep git from prompting for credentials or reading the user's pager.
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_PAGER=cat",
	)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := startBackground(cmd); err != nil {
		return "", fmt.Errorf("git %s in %s: %w", args[0], dir, err)
	}
	if err := cmd.Wait(); err != nil {
		var exit *exec.ExitError
		if msg := strings.TrimSpace(stderr.String()); errors.As(err, &exit) && msg != "" {
			return "", fmt.Errorf("git %s: %s", args[0], msg)
		}
		return "", fmt.Errorf("git %s in %s: %w", args[0], dir, err)
	}
	return stdout.String(), nil
}

// startBackground starts cmd and lowers its priority to gitNice, so its CPU
// goes to whatever else wants it first. Go cannot set a child's nice value
// before exec, so it is set just after: git has barely begun by then, and
// threads it starts later inherit it. The error is ignored on purpose. The
// usual one is ESRCH, a git that already finished, and no failure here
// changes what git answers.
func startBackground(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = syscall.Setpriority(syscall.PRIO_PROCESS, cmd.Process.Pid, gitNice)
	return nil
}

// mustRun is runGit for facts that are nice to have: a failure yields an empty
// string rather than sinking the whole inspection.
// defaultBranchDistance reports a remote's default branch and how far HEAD
// trails it. A repository that was never cloned has no <remote>/HEAD, and git
// says so rather than guessing; so does this, returning no branch and no
// distance rather than measuring against something the work is not merging
// into. `git remote set-head <remote> -a` is what fills it in.
func defaultBranchDistance(ctx context.Context, dir, remote string) (string, int) {
	ref := "refs/remotes/" + remote + "/HEAD"
	head := strings.TrimSpace(mustRun(ctx, dir, "symbolic-ref", "--short", ref))
	branch := strings.TrimPrefix(head, remote+"/")
	if branch == "" || branch == head {
		return "", 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(
		mustRun(ctx, dir, "rev-list", "--count", "HEAD.."+ref)))
	if err != nil {
		return branch, 0
	}
	return branch, n
}

func mustRun(ctx context.Context, dir string, args ...string) string {
	out, err := runGit(ctx, dir, args...)
	if err != nil {
		return ""
	}
	return out
}

func countLines(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}
