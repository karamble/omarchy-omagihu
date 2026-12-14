// Package accounts stores the GitHub identities omagihu watches and the bearer
// token that guards the daemon's own API. The file holds credentials, so it is
// written 0600 and refused if the mode is wider.
package accounts

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/karamble/omarchy-omagihu/store"
)

// ErrNotConfigured reports that no store exists yet. The daemon turns this into
// an instruction to run omagihu-setup rather than a stack trace.
var ErrNotConfigured = errors.New("no account store: run omagihu-setup")

// Account is one GitHub identity. Token is a personal access token or a token
// lifted from gh; it never appears in argv and is redacted from logs.
type Account struct {
	ID      string `json:"id"`
	Login   string `json:"login"`
	Host    string `json:"host"`
	Token   string `json:"token"`
	Enabled bool   `json:"enabled"`
}

// APIBase is the REST root for the account's host, covering GitHub Enterprise
// as well as github.com.
func (a Account) APIBase() string {
	if a.Host == "" || a.Host == "github.com" {
		return "https://api.github.com"
	}
	return "https://" + a.Host + "/api/v3"
}

// GraphQLURL is the GraphQL endpoint for the account's host.
func (a Account) GraphQLURL() string {
	if a.Host == "" || a.Host == "github.com" {
		return "https://api.github.com/graphql"
	}
	return "https://" + a.Host + "/api/graphql"
}

// Store is the on-disk configuration. The zero value is usable: Save writes it
// with a freshly generated APIToken if one is missing.
type Store struct {
	Version  int       `json:"version"`
	APIToken string    `json:"apiToken"`
	Accounts []Account `json:"accounts"`

	// Monitoring is the master switch. Nil means never set, which reads as on.
	// A pointer rather than a bool so an absent field cannot silently mean off.
	Monitoring *bool `json:"monitoring,omitempty"`

	// IntervalMin is the polling rhythm in minutes. Nil means the default.
	IntervalMin *int `json:"intervalMin,omitempty"`

	// Notify holds the per-domain desktop notification switches. Nil members
	// fall back to the package defaults, so a new domain added later starts at
	// its intended setting rather than silently off.
	Notify *NotifyPrefs `json:"notify,omitempty"`

	// FetchEnabled keeps remote-tracking refs current in the background. Nil
	// reads as on: without it "unpushed" and "behind" slowly drift into
	// fiction.
	FetchEnabled *bool `json:"fetchEnabled,omitempty"`

	// FetchMin is the background fetch cadence in minutes. Nil is the default.
	FetchMin *int `json:"fetchMin,omitempty"`

	// MCPEnabled exposes the Model Context Protocol endpoint. Nil reads as
	// off: an endpoint nobody asked for should not be answering, so it is
	// switched on from the panel's settings or with omagihu mcp on.
	MCPEnabled *bool `json:"mcpEnabled,omitempty"`

	// Roots are the directories searched for checkouts. A plain slice, because
	// empty says "never set" clearly enough here. They used to live in the
	// systemd unit's ExecStart line, which meant configuration was kept in a
	// command line and could only be read back by parsing a service file.
	Roots []string `json:"roots,omitempty"`

	// LocalOnly lists checkouts that are meant to have no remote, so the
	// missing remote is not reported for them. A plain slice like Roots:
	// absent and empty both mean nothing is marked, so there is no third
	// state for a pointer to carry.
	LocalOnly []string `json:"localOnly,omitempty"`

	// HiddenSections lists the dashboard sections the panel keeps folded
	// away. It stores what is hidden, never what is shown: an absent or
	// empty list means everything is visible, so a missing field, an old
	// file or a bad day can only ever show more, not hide work.
	HiddenSections []string `json:"hiddenSections,omitempty"`

	// mu guards every field of the store: the API mutates it from concurrent
	// HTTP handlers (monitoring, notify, roots, token) while the auth
	// middleware, health handler, alerts engine and notifier read it.
	//
	// A plain value, not a pointer created on first use. Lazy creation is
	// itself a race: two callers arriving together both see nil, both
	// allocate, and one write wins, so they guard different mutexes and the
	// lock does nothing. Load() assigns s.path directly and never takes the
	// lock, so the store the daemon builds reaches every goroutine cold and
	// hits exactly that. Never serialised.
	mu sync.RWMutex

	path string
}

