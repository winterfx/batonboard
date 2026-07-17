package capabilities

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestScanMCPServers(t *testing.T) {
	servers := map[string]mcpServerConf{
		"jira": {
			Command: "npx",
			Args:    []string{"-y", "jira-mcp", "--site", "${JIRA_SITE}"},
			Env:     map[string]string{"TOKEN": "${JIRA_TOKEN}", "LITERAL": "not-a-ref"},
		},
		"grafana": {
			Type:    "http",
			URL:     "https://${GRAFANA_HOST}/mcp",
			Headers: map[string]string{"Authorization": "Bearer ${GRAFANA_KEY}"},
		},
		"local": {
			// Path commands and placeholder commands are not PATH-resolvable;
			// defaults and CLAUDE_PLUGIN_ROOT are satisfiable without config.
			Command: "${CLAUDE_PLUGIN_ROOT}/bin/server",
			Env:     map[string]string{"MODE": "${MODE:-fast}"},
		},
		"vendored": {Command: "/opt/tools/server"},
		"docker":   {Command: "docker", Args: []string{"run", "img"}},
	}
	env, bins := scanMCPServers(servers)
	wantEnv := []string{"GRAFANA_HOST", "GRAFANA_KEY", "JIRA_SITE", "JIRA_TOKEN"}
	wantBins := []string{"docker", "npx"}
	if !reflect.DeepEqual(env, wantEnv) {
		t.Errorf("env = %v, want %v", env, wantEnv)
	}
	if !reflect.DeepEqual(bins, wantBins) {
		t.Errorf("bins = %v, want %v", bins, wantBins)
	}
}

func TestScanMCPServersEmpty(t *testing.T) {
	env, bins := scanMCPServers(nil)
	if len(env) != 0 || len(bins) != 0 {
		t.Errorf("expected empty scan, got env=%v bins=%v", env, bins)
	}
}

