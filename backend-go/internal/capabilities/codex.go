package capabilities

// codex.go adds the codex plugin track to Service: pocket-scoped install checks
// and ensure-install shell-outs. Every shell-out runs with CODEX_HOME pinned to
// the daemon-owned pocket so the user's real ~/.codex is never touched.

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/winterfx/batonboard/backend-go/pkg/agentkind"
)

// WithCodexConfigDir sets the codex pocket home (CODEX_HOME for shell-outs and
// the root for config.toml / plugins/cache scanning). Returns s for chaining.
func (s *Service) WithCodexConfigDir(dir string) *Service {
	s.codexConfigDir = dir
	return s
}

// WithCodexBinary overrides the codex binary used for plugin shell-outs.
// Empty string resolves to "codex" (honoring OPEN_TICKETS_CODEX_BINARY).
// Returns s for chaining.
func (s *Service) WithCodexBinary(bin string) *Service {
	s.codexBin = bin
	return s
}

// resolvedCodexBin returns the effective codex binary: explicit override >
// OPEN_TICKETS_CODEX_BINARY env var > "codex".
func (s *Service) resolvedCodexBin() string {
	if s.codexBin != "" {
		return s.codexBin
	}
	if b := strings.TrimSpace(os.Getenv("OPEN_TICKETS_CODEX_BINARY")); b != "" {
		return b
	}
	return "codex"
}

// codexCommand builds the exec.Cmd for a codex plugin shell-out. The env is
// derived from os.Environ() with settings env overlaid, both CODEX_HOME and
// CLAUDE_CONFIG_DIR stripped, then CODEX_HOME pinned to the pocket.
func (s *Service) codexCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, s.resolvedCodexBin(), args...)
	env := agentkind.StripEnv(agentkind.MergeSettingsEnv(os.Environ()), "CODEX_HOME", "CLAUDE_CONFIG_DIR")
	if s.codexConfigDir != "" {
		env = append(env, "CODEX_HOME="+s.codexConfigDir)
	}
	cmd.Env = env
	return cmd
}

// InstalledCodexPlugins returns the union of plugin keys found in the pocket
// config.toml ([plugins."<key>"] table headers, whole file including managed
// block) and in plugins/cache/<marketplace>/<name>/ directory entries
// (→ "name@marketplace"). Missing home/config returns empty set, nil error.
// Output is sorted for determinism.
func (s *Service) InstalledCodexPlugins() ([]string, error) {
	if s.codexConfigDir == "" {
		return []string{}, nil
	}

	keys := map[string]bool{}

	// Source 1: [plugins."<key>"] table headers in config.toml.
	configPath := filepath.Join(s.codexConfigDir, "config.toml")
	if data, err := os.ReadFile(configPath); err == nil {
		for _, line := range scanLines(string(data)) {
			if k := extractPluginTableKey(line); k != "" {
				keys[k] = true
			}
		}
	}

	// Source 2: plugins/cache/<marketplace>/<name>/ directory scan.
	for _, k := range installedCodexCacheKeys(s.codexConfigDir) {
		keys[k] = true
	}

	out := make([]string, 0, len(keys))
	for k := range keys {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, nil
}

// installedCodexCacheKeys scans <pocket>/plugins/cache/<marketplace>/<name>/
// directories and returns "name@marketplace" keys.
func installedCodexCacheKeys(codexConfigDir string) []string {
	cacheDir := filepath.Join(codexConfigDir, "plugins", "cache")
	marketplaces, err := os.ReadDir(cacheDir)
	if err != nil {
		return nil
	}
	var keys []string
	for _, mkt := range marketplaces {
		if !mkt.IsDir() {
			continue
		}
		pluginsDir := filepath.Join(cacheDir, mkt.Name())
		names, err := os.ReadDir(pluginsDir)
		if err != nil {
			continue
		}
		for _, name := range names {
			if !name.IsDir() {
				continue
			}
			keys = append(keys, name.Name()+"@"+mkt.Name())
		}
	}
	return keys
}

// extractPluginTableKey parses a TOML table header line of the form
// [plugins."<key>"] or [plugins.'<key>'] and returns the key. Returns "" for
// non-matching lines.
func extractPluginTableKey(line string) string {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, `[plugins."`) && !strings.HasPrefix(trimmed, `[plugins.'`) {
		return ""
	}
	// Strip leading [plugins. and trailing ]
	inner := trimmed[len(`[plugins.`):]
	inner = strings.TrimSuffix(inner, "]")
	inner = strings.TrimSpace(inner)
	// Strip surrounding quotes (single or double)
	if len(inner) >= 2 {
		q := inner[0]
		if (q == '"' || q == '\'') && inner[len(inner)-1] == q {
			return inner[1 : len(inner)-1]
		}
	}
	return inner
}

