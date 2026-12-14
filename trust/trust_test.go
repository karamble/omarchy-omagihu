package trust

import (
	"errors"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/karamble/omarchy-omagihu/store"
)

func TestMissingListTrustsNothing(t *testing.T) {
	l, err := Load(filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatalf("Load of a missing list = %v, want an empty list", err)
	}
	if len(l.Repos) != 0 || l.Has("/anything") {
		t.Errorf("missing list = %+v, want nothing trusted", l)
	}
}

// TestSaveIsPrivateAndAtomic: the list is 0600, replaced through a temporary
// file and a rename, and leaves nothing half written behind.
func TestSaveIsPrivateAndAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)

	l := &List{}
	if _, err := l.Add("/b/repo", "/a/repo", "/b/repo"); err != nil {
		t.Fatal(err)
	}
	if err := l.Save(path); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := before.Mode().Perm(); perm != 0o600 {
		t.Errorf("mode = %04o, want 0600", perm)
	}

	l.Remove("/a/repo")
	if err := l.Save(path); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Error("the list was rewritten in place, want a fresh file renamed over it")
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != FileName {
			t.Errorf("left behind %s", e.Name())
		}
	}

	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Repos, []string{"/b/repo"}) {
		t.Errorf("reloaded %v, want [/b/repo]", got.Repos)
	}
}

func TestLinkedListIsRefused(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(t.TempDir(), "elsewhere.json")
	l := &List{}
	if _, err := l.Add("/a/repo"); err != nil {
		t.Fatal(err)
	}
	if err := l.Save(real); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, FileName)
	if err := os.Symlink(real, path); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("Load followed a link, want it refused")
	}
}

func TestWideListIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(path, []byte(`{"version":1,"repos":["/a/repo"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); !errors.Is(err, store.ErrTooOpen) {
		t.Fatalf("Load of a 0644 list = %v, want ErrTooOpen", err)
	}
}

func TestAddAcceptsOnlyCleanAbsolutePaths(t *testing.T) {
	for _, bad := range []string{"relative/repo", "/a/../b", "/a/repo/", ""} {
		l := &List{}
		if _, err := l.Add(bad); err == nil {
			t.Errorf("Add(%q) accepted, want refused", bad)
		}
		if len(l.Repos) != 0 {
			t.Errorf("Add(%q) left %v behind", bad, l.Repos)
		}
	}
}

func TestLoadDropsEntriesThatCannotMatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	raw := `{"version":1,"repos":["/a/repo","relative","/b/../c","/a/repo"]}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(l.Repos, []string{"/a/repo"}) {
		t.Errorf("loaded %v, want [/a/repo]", l.Repos)
	}
}

// TestOnlyTheHelperWritesTheList holds the boundary the list depends on. The
// API and the MCP server are what a bearer token or an agent can reach, so they
// must not even import this package; anything else that does may read the list
// and find its path, nothing more. Writing stays with cmd/omagihu, which runs
// as the user on the user's say.
func TestOnlyTheHelperWritesTheList(t *testing.T) {
	const self = "github.com/karamble/omarchy-omagihu/trust"
	readOnly := map[string]bool{"Load": true, "PathFor": true, "FileName": true, "List": false}
	root := filepath.Join("..")

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == ".git" || name == "vendor" || name == "bin" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel := filepath.ToSlash(filepath.Clean(path))
		rel = strings.TrimPrefix(rel, "../")
		if strings.HasPrefix(rel, "trust/") || strings.HasPrefix(rel, "cmd/omagihu/") {
			return nil
		}

		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		name := ""
		for _, imp := range file.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if p != self {
				continue
			}
			name = "trust"
			if imp.Name != nil {
				name = imp.Name.Name
			}
		}
		if name == "" {
			return nil
		}
		if strings.HasPrefix(rel, "api/") || strings.HasPrefix(rel, "mcpserver/") {
			t.Errorf("%s imports the trust list: the API and MCP surfaces must not reach it", rel)
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, use := range strings.Split(string(src), name+".")[1:] {
			ident := use
			if i := strings.IndexFunc(use, func(r rune) bool {
				return !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
			}); i >= 0 {
				ident = use[:i]
			}
			if !readOnly[ident] {
				t.Errorf("%s uses trust.%s: outside the helper the list is only read", rel, ident)
			}
		}
		if strings.Contains(string(src), ".Save(") && strings.Contains(string(src), name+".Load(") {
			t.Errorf("%s loads the trust list and saves something: writing it is the helper's job", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
