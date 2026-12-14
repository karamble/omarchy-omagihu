package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/karamble/omarchy-omagihu/accounts"
	"github.com/karamble/omarchy-omagihu/trust"
)

// trustVerb runs trust, untrust, trusted and trust-all. These write the trust
// list directly, as the user running the helper, and never through the
// daemon: no HTTP route and no MCP tool can widen the list, so holding the
// bearer token does not let anything decide where git runs. The daemon notices
// the write and re-inspects within a moment.
func trustVerb(cmd, config, addr string, positional []string) error {
	path := trust.PathFor(accountsPath(config))
	list, err := trust.Load(path)
	if err != nil {
		return err
	}

	var (
		key     string
		changed []string
	)
	switch cmd {
	case "trusted":
		return emitTrust(map[string]any{"path": path, "count": len(list.Repos), "repos": list.Repos})
	case "trust":
		if len(positional) == 0 {
			return errors.New("trust needs one or more checkout paths, as omagihu lists them")
		}
		paths, err := checkoutPaths(positional, true)
		if err != nil {
			return err
		}
		key = "trusted"
		if changed, err = list.Add(paths...); err != nil {
			return err
		}
	case "trust-all":
		paths, err := listedUntrusted(config, addr)
		if err != nil {
			return err
		}
		key = "trusted"
		if changed, err = list.Add(paths...); err != nil {
			return err
		}
	case "untrust":
		if len(positional) == 0 {
			return errors.New("untrust needs one or more checkout paths")
		}
		// A checkout that has since been deleted can still be taken off the
		// list, so this one does not ask the disk.
		paths, err := checkoutPaths(positional, false)
		if err != nil {
			return err
		}
		key = "untrusted"
		changed = list.Remove(paths...)
	default:
		return fmt.Errorf("unknown trust command %q", cmd)
	}

	if len(changed) > 0 {
		if err := list.Save(path); err != nil {
			return err
		}
	}
	if changed == nil {
		changed = []string{}
	}
	return emitTrust(map[string]any{key: changed, "count": len(changed)})
}

// accountsPath is the account store the flags name, or the default one. The
// trust list sits beside it.
func accountsPath(config string) string {
	if config != "" {
		return config
	}
	return accounts.DefaultPath()
}

// checkoutPaths accepts absolute paths only, cleaned to the form discovery
// reports. With mustExist, each has to hold a .git entry: trusting a path that
// is not a checkout would quietly trust whatever is put there later.
func checkoutPaths(args []string, mustExist bool) ([]string, error) {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if !filepath.IsAbs(a) {
			return nil, fmt.Errorf("%q is not an absolute path", a)
		}
		p := filepath.Clean(a)
		if mustExist {
			if _, err := os.Lstat(filepath.Join(p, ".git")); err != nil {
				return nil, fmt.Errorf("%s is not a git checkout", p)
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// listedUntrusted asks the daemon which checkouts it lists without having
// inspected them. Only the listing is read from the daemon; the decision and
// the write stay here.
func listedUntrusted(config, addr string) ([]string, error) {
	body, err := fetch(config, addr, "/api/repos")
	if err != nil {
		return nil, err
	}
	var snap struct {
		Repos []struct {
			Path     string `json:"path"`
			Trusted  bool   `json:"trusted"`
			Prunable string `json:"prunable"`
		} `json:"repos"`
	}
	if err := json.Unmarshal(body, &snap); err != nil {
		return nil, fmt.Errorf("reading the daemon's repository list: %w", err)
	}
	var out []string
	for _, r := range snap.Repos {
		if !r.Trusted && r.Prunable == "" && r.Path != "" {
			out = append(out, r.Path)
		}
	}
	return checkoutPaths(out, true)
}

func emitTrust(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = fmt.Println(string(raw))
	return err
}
