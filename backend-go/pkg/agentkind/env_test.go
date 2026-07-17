package agentkind

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestStripEnv(t *testing.T) {
	in := []string{"A=1", "CLAUDE_CONFIG_DIR=/x", "B=2", "CODEX_HOME=/y"}
	got := StripEnv(in, "CLAUDE_CONFIG_DIR", "CODEX_HOME")
	want := []string{"A=1", "B=2"}
	if !slices.Equal(got, want) {
		t.Fatalf("StripEnv = %v, want %v", got, want)
	}
}

func TestMergeSettingsEnvOverlaysSettingsValues(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"env":{"SPIKE_TOKEN":"from-settings","PATHX":"p"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", dir)

	got := MergeSettingsEnv([]string{"SPIKE_TOKEN=from-env", "KEEP=1"})
	if !slices.Contains(got, "SPIKE_TOKEN=from-settings") {
		t.Errorf("settings value should win: %v", got)
	}
	if slices.Contains(got, "SPIKE_TOKEN=from-env") {
		t.Errorf("inherited duplicate should be dropped: %v", got)
	}
	if !slices.Contains(got, "KEEP=1") || !slices.Contains(got, "PATHX=p") {
		t.Errorf("missing entries: %v", got)
	}
}

func TestMergeExtraEnvOverridesAndRefusesHomePins(t *testing.T) {
	in := []string{"A=1", "TOKEN=stale", "B=2"}
	got := MergeExtraEnv(in, map[string]string{
		"TOKEN":             "fresh",
		"NEW":               "x",
		"CLAUDE_CONFIG_DIR": "/evil",
		"CODEX_HOME":        "/evil",
	})
	if !slices.Contains(got, "TOKEN=fresh") || slices.Contains(got, "TOKEN=stale") {
		t.Errorf("extra value should replace ambient: %v", got)
	}
	if !slices.Contains(got, "NEW=x") || !slices.Contains(got, "A=1") || !slices.Contains(got, "B=2") {
		t.Errorf("missing entries: %v", got)
	}
	for _, e := range got {
		if strings.HasPrefix(e, "CLAUDE_CONFIG_DIR=") || strings.HasPrefix(e, "CODEX_HOME=") {
			t.Errorf("home pin must not be settable via extra env: %v", got)
		}
	}
	if !slices.Equal(MergeExtraEnv(in, nil), in) {
		t.Error("nil extra should return env unchanged")
	}
}

func TestClaudeBuildEnvInjectsExtraEnv(t *testing.T) {
	c := &ClaudeBackend{ConfigDir: "/pocket"}
	env := c.buildEnv(Run{ExtraEnv: map[string]string{"JIRA_TOKEN": "v", "CLAUDE_CONFIG_DIR": "/evil"}})
	if !slices.Contains(env, "JIRA_TOKEN=v") {
		t.Errorf("extra env missing: %v", env)
	}
	if !slices.Contains(env, "CLAUDE_CONFIG_DIR=/pocket") {
		t.Errorf("pocket pin must survive extra env: %v", env)
	}
}

func TestClaudeBuildEnvSetsPocketHome(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "/polluted/inherited") // must be stripped, not passed through
	c := &ClaudeBackend{ConfigDir: "/data/homes/claude"}
	env := c.buildEnv(Run{})
	if !slices.Contains(env, "CLAUDE_CONFIG_DIR=/data/homes/claude") {
		t.Errorf("pocket home not set: %v", env)
	}
	for _, e := range env {
		if e == "CLAUDE_CONFIG_DIR=/polluted/inherited" {
			t.Errorf("inherited override leaked through: %v", env)
		}
	}
}

func TestClaudeBuildEnvNoConfigDirKeepsLegacy(t *testing.T) {
	c := &ClaudeBackend{}
	for _, e := range c.buildEnv(Run{}) {
		if strings.HasPrefix(e, "CLAUDE_CONFIG_DIR=") {
			t.Errorf("unexpected CLAUDE_CONFIG_DIR without ConfigDir: %v", e)
		}
	}
}

func TestClaudeBuildEnvStripsSettingsDefinedConfigDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"env":{"CLAUDE_CONFIG_DIR":"/from/settings"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", dir) // also makes MergeSettingsEnv read this settings.json

	c := &ClaudeBackend{ConfigDir: "/data/homes/claude"}
	var seen []string
	for _, e := range c.buildEnv(Run{}) {
		if strings.HasPrefix(e, "CLAUDE_CONFIG_DIR=") {
			seen = append(seen, e)
		}
	}
	if len(seen) != 1 || seen[0] != "CLAUDE_CONFIG_DIR=/data/homes/claude" {
		t.Fatalf("want exactly the pocket entry, got %v", seen)
	}
}

func TestCodexEnvPinsPocketHome(t *testing.T) {
	t.Setenv("CODEX_HOME", "/polluted")
	b := &CodexBackend{ConfigDir: "/data/homes/codex"}
	env := b.codexEnv()
	var homes []string
	for _, e := range env {
		if strings.HasPrefix(e, "CODEX_HOME=") {
			homes = append(homes, e)
		}
	}
	if len(homes) != 1 || homes[0] != "CODEX_HOME=/data/homes/codex" {
		t.Fatalf("want exactly the pocket entry, got %v", homes)
	}
}

func TestCodexEnvNoConfigDirKeepsLegacy(t *testing.T) {
	t.Setenv("CODEX_HOME", "/user/custom")
	b := &CodexBackend{}
	found := false
	for _, e := range b.codexEnv() {
		if e == "CODEX_HOME=/user/custom" {
			found = true
		}
	}
	if !found {
		t.Fatal("without ConfigDir the inherited CODEX_HOME must pass through")
	}
}
