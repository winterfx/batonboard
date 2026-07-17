// Package watcher polls external sources on a per-user schedule and
// turns new hits into rows in the `tasks` table. Adapters implement
// Source; the runner owns persistence, dedup, scheduling, and dispatch.
//
// Adding a new source is meant to be a one-file change:
//
//  1. Implement Source in a new file under this package.
//  2. Call Register(&yourSource{}) from an init().
//
// No schema changes, no runner changes, no router changes.
package watcher

import (
	"context"
	"sort"
)

// Item is what an adapter yields per hit. Key + source must uniquely
// identify the external object — runner stores them into
// tasks.external_key / tasks.external_source and relies on the existing
// idx_tasks_external unique index for dedup, so re-emitting the same
// item is harmless.
//
// Fields feeds the title_tmpl and prompt_tmpl variables; the runner
// also injects "external_key" / "external_url" / "title" /
// "description" / "priority" itself so common templates don't need
// adapter-specific knowledge.
type Item struct {
	Key         string
	URL         string
	Title       string
	Description string
	Priority    string // "high" | "medium" | "low" | ""
	Fields      map[string]string
}

// FetchResult bundles the new items and the cursor to persist for the
// next tick. NextCursor is opaque to the runner — adapters write
// whatever string they want to read back (timestamp, max ID, JSON, …).
type FetchResult struct {
	Items      []Item
	NextCursor string
}

// FetchRequest is what the runner hands an adapter each tick.
type FetchRequest struct {
	UserID string
	Query  string // exactly what's in watchers.query — adapter parses
	Cursor string // exactly what was returned last time (empty on first run)
	Creds  Credentials
}

// Credentials is intentionally a flat map so adding a new source
// doesn't require changing this struct. Each adapter documents which
// keys it reads (see jira.go / github.go).
type Credentials map[string]string

// Source is the entire contract for adding a new automation source.
// One method. Stateless. The runner handles dedup, scheduling,
// dispatch.
type Source interface {
	Key() string
	Fetch(ctx context.Context, req FetchRequest) (FetchResult, error)
}

var registry = map[string]Source{}

// Register adds a source to the global registry. Intended to be called
// from init(). Panics on duplicate keys so test runs catch the mistake
// instead of silently shadowing.
func Register(s Source) {
	if s == nil || s.Key() == "" {
		panic("watcher: Register with nil source or empty key")
	}
	if _, dup := registry[s.Key()]; dup {
		panic("watcher: duplicate source key " + s.Key())
	}
	registry[s.Key()] = s
}

// Get returns the registered source by key, or nil.
func Get(key string) Source { return registry[key] }

// Keys returns all registered source keys, sorted, for /api/watchers/sources.
func Keys() []string {
	out := make([]string, 0, len(registry))
	for k := range registry {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