func (s *Store) lock() *sync.RWMutex { return &s.mu }

// MonitoringEnabled reports whether the daemon may talk to anything at all.
// When it is false omagihu makes no outbound request of any kind.
func (s *Store) MonitoringEnabled() bool {
	s.lock().RLock()
	defer s.lock().RUnlock()
	return s.Monitoring == nil || *s.Monitoring
}

// SetMonitoring records the master switch.
func (s *Store) SetMonitoring(enabled bool) {
	s.lock().Lock()
	defer s.lock().Unlock()
	s.Monitoring = &enabled
}

// NotifyPrefs mirrors notify.Prefs on disk, with pointers so "never set" is
// distinguishable from "set to false".
type NotifyPrefs struct {
	Reviews   *bool `json:"reviews,omitempty"`
	Incoming  *bool `json:"incoming,omitempty"`
	Reported  *bool `json:"reported,omitempty"`
	Broken    *bool `json:"broken,omitempty"`
	Inbox     *bool `json:"inbox,omitempty"`
	Local     *bool `json:"local,omitempty"`
	Reconcile *bool `json:"reconcile,omitempty"`
}

// NotifyOrDefault resolves one domain against the supplied fallback.
func (s *Store) NotifyOrDefault(domain string, fallback bool) bool {
	s.lock().RLock()
	defer s.lock().RUnlock()
	if s.Notify == nil {
		return fallback
	}
	var v *bool
	switch domain {
	case "reviews":
		v = s.Notify.Reviews
	case "incoming":
		v = s.Notify.Incoming
	case "reported":
		v = s.Notify.Reported
	case "broken":
		v = s.Notify.Broken
	case "inbox":
		v = s.Notify.Inbox
	case "local":
		v = s.Notify.Local
	case "reconcile":
		v = s.Notify.Reconcile
	}
	if v == nil {
		return fallback
	}
	return *v
}

// SetNotify records one domain switch.
func (s *Store) SetNotify(domain string, enabled bool) {
	s.lock().Lock()
	defer s.lock().Unlock()
	if s.Notify == nil {
		s.Notify = &NotifyPrefs{}
	}
	switch domain {
	case "reviews":
		s.Notify.Reviews = &enabled
	case "incoming":
		s.Notify.Incoming = &enabled
	case "reported":
		s.Notify.Reported = &enabled
	case "broken":
		s.Notify.Broken = &enabled
	case "inbox":
		s.Notify.Inbox = &enabled
	case "local":
		s.Notify.Local = &enabled
	case "reconcile":
		s.Notify.Reconcile = &enabled
	}
}

// DefaultFetchMin is how often a fresh install refreshes remote refs.
const DefaultFetchMin = 30

// FetchActive reports whether background fetching is on.
func (s *Store) FetchActive() bool {
	s.lock().RLock()
	defer s.lock().RUnlock()
	return s.FetchEnabled == nil || *s.FetchEnabled
}

// FetchInterval reports the background fetch cadence in minutes.
func (s *Store) FetchInterval() int {
	s.lock().RLock()
	defer s.lock().RUnlock()
	if s.FetchMin == nil || *s.FetchMin <= 0 {
		return DefaultFetchMin
	}
	return *s.FetchMin
}

// SetFetch records the background fetch switch and cadence. A non-positive
// number of minutes leaves the cadence alone.
func (s *Store) SetFetch(enabled bool, minutes int) {
	s.lock().Lock()
	defer s.lock().Unlock()
	s.FetchEnabled = &enabled
	if minutes > 0 {
		s.FetchMin = &minutes
	}
}

// MCPActive reports whether the MCP endpoint should be served.
func (s *Store) MCPActive() bool {
	s.lock().RLock()
	defer s.lock().RUnlock()
	return s.MCPEnabled != nil && *s.MCPEnabled
}

// SetMCP records whether the MCP endpoint is served.
func (s *Store) SetMCP(enabled bool) {
	s.lock().Lock()
	defer s.lock().Unlock()
	s.MCPEnabled = &enabled
}

