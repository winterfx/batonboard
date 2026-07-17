package capabilities

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeFakeClaude installs an executable stub at <dir>/claude that appends each
// invocation's first three args to <dir>/calls.log (one per line) and emits the
// canned stdout the test wants for `plugin list --json`. Per-subcommand exit
// codes are controlled via the fail* flags so tests can simulate a failing
// `marketplace update` while letting `plugin list` succeed. Returns the binary
// path and the calls.log path.
func writeFakeClaude(t *testing.T, listJSON string, failMarketplaceUpdate bool) (string, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	callsLog := filepath.Join(dir, "calls.log")
	mpExit := 0
	if failMarketplaceUpdate {
		mpExit = 7
	}
	// $1=plugin, $2=subcommand ("list"|"update"|"marketplace"), $3=arg
	script := "#!/usr/bin/env bash\n" +
		"echo \"$1 $2 $3\" >> " + callsLog + "\n" +
		"if [ \"$2\" = \"marketplace\" ] && [ \"$3\" = \"update\" ]; then\n" +
		"  echo 'marketplace update output'\n" +
		"  exit " + itoa(mpExit) + "\n" +
		"fi\n" +
		"if [ \"$2\" = \"list\" ]; then\n" +
		"  cat <<'JSON'\n" + listJSON + "\nJSON\n" +
		"  exit 0\n" +
		"fi\n" +
		"exit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, callsLog
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	return string(rune('0' + n))
}

