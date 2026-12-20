package local

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestGitRunsBelowNormalPriority pins what lets a game keep its frames: every
// git the watcher starts is lowered to gitNice, through the one helper runGit
// starts it with. A sleep stands in for git, so there is time to look.
func TestGitRunsBelowNormalPriority(t *testing.T) {
	const sleep = "/usr/bin/sleep"
	if _, err := os.Stat(sleep); err != nil {
		t.Skip("no", sleep, "to stand in for git")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cmd := exec.CommandContext(ctx, sleep, "30")
	if err := startBackground(cmd); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()

	stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(cmd.Process.Pid), "stat"))
	if err != nil {
		t.Skip("no /proc to read the priority from:", err)
	}
	// Field 19 is nice; counting starts again after the command name, which
	// is in parentheses and may itself hold spaces.
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	nice, err := strconv.Atoi(fields[16])
	if err != nil {
		t.Fatalf("reading nice from %q: %v", stat, err)
	}
	// A test already running below gitNice keeps its own, lower priority:
	// raising it again is not allowed, and not wanted.
	if nice < gitNice {
		t.Errorf("git child runs at nice %d, want at least %d", nice, gitNice)
	}
}