// RootsOrDefault is where to look for checkouts, falling back to the defaults
// when nothing has been chosen yet.
func (s *Store) RootsOrDefault(fallback []string) []string {
	s.lock().RLock()
	defer s.lock().RUnlock()
	if len(s.Roots) == 0 {
		return fallback
	}
	return slices.Clone(s.Roots)
}

// SetRoots records the directories to watch.
func (s *Store) SetRoots(roots []string) {
	s.lock().Lock()
	defer s.lock().Unlock()
	s.Roots = slices.Clone(roots)
}

// LocalOnlyPaths returns the checkouts marked as deliberately local.
func (s *Store) LocalOnlyPaths() []string {
	s.lock().RLock()
	defer s.lock().RUnlock()
	return slices.Clone(s.LocalOnly)
}

// IsLocalOnly reports whether a checkout is marked as deliberately local.
func (s *Store) IsLocalOnly(path string) bool {
	s.lock().RLock()
	defer s.lock().RUnlock()
	return slices.Contains(s.LocalOnly, path)
}

// SetLocalOnly marks or unmarks a checkout as deliberately local. Marking
// twice keeps one entry; the list stays sorted so the file is stable.
func (s *Store) SetLocalOnly(path string, on bool) {
	s.lock().Lock()
	defer s.lock().Unlock()
	s.LocalOnly = slices.DeleteFunc(s.LocalOnly, func(p string) bool { return p == path })
	if on {
		s.LocalOnly = append(s.LocalOnly, path)
		slices.Sort(s.LocalOnly)
	}
	if len(s.LocalOnly) == 0 {
		s.LocalOnly = nil
	}
}

// HiddenSectionKeys returns the dashboard sections kept hidden.
func (s *Store) HiddenSectionKeys() []string {
	s.lock().RLock()
	defer s.lock().RUnlock()
	return slices.Clone(s.HiddenSections)
}

// SetSectionHidden hides or shows one dashboard section. The list stays
// sorted and free of duplicates, and empties to nil so the key leaves the
// file.
func (s *Store) SetSectionHidden(key string, hidden bool) {
	s.lock().Lock()
	defer s.lock().Unlock()
	s.HiddenSections = slices.DeleteFunc(s.HiddenSections, func(k string) bool { return k == key })
	if hidden {
		s.HiddenSections = append(s.HiddenSections, key)
		slices.Sort(s.HiddenSections)
	}
	if len(s.HiddenSections) == 0 {
		s.HiddenSections = nil
	}
}

// ShowAllSections clears the hidden list.
func (s *Store) ShowAllSections() {
	s.lock().Lock()
	defer s.lock().Unlock()
	s.HiddenSections = nil
}

// RecycleAPIToken mints a fresh bearer token, invalidating every client that
// holds the old one. That is the point: it is how a leaked token is revoked.
func (s *Store) RecycleAPIToken() (string, error) {
	tok, err := NewAPIToken()
	if err != nil {
		return "", err
	}
	s.lock().Lock()
	s.APIToken = tok
	s.lock().Unlock()
	return tok, nil
}

// DefaultIntervalMin is the rhythm a fresh install polls at.
const DefaultIntervalMin = 5

// Interval reports the chosen polling rhythm in minutes.
func (s *Store) Interval() int {
	s.lock().RLock()
	defer s.lock().RUnlock()
	if s.IntervalMin == nil || *s.IntervalMin <= 0 {
		return DefaultIntervalMin
	}
	return *s.IntervalMin
}

// SetInterval records the polling rhythm in minutes.
func (s *Store) SetInterval(minutes int) {
	s.lock().Lock()
	defer s.lock().Unlock()
	if minutes > 0 {
		s.IntervalMin = &minutes
	}
}

// DefaultPath honours XDG_CONFIG_HOME and falls back to ~/.config/omagihu.
func DefaultPath() string {
	if dir := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); dir != "" {
		return filepath.Join(dir, "omagihu", "accounts.json")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".config", "omagihu", "accounts.json")
	}
	return filepath.Join(home, ".config", "omagihu", "accounts.json")
}