// EnsureCodexPlugins installs each declared key that is not already in
// InstalledCodexPlugins. For each missing key: acquires
// agentkind.CodexHomeLock(codexConfigDir), preregisters each marketplace URL
// (tolerates "already"/"exists" output), runs `codex plugin add <key>`, then
// calls agentkind.NormalizeCodexPluginTables — all inside the lock. Best-effort
// per key (collects errors, keeps going). Returns the final installed set +
// per-key error strings. Empty codexConfigDir returns errors for every declared
// key (no shell-outs).
func (s *Service) EnsureCodexPlugins(ctx context.Context, declared, marketplaceURLs []string) (installed []string, errs []string) {
	if s.codexConfigDir == "" {
		for _, key := range declared {
			if key = strings.TrimSpace(key); key != "" {
				errs = append(errs, fmt.Sprintf("%s: codex pocket home not configured", key))
			}
		}
		return []string{}, errs
	}

	// Get current installed set.
	current, _ := s.InstalledCodexPlugins()
	currentSet := make(map[string]bool, len(current))
	for _, k := range current {
		currentSet[k] = true
	}

	for _, key := range declared {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if currentSet[key] {
			continue
		}

		// Not installed: acquire the per-home lock for the install window.
		mu := agentkind.CodexHomeLock(s.codexConfigDir)
		mu.Lock()

		installErr := s.installCodexPlugin(ctx, key, marketplaceURLs)

		mu.Unlock()

		if installErr != nil {
			errs = append(errs, fmt.Sprintf("%s: %s", key, installErr))
			continue
		}
		currentSet[key] = true
	}

	// Return final installed set (keys that are now in the pocket).
	out := make([]string, 0, len(currentSet))
	for k := range currentSet {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, errs
}

// installCodexPlugin preregisters marketplaces, installs the key, and
// normalizes plugin tables — all assumed to be called with the home lock held.
func (s *Service) installCodexPlugin(ctx context.Context, key string, marketplaceURLs []string) error {
	var marketplaceErr string

	// Preregister marketplaces (best-effort; tolerate "already"/"exists").
	for _, url := range marketplaceURLs {
		url = strings.TrimSpace(url)
		if url == "" {
			continue
		}
		mCtx, mCancel := context.WithTimeout(ctx, 90*time.Second)
		cmd := s.codexCommand(mCtx, "plugin", "marketplace", "add", url)
		stdout, stderr, err := runCapture(cmd)
		mCancel()
		if err != nil {
			lower := strings.ToLower(stdout + "\n" + stderr)
			if !strings.Contains(lower, "already") && !strings.Contains(lower, "exists") {
				// Non-idempotent failure: record and continue — let the install surface the real error.
				output := strings.TrimSpace(stdout + "\n" + stderr)
				slog.Warn("marketplace add failed; continuing to plugin add",
					"url", url, "output", output, "error", err)
				marketplaceErr = output
			}
		}
	}

	// Install the plugin.
	pCtx, pCancel := context.WithTimeout(ctx, 180*time.Second)
	cmd := s.codexCommand(pCtx, "plugin", "add", key)
	stdout, stderr, err := runCapture(cmd)
	pCancel()
	if err != nil {
		detail := strings.TrimSpace(stdout + "\n" + stderr)
		if detail == "" {
			detail = err.Error()
		}
		// Append marketplace error to help surface root cause if it occurred.
		if marketplaceErr != "" {
			detail = detail + "; marketplace preregistration earlier failed: " + marketplaceErr
		}
		return fmt.Errorf("codex plugin add: %s", detail)
	}

	// Normalize plugin tables inside the lock.
	if nerr := agentkind.NormalizeCodexPluginTables(s.codexConfigDir); nerr != nil {
		// Non-fatal: normalization failure is best-effort; the install succeeded.
		_ = nerr
	}

	return nil
}

// scanLines splits text into lines (handling both \n and \r\n).
func scanLines(text string) []string {
	var lines []string
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return lines
}