// fakeBinDir creates a dir holding one executable stub per name and returns it.
func fakeBinDir(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestBuildPreflight(t *testing.T) {
	binDir := fakeBinDir(t, "gh")
	henv := newHostEnvFrom(
		map[string]string{"JIRA_TOKEN": "from-settings"},
		[]string{"ATLASSIAN_API_TOKEN=from-proc", "PATH=" + binDir},
	)

	req := &Requires{
		Env: []EnvReq{
			{Name: "JIRA_TOKEN"},
			{Name: "GRAFANA_KEY", Aliases: []string{"ATLASSIAN_API_TOKEN"}},
			{Name: "OPT_KEY", Optional: true},
		},
		Bins: []BinReq{
			{Name: "gh", InstallHint: "brew install gh"},
			{Name: "opt-tool", Optional: true},
		},
	}
	pf := buildPreflight(req, []string{"JIRA_TOKEN", "UNDECLARED_KEY"}, []string{"npx"}, henv)
	if pf == nil {
		t.Fatal("expected preflight")
	}

	byName := map[string]EnvCheck{}
	for _, c := range pf.Env {
		byName[c.Name] = c
	}
	if c := byName["JIRA_TOKEN"]; !c.Satisfied || c.Source != "claude-settings" || !c.Declared {
		t.Errorf("JIRA_TOKEN check mismatch: %+v", c)
	}
	if c := byName["GRAFANA_KEY"]; !c.Satisfied || c.Via != "ATLASSIAN_API_TOKEN" || c.Source != "process-env" {
		t.Errorf("GRAFANA_KEY alias check mismatch: %+v", c)
	}
	if c := byName["OPT_KEY"]; c.Satisfied || !c.Optional {
		t.Errorf("OPT_KEY check mismatch: %+v", c)
	}
	// Detected JIRA_TOKEN is covered by the declaration — no duplicate row.
	if len(pf.Env) != 4 {
		t.Errorf("expected 4 env checks, got %+v", pf.Env)
	}
	if c := byName["UNDECLARED_KEY"]; c.Declared || c.Satisfied {
		t.Errorf("UNDECLARED_KEY check mismatch: %+v", c)
	}

	binByName := map[string]BinCheck{}
	for _, c := range pf.Bins {
		binByName[c.Name] = c
	}
	if c := binByName["gh"]; !c.Found || c.Path == "" || c.InstallHint != "brew install gh" {
		t.Errorf("gh check mismatch: %+v", c)
	}
	// npx was detected from .mcp.json, is absent from PATH, and blocks:
	// the MCP server cannot start without its runner.
	if c := binByName["npx"]; c.Found || c.Declared {
		t.Errorf("npx check mismatch: %+v", c)
	}
	if pf.Ready {
		t.Error("expected Ready=false (npx missing)")
	}
}

func TestBuildPreflightReady(t *testing.T) {
	binDir := fakeBinDir(t, "npx")
	henv := newHostEnvFrom(nil, []string{"JIRA_TOKEN=x", "PATH=" + binDir})
	req := &Requires{
		Env:  []EnvReq{{Name: "JIRA_TOKEN"}, {Name: "OPT", Optional: true}},
		Bins: []BinReq{{Name: "missing-tool", Optional: true}},
	}
	pf := buildPreflight(req, nil, []string{"npx"}, henv)
	if pf == nil || !pf.Ready {
		t.Fatalf("expected ready preflight, got %+v", pf)
	}
}

func TestBuildPreflightNothingToCheck(t *testing.T) {
	henv := newHostEnvFrom(nil, nil)
	if pf := buildPreflight(nil, nil, nil, henv); pf != nil {
		t.Errorf("expected nil preflight, got %+v", pf)
	}
	if pf := buildPreflight(&Requires{Services: []string{"jira"}}, nil, nil, henv); pf != nil {
		t.Errorf("services-only requires should not produce checks, got %+v", pf)
	}
}

func TestEnvWhitelistAndFilter(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".claude-plugin"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"requires": {"env": [{"name": "JIRA_TOKEN", "aliases": ["ATLASSIAN_API_TOKEN"]}]}}`
	if err := os.WriteFile(filepath.Join(dir, ".claude-plugin", "plugin.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	mcpJSON := `{"mcpServers": {"g": {"type": "http", "url": "https://x/mcp", "headers": {"Authorization": "Bearer ${GRAFANA_KEY}"}}}}`
	if err := os.WriteFile(filepath.Join(dir, ".mcp.json"), []byte(mcpJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	allowed := EnvWhitelist([]string{dir, ""})
	for _, want := range []string{"JIRA_TOKEN", "ATLASSIAN_API_TOKEN", "GRAFANA_KEY"} {
		if !allowed[want] {
			t.Errorf("whitelist missing %s: %v", want, allowed)
		}
	}

	dispatch := map[string]string{
		"JIRA_TOKEN":   "a",
		"GRAFANA_KEY":  "b",
		"GITHUB_TOKEN": "c", // stored team-side but undeclared by this plugin
	}
	got := FilterEnv(dispatch, allowed)
	if len(got) != 2 || got["JIRA_TOKEN"] != "a" || got["GRAFANA_KEY"] != "b" {
		t.Errorf("filtered env mismatch: %v", got)
	}
	if _, leaked := got["GITHUB_TOKEN"]; leaked {
		t.Error("undeclared credential leaked through the whitelist")
	}
	if FilterEnv(nil, allowed) != nil || FilterEnv(dispatch, nil) != nil {
		t.Error("empty inputs should filter to nil")
	}
}

func TestProbeEnv(t *testing.T) {
	home := t.TempDir()
	settings := `{"env": {"FROM_SETTINGS": "x"}}`
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	t.Setenv("FROM_PROC", "y")

	s := NewService(home, "").WithConnectorNames(func() []string { return []string{"FROM_STORE"} })
	got := s.ProbeEnv([]string{"FROM_STORE", "FROM_SETTINGS", "FROM_PROC", "NOWHERE"})
	want := []EnvProbe{
		{Name: "FROM_STORE", Satisfied: true, Source: "connectors"},
		{Name: "FROM_SETTINGS", Satisfied: true, Source: "claude-settings"},
		{Name: "FROM_PROC", Satisfied: true, Source: "process-env"},
		{Name: "NOWHERE"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ProbeEnv = %+v, want %+v", got, want)
	}
}

func TestDiscoverPluginRequiresPreflight(t *testing.T) {
	home := t.TempDir()
	installPath := filepath.Join(home, ".claude", "plugins", "cache", "jira-plugin")
	if err := os.MkdirAll(filepath.Join(installPath, ".claude-plugin"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{
		"version": "1.0.0",
		"requires": {
			"services": ["jira"],
			"env": [
				{"name": "JIRA_TOKEN", "type": "secret"},
				{"name": "MISSING_KEY"}
			],
			"bins": [{"name": "gh", "installHint": "brew install gh"}]
		}
	}`
	if err := os.WriteFile(filepath.Join(installPath, ".claude-plugin", "plugin.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	mcpJSON := `{"mcpServers": {"jira": {"command": "npx", "args": ["-y", "jira-mcp"], "env": {"T": "${JIRA_TOKEN}", "U": "${SCANNED_ONLY}"}}}}`
	if err := os.WriteFile(filepath.Join(installPath, ".mcp.json"), []byte(mcpJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	pluginsFile := filepath.Join(home, ".claude", "plugins", "installed_plugins.json")
	body := `{"plugins": {"jira-plugin@mkt": [{"scope":"user","installPath":"` + installPath + `","version":"1.0.0"}]}}`
	if err := os.WriteFile(pluginsFile, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	// Pin the spawn env the preflight sees: settings.json env block via
	// CLAUDE_CONFIG_DIR, one process env var, and a PATH with gh + npx.
	settings := `{"env": {"JIRA_TOKEN": "secret-value"}}`
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	t.Setenv("PATH", fakeBinDir(t, "gh", "npx"))

	s := NewService(home, "")
	res, err := s.Discover("")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Global.Plugins) != 1 {
		t.Fatalf("expected 1 plugin, got %d", len(res.Global.Plugins))
	}
	p := res.Global.Plugins[0]
	if p.Requires == nil || !reflect.DeepEqual(p.Requires.Services, []string{"jira"}) {
		t.Fatalf("requires mismatch: %+v", p.Requires)
	}
	if p.Preflight == nil {
		t.Fatal("expected preflight")
	}
	if p.Preflight.Ready {
		t.Errorf("expected Ready=false (MISSING_KEY unset), got %+v", p.Preflight)
	}
	byName := map[string]EnvCheck{}
	for _, c := range p.Preflight.Env {
		byName[c.Name] = c
	}
	if c := byName["JIRA_TOKEN"]; !c.Satisfied || c.Source != "claude-settings" {
		t.Errorf("JIRA_TOKEN: %+v", c)
	}
	if c := byName["MISSING_KEY"]; c.Satisfied || !c.Declared {
		t.Errorf("MISSING_KEY: %+v", c)
	}
	if c, ok := byName["SCANNED_ONLY"]; !ok || c.Declared {
		t.Errorf("SCANNED_ONLY should surface as undeclared: %+v", c)
	}
	var npx BinCheck
	for _, c := range p.Preflight.Bins {
		if c.Name == "npx" {
			npx = c
		}
	}
	if !npx.Found || npx.Declared {
		t.Errorf("npx should be detected from .mcp.json and found: %+v", npx)
	}
}