// Load reads the store at path. A missing file yields ErrNotConfigured so the
// caller can tell the difference between "not set up" and "broken".
func Load(path string) (*Store, error) {
	if path == "" {
		path = DefaultPath()
	}
	dir, err := store.Shared(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	raw, err := dir.Read(filepath.Base(path), 0o600)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s: %w", path, ErrNotConfigured)
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	var s Store
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	s.path = path
	return &s, nil
}

// Save writes the store atomically at 0600, minting an APIToken if absent.
func (s *Store) Save() error {
	s.lock().Lock()
	defer s.lock().Unlock()
	if s.path == "" {
		s.path = DefaultPath()
	}
	if s.Version == 0 {
		s.Version = 1
	}
	if s.APIToken == "" {
		tok, err := NewAPIToken()
		if err != nil {
			return err
		}
		s.APIToken = tok
	}

	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding store: %w", err)
	}
	raw = append(raw, '\n')

	dir, err := store.Shared(filepath.Dir(s.path))
	if err != nil {
		return err
	}
	return dir.Write(filepath.Base(s.path), raw, 0o600)
}

// Path reports where the store was loaded from or will be written.
func (s *Store) Path() string {
	s.lock().RLock()
	defer s.lock().RUnlock()
	if s.path == "" {
		return DefaultPath()
	}
	return s.path
}

// SetPath overrides the location, for tests and for --config.
func (s *Store) SetPath(path string) {
	s.lock().Lock()
	defer s.lock().Unlock()
	s.path = path
}

// Token returns the bearer token that guards the daemon's API. Reading through
// a method (rather than the field) lets callers hold it while a recycle handler
// rewrites it under the lock.
func (s *Store) Token() string {
	s.lock().RLock()
	defer s.lock().RUnlock()
	return s.APIToken
}

// AccountCount reports how many identities are configured, for the health
// handler that only needs a number and must not race an Upsert.
func (s *Store) AccountCount() int {
	s.lock().RLock()
	defer s.lock().RUnlock()
	return len(s.Accounts)
}

// Enabled returns the accounts the pollers should run for.
func (s *Store) Enabled() []Account {
	s.lock().RLock()
	defer s.lock().RUnlock()
	var out []Account
	for _, a := range s.Accounts {
		if a.Enabled {
			out = append(out, a)
		}
	}
	return out
}

// Find returns the account with the given id.
func (s *Store) Find(id string) (Account, bool) {
	s.lock().RLock()
	defer s.lock().RUnlock()
	i := slices.IndexFunc(s.Accounts, func(a Account) bool { return a.ID == id })
	if i < 0 {
		return Account{}, false
	}
	return s.Accounts[i], true
}

// Upsert adds an account or replaces the one sharing its id.
func (s *Store) Upsert(a Account) {
	s.lock().Lock()
	defer s.lock().Unlock()
	if i := slices.IndexFunc(s.Accounts, func(x Account) bool { return x.ID == a.ID }); i >= 0 {
		s.Accounts[i] = a
		return
	}
	s.Accounts = append(s.Accounts, a)
}

// Redacted copies the store with every secret replaced, for logs and for the
// accounts endpoint. Tokens must never leave the process.
//
// A pointer, because the store holds a lock and returning one by value copies
// it, which vet refuses and which would hand the caller a second lock over
// the same data. The only caller encodes it as JSON, where it makes no odds.
func (s *Store) Redacted() *Store {
	s.lock().RLock()
	defer s.lock().RUnlock()
	out := Store{
		Version:        s.Version,
		APIToken:       redact(s.APIToken),
		Monitoring:     s.Monitoring,
		IntervalMin:    s.IntervalMin,
		MCPEnabled:     s.MCPEnabled,
		Notify:         s.Notify,
		FetchEnabled:   s.FetchEnabled,
		FetchMin:       s.FetchMin,
		Roots:          slices.Clone(s.Roots),
		LocalOnly:      slices.Clone(s.LocalOnly),
		HiddenSections: slices.Clone(s.HiddenSections),
	}
	for _, a := range s.Accounts {
		a.Token = redact(a.Token)
		out.Accounts = append(out.Accounts, a)
	}
	return &out
}

func redact(secret string) string {
	if secret == "" {
		return ""
	}
	return "[redacted]"
}

// NewAPIToken mints the bearer token the panel and MCP clients present.
func NewAPIToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generating api token: %w", err)
	}
	return "omagihu_" + base64.RawURLEncoding.EncodeToString(buf), nil
}