func readCalls(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

func TestDiscoverEmpty(t *testing.T) {
	home := t.TempDir()
	s := NewService(home, "")
	res, err := s.Discover("")
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if res.Global.Plugins == nil || res.Global.Skills == nil || res.Global.MCPs == nil {
		t.Errorf("empty scope should have non-nil slices, got %+v", res.Global)
	}
	if len(res.Global.Plugins) != 0 || len(res.Global.Skills) != 0 {
		t.Errorf("expected empty discovery, got %+v", res.Global)
	}
}

func TestDiscoverGlobalSkill(t *testing.T) {
	home := t.TempDir()
	skillsDir := filepath.Join(home, ".claude", "skills", "my-skill")
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: my-skill\ndescription: \"helps with X\"\n---\n\nbody"
	if err := os.WriteFile(filepath.Join(skillsDir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	s := NewService(home, "")
	res, err := s.Discover("")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Global.Skills) != 1 {
		t.Fatalf("expected 1 skill, got %d", len(res.Global.Skills))
	}
	got := res.Global.Skills[0]
	if got.Name != "my-skill" || got.Description != "helps with X" {
		t.Errorf("skill mismatch: %+v", got)
	}
}

func TestDiscoverGlobalPluginWithSkill(t *testing.T) {
	home := t.TempDir()
	installPath := filepath.Join(home, ".claude", "plugins", "cache", "foo")
	if err := os.MkdirAll(filepath.Join(installPath, "skills", "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(installPath, "skills", "alpha", "SKILL.md"),
		[]byte("---\nname: alpha\ndescription: alpha doc\n---\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	pluginsFile := filepath.Join(home, ".claude", "plugins", "installed_plugins.json")
	if err := os.MkdirAll(filepath.Dir(pluginsFile), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{
		"plugins": {
			"foo@1.0": [{"scope":"user","installPath":"` + installPath + `","version":"1.0"}]
		}
	}`
	if err := os.WriteFile(pluginsFile, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	s := NewService(home, "")
	res, err := s.Discover("")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Global.Plugins) != 1 {
		t.Fatalf("expected 1 plugin, got %d", len(res.Global.Plugins))
	}
	p := res.Global.Plugins[0]
	if p.Name != "foo" {
		t.Errorf("expected name 'foo', got %q", p.Name)
	}
	if p.SkillCount != 1 || len(p.Skills) != 1 || p.Skills[0].Name != "alpha" {
		t.Errorf("plugin skill mismatch: %+v", p)
	}
}

func TestParseFrontmatter(t *testing.T) {
	cases := []struct {
		body string
		key  string
		want string
	}{
		{"---\nname: foo\n---", "name", "foo"},
		{"---\nname: \"quoted\"\n---", "name", "quoted"},
		{"---\ndescription: 'single quoted'\n---", "description", "single quoted"},
		{"no frontmatter", "name", ""},
	}
	for _, tc := range cases {
		got := parseFrontmatter(tc.body)[tc.key]
		if got != tc.want {
			t.Errorf("parse(%q)[%q] = %q, want %q", tc.body, tc.key, got, tc.want)
		}
	}
}

func TestInstallInvalidScope(t *testing.T) {
	s := NewService(t.TempDir(), "/bin/true")
	_, err := s.InstallMarketplacePlugin(context.Background(), "p", "bogus", "", "")
	if err == nil {
		t.Fatal("expected invalid scope error")
	}
}

func TestInstallProjectRequiresWorkspace(t *testing.T) {
	s := NewService(t.TempDir(), "/bin/true")
	_, err := s.InstallMarketplacePlugin(context.Background(), "p", "project", "", "")
	if err == nil {
		t.Fatal("expected workspace-required error")
	}
}

// The crux of the fix: `marketplace update <name>` must run BEFORE `plugin list`,
// otherwise plugin update resolves versions from a stale marketplace clone.
func TestUpdatePluginsRefreshesMarketplaceFirst(t *testing.T) {
	listJSON := `[{"id":"vosg-workflow@yuhang"},{"id":"other@elsewhere"}]`
	bin, callsLog := writeFakeClaude(t, listJSON, false)
	s := NewService(t.TempDir(), bin)

	res := s.UpdatePluginsFromMarketplace(context.Background(), "yuhang")

	calls := readCalls(t, callsLog)
	if len(calls) == 0 {
		t.Fatal("expected claude to be invoked")
	}
	if calls[0] != "plugin marketplace update" {
		t.Errorf("first call must be marketplace update, got %q (all: %v)", calls[0], calls)
	}
	// Order: marketplace update precedes plugin list.
	mpIdx, listIdx := -1, -1
	for i, c := range calls {
		if c == "plugin marketplace update" {
			mpIdx = i
		}
		if c == "plugin list --json" {
			listIdx = i
		}
	}
	if mpIdx == -1 || listIdx == -1 || mpIdx > listIdx {
		t.Errorf("marketplace update (%d) must precede plugin list (%d): %v", mpIdx, listIdx, calls)
	}
	// Only the matching plugin gets updated.
	if len(res.Updated) != 1 || res.Updated[0] != "vosg-workflow@yuhang" {
		t.Errorf("expected only vosg-workflow@yuhang updated, got %+v", res.Updated)
	}
	if len(res.Errors) != 0 {
		t.Errorf("expected no errors, got %v", res.Errors)
	}
}

// A failing `marketplace update` is non-fatal: it is recorded but plugin
// list/update still run.
func TestUpdatePluginsRefreshFailureNonFatal(t *testing.T) {
	listJSON := `[{"id":"vosg-workflow@yuhang"}]`
	bin, callsLog := writeFakeClaude(t, listJSON, true)
	s := NewService(t.TempDir(), bin)

	res := s.UpdatePluginsFromMarketplace(context.Background(), "yuhang")

	calls := readCalls(t, callsLog)
	sawList := false
	for _, c := range calls {
		if c == "plugin list --json" {
			sawList = true
		}
	}
	if !sawList {
		t.Errorf("plugin list must still run after marketplace update failure: %v", calls)
	}
	foundRefreshErr := false
	for _, e := range res.Errors {
		if strings.Contains(e, "marketplace update yuhang") {
			foundRefreshErr = true
		}
	}
	if !foundRefreshErr {
		t.Errorf("expected recorded marketplace update error, got %v", res.Errors)
	}
	// The plugin still updated despite the refresh failure.
	if len(res.Updated) != 1 || res.Updated[0] != "vosg-workflow@yuhang" {
		t.Errorf("expected plugin still updated, got %+v", res.Updated)
	}
}

// No installed plugin matches the marketplace: still returns (carrying any
// refresh error), does not crash.
func TestUpdatePluginsNoMatch(t *testing.T) {
	listJSON := `[{"id":"unrelated@other"}]`
	bin, _ := writeFakeClaude(t, listJSON, false)
	s := NewService(t.TempDir(), bin)

	res := s.UpdatePluginsFromMarketplace(context.Background(), "yuhang")
	if len(res.Updated) != 0 {
		t.Errorf("expected nothing updated, got %+v", res.Updated)
	}
	if len(res.Errors) != 0 {
		t.Errorf("expected no errors on clean no-match, got %v", res.Errors)
	}
}

func TestUninstallProjectPlugins(t *testing.T) {
	home := t.TempDir()
	ws := filepath.Join(home, "agents", "myagent")
	other := filepath.Join(home, "agents", "elsewhere")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}

	// Fake claude logs the full arg vector + cwd, one line per call.
	bin := filepath.Join(home, "claude")
	callsLog := filepath.Join(home, "calls.log")
	script := "#!/usr/bin/env bash\necho \"PWD=$PWD ARGS=$*\" >> " + callsLog + "\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	pluginsFile := filepath.Join(home, ".claude", "plugins", "installed_plugins.json")
	if err := os.MkdirAll(filepath.Dir(pluginsFile), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{
		"version": 2,
		"plugins": {
			"p1@m": [{"scope":"project","projectPath":"` + ws + `","installPath":"/x","version":"1"}],
			"p2@m": [{"scope":"project","projectPath":"` + other + `","installPath":"/y","version":"1"}],
			"p3@m": [{"scope":"user","installPath":"/z","version":"1"}]
		}
	}`
	if err := os.WriteFile(pluginsFile, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	s := NewService(home, bin)
	res := s.UninstallProjectPlugins(context.Background(), ws)
	if len(res.Errors) != 0 {
		t.Fatalf("unexpected errors: %v", res.Errors)
	}
	if len(res.Removed) != 1 || res.Removed[0] != "p1@m" {
		t.Fatalf("expected Removed=[p1@m], got %v", res.Removed)
	}

	calls := readCalls(t, callsLog)
	if len(calls) != 1 {
		t.Fatalf("expected exactly 1 uninstall shell-out, got %d: %v", len(calls), calls)
	}
	if !strings.Contains(calls[0], "ARGS=plugin uninstall p1@m --scope project -y") {
		t.Errorf("wrong uninstall args: %q", calls[0])
	}
	if !strings.Contains(calls[0], "PWD="+ws) {
		t.Errorf("uninstall did not run from workspace cwd: %q", calls[0])
	}
}

func TestUninstallProjectPluginsNone(t *testing.T) {
	home := t.TempDir()
	s := NewService(home, "/bin/false") // must not be invoked

	// Missing installed_plugins.json => empty, no error, no shell-out.
	if r := s.UninstallProjectPlugins(context.Background(), filepath.Join(home, "x")); len(r.Removed) != 0 || len(r.Errors) != 0 {
		t.Errorf("missing file should be empty, got %+v", r)
	}
}

func TestWithConfigDirRedirectsShellOuts(t *testing.T) {
	home := t.TempDir()
	pocket := filepath.Join(home, "pocket")
	if err := os.MkdirAll(pocket, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(home, "claude")
	callsLog := filepath.Join(home, "calls.log")
	script := "#!/usr/bin/env bash\necho \"CFG=$CLAUDE_CONFIG_DIR ARGS=$*\" >> " + callsLog + "\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	s := NewService(home, bin).WithConfigDir(pocket)
	_ = s.preregisterMarketplace(context.Background(), "https://example.com/m.git")

	calls := readCalls(t, callsLog)
	if len(calls) != 1 {
		t.Fatalf("expected 1 shell-out, got %d: %v", len(calls), calls)
	}
	if !strings.Contains(calls[0], "CFG="+pocket) {
		t.Errorf("shell-out missing CLAUDE_CONFIG_DIR=%s: %q", pocket, calls[0])
	}
}

func TestWithConfigDirRedirectsDiscovery(t *testing.T) {
	home := t.TempDir()
	pocket := filepath.Join(home, "pocket")
	// Ledger lives in the POCKET, not home/.claude.
	if err := os.MkdirAll(filepath.Join(pocket, "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pocket, "plugins", "installed_plugins.json"),
		[]byte(`{"plugins":{"p@m":[{"scope":"user","installPath":"/p","version":"1"}]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pocket, "settings.json"),
		[]byte(`{"enabledPlugins":{"p@m":true}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	s := NewService(home, "/bin/false").WithConfigDir(pocket)
	res, err := s.Discover("")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Global.Plugins) != 1 || res.Global.Plugins[0].Key != "p@m" {
		t.Fatalf("discovery should read the pocket ledger, got %+v", res.Global.Plugins)
	}
}
