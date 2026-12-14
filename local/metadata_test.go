package local

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// within runs fn and fails the test if it has not returned in time: a read
// that blocks on a planted pipe would otherwise hang the whole suite.
func within(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { fn(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("%s blocked", what)
	}
}

// checkout makes a directory whose .git is whatever plant puts there.
func checkout(t *testing.T, plant func(gitPath string)) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	plant(filepath.Join(repo, ".git"))
	return repo
}

func TestHostileGitPointersFailClosedAtOnce(t *testing.T) {
	cases := map[string]func(t *testing.T, gitPath string){
		"a pipe": func(t *testing.T, p string) {
			if err := syscall.Mkfifo(p, 0o644); err != nil {
				t.Skipf("mkfifo: %v", err)
			}
		},
		"a link to /dev/zero": func(t *testing.T, p string) {
			if err := os.Symlink("/dev/zero", p); err != nil {
				t.Fatal(err)
			}
		},
		"an oversized file": func(t *testing.T, p string) {
			body := "gitdir: " + strings.Repeat("x", maxMetadata+10) + "\n"
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, plant := range cases {
		t.Run(name, func(t *testing.T) {
			repo := checkout(t, func(p string) { plant(t, p) })
			within(t, "resolveGitDir on "+name, func() {
				if dir, err := resolveGitDir(repo); err == nil {
					t.Errorf("resolved %q from %s", dir, name)
				}
			})
			within(t, "untrustedRepo on "+name, func() {
				r := untrustedRepo(repo)
				if r.Group != "" || r.Main {
					t.Errorf("grouped on %s: group %q main %v", name, r.Group, r.Main)
				}
			})
		})
	}
}

func TestAHostileCommondirFailsClosedAtOnce(t *testing.T) {
	repo := checkout(t, func(p string) {
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(filepath.Join(p, "commondir"), 0o644); err != nil {
			t.Skipf("mkfifo: %v", err)
		}
	})
	within(t, "commonDir on a pipe", func() {
		if common, main := commonDir(repo); common != "" || main {
			t.Errorf("grouped on a pipe: %q main %v", common, main)
		}
	})
}

// The hardening must not cost the real cases: a plain checkout is its own
// group, and a linked worktree's pointer and commondir still lead home.
func TestRealGitMetadataStillGroups(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "main")
	own := filepath.Join(main, ".git", "worktrees", "feature")
	if err := os.MkdirAll(own, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(own, "commondir"), []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(root, "feature")
	if err := os.Mkdir(linked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(linked, ".git"), []byte("gitdir: "+own+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	common, isMain := commonDir(main)
	if !isMain || common != realPath(filepath.Join(main, ".git")) {
		t.Fatalf("plain checkout: %q main %v", common, isMain)
	}
	common, isMain = commonDir(linked)
	if isMain || common != realPath(filepath.Join(main, ".git")) {
		t.Fatalf("linked worktree: %q main %v, want the main checkout's git dir", common, isMain)
	}
}

func TestReadMetadataRefusesWhatIsNotASmallRegularFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := readMetadata(dir); !errors.Is(err, errNotRegular) {
		t.Errorf("a directory: %v", err)
	}
	big := filepath.Join(dir, "big")
	if err := os.WriteFile(big, make([]byte, maxMetadata+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readMetadata(big); !errors.Is(err, errTooLarge) {
		t.Errorf("an oversized file: %v", err)
	}
	ok := filepath.Join(dir, "ok")
	if err := os.WriteFile(ok, []byte("gitdir: /somewhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if raw, err := readMetadata(ok); err != nil || string(raw) != "gitdir: /somewhere\n" {
		t.Errorf("a pointer file: %q %v", raw, err)
	}
}
