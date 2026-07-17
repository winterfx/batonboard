package capabilities

// gc.go — pocket plugin garbage collection.
//
// GCPlugins removes every pocket-installed plugin whose key is NOT in the
// keep set. Claude pocket uses the installed_plugins.json ledger (user-scope
// entries) + `claude plugin uninstall <key> --scope user -y`. Codex pocket
// uses InstalledCodexPlugins() + `codex plugin remove <key>`, gated behind
// CodexHomeActive so GC never races a concurrent spawn's write→spawn window.

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/winterfx/batonboard/backend-go/pkg/agentkind"
)

// GCResult reports one GC pass.
type GCResult struct {
	ClaudeRemoved []string `json:"claude_removed"`
	CodexRemoved  []string `json:"codex_removed"`
	CodexSkipped  bool     `json:"codex_skipped"` // active runs on the codex home
	Errors        []string `json:"errors"`
}

// GCPlugins removes every pocket-installed plugin whose key is NOT in keep.
// Both pockets are best-effort: a failure for one key is recorded in
// GCResult.Errors and processing continues. Nil keep treats every plugin as
// unreferenced (cleans all).
func (s *Service) GCPlugins(ctx context.Context, keep []string) GCResult {
	var res GCResult

	keepSet := make(map[string]bool, len(keep))
	for _, k := range keep {
		keepSet[strings.TrimSpace(k)] = true
	}

	// --- claude pocket ---
	if s.configDir != "" {
		res.ClaudeRemoved, res.Errors = s.gcClaudePocket(ctx, keepSet, res.Errors)
	}

	// --- codex pocket ---
	if s.codexConfigDir != "" {
		removed, skipped, errs := s.gcCodexPocket(ctx, keepSet)
		res.CodexRemoved = removed
		res.CodexSkipped = skipped
		res.Errors = append(res.Errors, errs...)
	}

	return res
}

// gcClaudePocket removes user-scope entries from the claude pocket that are
// not in keepSet. Returns (removed keys, appended errors).
//
// Unlike the codex pocket, claude-side GC takes no active-run lock: a removal
// racing a live session or a concurrent ResolvePluginDirs degrades at most one
// run (--plugin-dir pointing at a removed dir) and self-heals on the next
// dispatch (the ledger-based pluginInstallPath sees path=="" and reinstalls).
// Fire-and-forget GC accepts this trade-off.
func (s *Service) gcClaudePocket(ctx context.Context, keepSet map[string]bool, errs []string) (removed []string, outErrs []string) {
	outErrs = errs

	// Read the pocket ledger directly (same struct the rest of the package uses).
	ledgerPath := filepath.Join(s.configDir, "plugins", "installed_plugins.json")
	installed, _ := readJSON[installedPluginsFile](ledgerPath)

	// Collect user-scope keys that are not in keep, sorted for determinism.
	var toRemove []string
	for key, entries := range installed.Plugins {
		for _, e := range entries {
			if e.Scope == "user" {
				if !keepSet[key] {
					toRemove = append(toRemove, key)
				}
				break // one user-scope entry is enough to decide
			}
		}
	}
	sort.Strings(toRemove)

	for _, key := range toRemove {
		cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		// user-scope uninstall: --scope user -y  (skip TTY confirmation)
		cmd := s.command(cctx, "plugin", "uninstall", key, "--scope", "user", "-y")
		_, _, err := runCapture(cmd)
		cancel()
		if err != nil {
			outErrs = append(outErrs, fmt.Sprintf("claude uninstall %s: %s", key, err))
			continue
		}
		removed = append(removed, key)
	}
	return removed, outErrs
}

// gcCodexPocket removes codex-pocket keys not in keepSet. Returns (removed,
// skipped, errors).
func (s *Service) gcCodexPocket(ctx context.Context, keepSet map[string]bool) (removed []string, skipped bool, errs []string) {
	// Fast path: if a run is already active, skip entirely.
	if agentkind.CodexHomeActive(s.codexConfigDir) {
		return nil, true, nil
	}

	// Acquire the per-home lock, then re-check (a run may have started while
	// we waited on the lock).
	mu := agentkind.CodexHomeLock(s.codexConfigDir)
	mu.Lock()
	defer mu.Unlock()

	if agentkind.CodexHomeActive(s.codexConfigDir) {
		return nil, true, nil
	}

	// Enumerate installed keys.
	keys, err := s.InstalledCodexPlugins()
	if err != nil {
		return nil, false, []string{fmt.Sprintf("list codex plugins: %s", err)}
	}

	// Filter to keys not in keep.
	var toRemove []string
	for _, key := range keys {
		if !keepSet[key] {
			toRemove = append(toRemove, key)
		}
	}

	for _, key := range toRemove {
		cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		cmd := s.codexCommand(cctx, "plugin", "remove", key)
		_, _, rerr := runCapture(cmd)
		cancel()
		if rerr != nil {
			errs = append(errs, fmt.Sprintf("codex remove %s: %s", key, rerr))
			continue
		}
		removed = append(removed, key)
	}

	// Normalize plugin tables once, after all removals (best-effort).
	if len(toRemove) > 0 {
		if nerr := agentkind.NormalizeCodexPluginTables(s.codexConfigDir); nerr != nil {
			errs = append(errs, fmt.Sprintf("normalize codex plugin tables: %s", nerr))
		}
	}

	return removed, false, errs
}
