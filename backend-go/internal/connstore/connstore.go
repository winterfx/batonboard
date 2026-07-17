// Package connstore is the daemon-local personal connector store: the
// credentials a user configures for their plugins (API keys, tokens) live in
// a 0600 JSON file on the daemon host and never leave the machine — the
// server proxies set/delete/list over the WS RPC but stores nothing, and
// dispatches carry no values. Spawn-time injection reads this store directly
// and narrows it to each run's declared plugin requirements.
//
// Connectors are deliberately personal, not team state: an agent acts with
// the identity of whoever's runtime executes it. Team-shared service-account
// credentials (watcher integrations) remain in the server's app_settings.
package connstore

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"
)

// nameRE matches environment-variable-shaped names — the name becomes a
// spawn env var, so it must stay strict.
var nameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// Entry is one stored value's metadata (List never exposes values).
type Entry struct {
	Name      string `json:"name"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

type storedValue struct {
	Value     string `json:"value"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

type fileShape struct {
	Values map[string]storedValue `json:"values"`
}

// Store reads/writes connectors.json under the daemon config dir. Zero-value
// is unusable — use New. All methods are safe for concurrent use.
type Store struct {
	path string
	mu   sync.Mutex
}

// New returns a store rooted at dir (the daemon config dir, alongside
// credentials.json). The file is created lazily on first Set.
func New(dir string) *Store {
	return &Store{path: filepath.Join(dir, "connectors.json")}
}

func (s *Store) load() fileShape {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return fileShape{Values: map[string]storedValue{}}
	}
	var f fileShape
	if err := json.Unmarshal(data, &f); err != nil || f.Values == nil {
		return fileShape{Values: map[string]storedValue{}}
	}
	return f
}

// write persists via temp-file + rename so a crash never leaves a truncated
// store, and creates the file 0600 — it holds plaintext credentials.
func (s *Store) write(f fileShape) error {
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// List returns stored names + timestamps, sorted, never values.
func (s *Store) List() []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.load()
	out := make([]Entry, 0, len(f.Values))
	for name, v := range f.Values {
		out = append(out, Entry{Name: name, UpdatedAt: v.UpdatedAt})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Values returns a name→plaintext copy for spawn-time injection.
func (s *Store) Values() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.load()
	out := make(map[string]string, len(f.Values))
	for name, v := range f.Values {
		out[name] = v.Value
	}
	return out
}

// Names returns just the stored names, for preflight presence checks.
func (s *Store) Names() []string {
	entries := s.List()
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Name
	}
	return out
}

// Set stores value under name (an env-var-shaped key), stamping UpdatedAt.
// An empty value is rejected — use Delete to remove an entry.
func (s *Store) Set(name, value string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("invalid name %q: must be env-var shaped", name)
	}
	if value == "" {
		return fmt.Errorf("empty value: use delete to remove")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.load()
	f.Values[name] = storedValue{Value: value, UpdatedAt: time.Now().UTC().Format(time.RFC3339)}
	return s.write(f)
}

// Delete removes name from the store. Idempotent: deleting a name that isn't
// present is a no-op, not an error.
func (s *Store) Delete(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("invalid name %q", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.load()
	if _, ok := f.Values[name]; !ok {
		return nil // idempotent
	}
	delete(f.Values, name)
	return s.write(f)
}
