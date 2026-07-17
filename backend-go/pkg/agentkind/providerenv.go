package agentkind

// Provider auth resolution for codex spawns.
//
// Codex's config.toml may declare a custom model provider whose bearer token
// comes from an environment variable (`env_key` inside [model_providers.*]).
// A daemon launched as a GUI app (Finder/launchd) inherits a minimal
// environment that lacks variables exported in the user's shell rc, so codex
// would accept the turn and then die with "Missing environment variable".
//
// At spawn we parse the pocket config's active provider env_key and, when the
// variable is absent from the child env, resolve it from the user's login
// shell and inject it into the codex child environment ONLY — never into the
// daemon's own environment. Deliberately NOT sourced from the connector
// store: connector credentials belong to plugins, the model-provider token
// belongs to the AI harness itself, and the two must stay separate.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// ParseCodexProviderConfig extracts the two keys provider auth needs from a
// codex config.toml: top-level `model_provider`, then `base_url` and
// `env_key` inside the matching [model_providers.<name>] table. Deliberately
// a line scanner, not a TOML dependency — the keys are flat strings and
// codexhome.go already treats this file as text.
func ParseCodexProviderConfig(raw string) (baseURL, envKey string) {
	lines := strings.Split(raw, "\n")

	provider := ""
	inSection := false
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			inSection = true
			continue
		}
		if inSection {
			continue
		}
		if key, val, ok := cutTOMLKV(line); ok && key == "model_provider" {
			provider = val
		}
	}
	if provider == "" {
		return "", ""
	}

	section := ""
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.Trim(line, "[]")
			continue
		}
		if section != "model_providers."+provider {
			continue
		}
		key, val, ok := cutTOMLKV(line)
		if !ok {
			continue
		}
		switch key {
		case "base_url":
			baseURL = val
		case "env_key":
			envKey = val
		}
	}
	return baseURL, envKey
}

// cutTOMLKV splits `key = "value" # comment` into (key, unquoted value).
func cutTOMLKV(line string) (key, val string, ok bool) {
	key, val, ok = strings.Cut(line, "=")
	if !ok {
		return "", "", false
	}
	key = strings.TrimSpace(key)
	val = strings.TrimSpace(val)
	if i := strings.Index(val, " #"); i >= 0 {
		val = strings.TrimSpace(val[:i])
	}
	val = strings.Trim(val, `"'`)
	return key, val, true
}

// envVarNameRE guards the name we interpolate into the probe script — an
// env_key that isn't env-var shaped is ignored rather than executed.
var envVarNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ensureProviderEnv returns env, extended with the active provider's env_key
// variable when the pocket config requires one that env is missing. The value
// comes from the daemon environment if present, else from a login-shell probe.
// When the variable is required but unresolvable the run must not spawn —
// codex would only fail later with a less actionable error — so an error is
// returned for the caller to emit.
func (b *CodexBackend) ensureProviderEnv(ctx context.Context, codexHome string, env []string) ([]string, error) {
	if codexHome == "" {
		return env, nil
	}
	raw, err := os.ReadFile(filepath.Join(codexHome, codexConfigFile))
	if err != nil {
		// No config → official ChatGPT auth (auth.json); nothing to resolve.
		if errors.Is(err, os.ErrNotExist) {
			return env, nil
		}
		return env, fmt.Errorf("read codex provider config: %w", err)
	}
	_, envKey := ParseCodexProviderConfig(string(raw))
	if envKey == "" || !envVarNameRE.MatchString(envKey) {
		return env, nil
	}
	if envHasNonEmpty(env, envKey) {
		return env, nil
	}
	lookup := b.LookupLoginEnv
	if lookup == nil {
		lookup = probeLoginShellEnvVar
	}
	val, perr := lookup(ctx, envKey)
	if perr != nil {
		return env, fmt.Errorf("codex provider auth: %s is not set in the daemon environment and the login-shell probe failed (%v); export it in your shell rc or set it with `launchctl setenv %s <value>` and relaunch", envKey, perr, envKey)
	}
	if val == "" {
		return env, fmt.Errorf("codex provider auth: %s (config.toml env_key) is not set in the daemon environment or the login shell; export it in your shell rc or set it with `launchctl setenv %s <value>` and relaunch", envKey, envKey)
	}
	slog.Info("codex provider token resolved from login shell", "var", envKey)
	return append(StripEnv(env, envKey), envKey+"="+val), nil
}

// envHasNonEmpty reports whether env contains key with a non-empty value.
func envHasNonEmpty(env []string, key string) bool {
	prefix := key + "="
	for _, e := range env {
		if strings.HasPrefix(e, prefix) && len(e) > len(prefix) {
			return true
		}
	}
	return false
}

const (
	// loginShellProbeTimeout bounds the probe: shell init can hang (the reason
	// augmentPath avoids `zsh -lc` for PATH), so a stuck rc fails the probe
	// instead of wedging the spawn.
	loginShellProbeTimeout = 5 * time.Second
	// loginShellProbeTTL caches successful probes briefly. Long enough to keep
	// bursts of spawns from each paying a shell startup, short enough that a
	// token rotated in the shell rc is picked up without a daemon restart.
	loginShellProbeTTL = 5 * time.Minute
)

var loginEnvCache = struct {
	sync.Mutex
	vals map[string]loginEnvEntry
}{vals: map[string]loginEnvEntry{}}

type loginEnvEntry struct {
	val string
	at  time.Time
}

// probeLoginShellEnvVar reads one environment variable from the user's login
// shell ($SHELL -l -i -c, so zsh sources ~/.zshrc). Marker delimiters isolate
// the value from any rc noise on stdout; stdin is the null device so an
// interactive prompt can't block. Only successful lookups are cached — a
// missing variable re-probes next spawn so a fixed rc takes effect immediately.
func probeLoginShellEnvVar(ctx context.Context, name string) (string, error) {
	loginEnvCache.Lock()
	if e, ok := loginEnvCache.vals[name]; ok && time.Since(e.at) < loginShellProbeTTL {
		loginEnvCache.Unlock()
		return e.val, nil
	}
	loginEnvCache.Unlock()

	shell := strings.TrimSpace(os.Getenv("SHELL"))
	if shell == "" {
		shell = "/bin/zsh"
	}
	ctx, cancel := context.WithTimeout(ctx, loginShellProbeTimeout)
	defer cancel()
	const begin, end = "__OT_ENV_BEGIN__", "__OT_ENV_END__"
	script := fmt.Sprintf(`printf '%s%%s%s' "$%s"`, begin, end, name)
	cmd := exec.CommandContext(ctx, shell, "-l", "-i", "-c", script)
	out, err := cmd.Output()
	val := extractBetweenMarkers(out, begin, end)
	if val == "" {
		if err != nil {
			return "", fmt.Errorf("%s: %w", shell, err)
		}
		return "", nil
	}
	loginEnvCache.Lock()
	loginEnvCache.vals[name] = loginEnvEntry{val: val, at: time.Now()}
	loginEnvCache.Unlock()
	return val, nil
}

// extractBetweenMarkers returns the text between the LAST begin marker and
// the next end marker — rc files may print before the probe's own output.
func extractBetweenMarkers(out []byte, begin, end string) string {
	i := bytes.LastIndex(out, []byte(begin))
	if i < 0 {
		return ""
	}
	rest := out[i+len(begin):]
	j := bytes.Index(rest, []byte(end))
	if j < 0 {
		return ""
	}
	return string(rest[:j])
}
