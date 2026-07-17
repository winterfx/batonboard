package agentkind

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

const (
	userConfigTOML = `# my personal codex config
model = "gpt-5"

[mcp_servers.user_thing]
command = "user-mcp"
args = ["--flag"]
`
)

// TestWriteManagedCodexMCP_PreservesUserContent asserts the managed block is
// appended without disturbing pre-existing user content, and that both survive
// round-trip.
func TestWriteManagedCodexMCP_PreservesUserContent(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.toml")
	if err := os.WriteFile(cfgPath, []byte(userConfigTOML), 0o644); err != nil {
		t.Fatal(err)
	}

	entry := codexMCPEntry{
		Addr: "127.0.0.1:5000",
	}
	if err := writeManagedCodexMCP(home, entry); err != nil {
		t.Fatalf("writeManagedCodexMCP: %v", err)
	}

	got, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	s := string(got)

	// User content preserved verbatim.
	if !strings.Contains(s, "[mcp_servers.user_thing]") {
		t.Errorf("user server section lost:\n%s", s)
	}
	if !strings.Contains(s, `model = "gpt-5"`) {
		t.Errorf("user top-level key lost:\n%s", s)
	}
	// Managed block points directly at the HTTP endpoint and names the bearer
	// token environment variable without persisting its value.
	if !strings.Contains(s, managedBeginMarker) || !strings.Contains(s, managedEndMarker) {
		t.Errorf("managed markers missing:\n%s", s)
	}
	if !strings.Contains(s, "[mcp_servers.batonboard_team]") {
		t.Errorf("managed table name missing:\n%s", s)
	}
	if !strings.Contains(s, `url = "http://127.0.0.1:5000/mcp"`) {
		t.Errorf("managed URL missing:\n%s", s)
	}
	if !strings.Contains(s, `bearer_token_env_var = "OPEN_TICKETS_TEAM_MCP_TOKEN"`) {
		t.Errorf("managed bearer env name missing:\n%s", s)
	}
	if strings.Contains(s, "tok-abc") {
		t.Errorf("token value leaked to disk:\n%s", s)
	}
}

// TestWriteManagedCodexMCP_Mode0600 asserts the managed config file ends up
// 0600 regardless of the incoming file's mode.
func TestWriteManagedCodexMCP_Mode0600(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix file modes only")
	}
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.toml")
	if err := os.WriteFile(cfgPath, []byte(userConfigTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeManagedCodexMCP(home, codexMCPEntry{Addr: "a"}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("config.toml mode = %o, want 600", perm)
	}
}

// TestWriteManagedCodexMCP_Idempotent asserts a second write leaves exactly
// one managed block carrying the new endpoint.
func TestWriteManagedCodexMCP_Idempotent(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.toml")
	if err := os.WriteFile(cfgPath, []byte(userConfigTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeManagedCodexMCP(home, codexMCPEntry{Addr: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := writeManagedCodexMCP(home, codexMCPEntry{Addr: "b"}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(cfgPath)
	s := string(got)

	if n := strings.Count(s, managedBeginMarker); n != 1 {
		t.Errorf("begin marker count = %d, want 1:\n%s", n, s)
	}
	if n := strings.Count(s, managedEndMarker); n != 1 {
		t.Errorf("end marker count = %d, want 1:\n%s", n, s)
	}
	if strings.Contains(s, "http://a/mcp") {
		t.Errorf("stale endpoint still present:\n%s", s)
	}
	if !strings.Contains(s, "http://b/mcp") {
		t.Errorf("new endpoint missing:\n%s", s)
	}
	// User content still intact after two writes.
	if !strings.Contains(s, "[mcp_servers.user_thing]") {
		t.Errorf("user content lost after re-write:\n%s", s)
	}
}

// TestStripManagedCodexMCP_RestoresOriginal asserts strip removes the managed
// block and returns the file byte-identical to its pre-managed content.
func TestStripManagedCodexMCP_RestoresOriginal(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.toml")
	original := []byte(userConfigTOML)
	if err := os.WriteFile(cfgPath, original, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeManagedCodexMCP(home, codexMCPEntry{Addr: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := stripManagedCodexMCP(home); err != nil {
		t.Fatalf("stripManagedCodexMCP: %v", err)
	}
	got, _ := os.ReadFile(cfgPath)
	if string(got) != string(original) {
		t.Errorf("strip did not restore original bytes.\n got: %q\nwant: %q", got, original)
	}
}

// TestStripManagedCodexMCP_NoFile asserts stripping when no config.toml exists
// is a no-op success (nothing to strip).
func TestStripManagedCodexMCP_NoFile(t *testing.T) {
	home := t.TempDir()
	if err := stripManagedCodexMCP(home); err != nil {
		t.Errorf("strip on missing file should be a no-op, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "config.toml")); !os.IsNotExist(err) {
		t.Errorf("strip on missing file must not create it")
	}
}

// TestStripManagedCodexMCP_NoManagedBlock asserts stripping a user-only file
// leaves it byte-identical (no stray whitespace edits).
func TestStripManagedCodexMCP_NoManagedBlock(t *testing.T) {
	home := t.TempDir()
	cfgPath := filepath.Join(home, "config.toml")
	original := []byte(userConfigTOML)
	if err := os.WriteFile(cfgPath, original, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := stripManagedCodexMCP(home); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(cfgPath)
	if string(got) != string(original) {
		t.Errorf("strip mutated a file with no managed block:\n got: %q\nwant: %q", got, original)
	}
}

// TestWriteManagedCodexMCP_CreatesFileAndDir asserts writing when neither the
// CODEX_HOME dir nor config.toml exist creates both (fresh install).
func TestWriteManagedCodexMCP_CreatesFileAndDir(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "nested", "codex") // does not exist yet
	if err := writeManagedCodexMCP(home, codexMCPEntry{Addr: "a"}); err != nil {
		t.Fatalf("writeManagedCodexMCP on fresh home: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(home, "config.toml"))
	if err != nil {
		t.Fatalf("config.toml not created: %v", err)
	}
	if !strings.Contains(string(got), "[mcp_servers.batonboard_team]") {
		t.Errorf("managed table missing in fresh file:\n%s", got)
	}
}

// TestWriteStripRoundTrip_Variants asserts write→strip restores the exact
// original bytes across tricky inputs: no trailing newline, trailing blank
// lines, empty file, and CRLF line endings.
func TestWriteStripRoundTrip_Variants(t *testing.T) {
	cases := map[string]string{
		"no-trailing-newline": "model = \"x\"\n[mcp_servers.a]\ncommand = \"c\"",
		"trailing-blank-line": "model = \"x\"\n\n",
		"empty":               "",
		"crlf":                "model = \"x\"\r\n[mcp_servers.a]\r\ncommand = \"c\"\r\n",
		"only-newline":        "\n",
	}
	for name, original := range cases {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			cfgPath := filepath.Join(home, "config.toml")
			if err := os.WriteFile(cfgPath, []byte(original), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := writeManagedCodexMCP(home, codexMCPEntry{Addr: "a"}); err != nil {
				t.Fatal(err)
			}
			// The block and user content must both be present after write.
			afterWrite, _ := os.ReadFile(cfgPath)
			if !strings.Contains(string(afterWrite), "[mcp_servers.batonboard_team]") {
				t.Fatalf("managed table missing after write:\n%q", afterWrite)
			}
			if err := stripManagedCodexMCP(home); err != nil {
				t.Fatal(err)
			}
			got, _ := os.ReadFile(cfgPath)
			if string(got) != original {
				t.Errorf("round-trip mismatch.\n got: %q\nwant: %q", got, original)
			}
		})
	}
}

// TestResolveCodexHome asserts CODEX_HOME wins over the default and the default
// is ~/.codex when unset.
func TestResolveCodexHome(t *testing.T) {
	t.Setenv("CODEX_HOME", "/custom/codex")
	if got := resolveCodexHome(); got != "/custom/codex" {
		t.Errorf("resolveCodexHome with env = %q, want /custom/codex", got)
	}

	t.Setenv("CODEX_HOME", "")
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	want := filepath.Join(home, ".codex")
	if got := resolveCodexHome(); got != want {
		t.Errorf("resolveCodexHome default = %q, want %q", got, want)
	}
}

func TestRenderManagedBlockWithGates(t *testing.T) {
	got := renderManagedBlock(codexManagedConfig{
		MCP: &codexMCPEntry{Addr: "127.0.0.1:1"},
		PluginGates: map[string]bool{
			"beta@m":  false,
			"alpha@m": true,
		},
	})
	wantOrder := strings.Index(got, `[plugins."alpha@m"]`)
	wantOrder2 := strings.Index(got, `[plugins."beta@m"]`)
	if wantOrder == -1 || wantOrder2 == -1 || wantOrder > wantOrder2 {
		t.Fatalf("gates missing or unsorted:\n%s", got)
	}
	if !strings.Contains(got, "[plugins.\"alpha@m\"]\nenabled = true") ||
		!strings.Contains(got, "[plugins.\"beta@m\"]\nenabled = false") {
		t.Fatalf("gate values wrong:\n%s", got)
	}
	if !strings.Contains(got, "[mcp_servers.batonboard_team]") {
		t.Fatalf("mcp table lost:\n%s", got)
	}
}

func TestRenderManagedBlockGatesOnly(t *testing.T) {
	got := renderManagedBlock(codexManagedConfig{PluginGates: map[string]bool{"a@m": true}})
	if strings.Contains(got, "mcp_servers") {
		t.Fatalf("unexpected mcp table:\n%s", got)
	}
	if !strings.Contains(got, `[plugins."a@m"]`) {
		t.Fatalf("gate missing:\n%s", got)
	}
}

func TestNormalizeCodexPluginTables(t *testing.T) {
	home := t.TempDir()
	cfg := `model = "gpt-5.5"

[plugins."x@m"]
enabled = true

[model_providers.trend]
name = "trend"

[plugins."y@m"]
enabled = true
` + managedSeparator + renderManagedBlock(codexManagedConfig{PluginGates: map[string]bool{"x@m": true}})
	if err := os.WriteFile(filepath.Join(home, codexConfigFile), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := normalizeCodexPluginTables(home); err != nil {
		t.Fatal(err)
	}
	out, _ := os.ReadFile(filepath.Join(home, codexConfigFile))
	s := string(out)
	base := s[:strings.Index(s, managedBeginMarker)]
	if strings.Contains(base, `[plugins.`) {
		t.Fatalf("plugin tables must be gone from the base portion:\n%s", base)
	}
	if !strings.Contains(base, "[model_providers.trend]") || !strings.Contains(base, `model = "gpt-5.5"`) {
		t.Fatalf("non-plugin content lost:\n%s", base)
	}
	if !strings.Contains(s, `[plugins."x@m"]`) {
		t.Fatalf("managed-block gates must survive:\n%s", s)
	}
}

func TestSeedCodexProviderConfig(t *testing.T) {
	home := t.TempDir()
	real := filepath.Join(home, "real-config.toml")
	if err := os.WriteFile(real, []byte(`model = "gpt-5.5"
model_provider = "trend"
personality = "pragmatic"
notify = ["x"]

[model_providers.trend]
name = "trend"
base_url = "https://api.example/v1"
env_key = "RDSEC_API_TOKEN"

[projects."/Users/x"]
trust_level = "trusted"
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := seedCodexProviderConfig(home, real); err != nil {
		t.Fatal(err)
	}
	out, _ := os.ReadFile(filepath.Join(home, codexConfigFile))
	s := string(out)
	for _, want := range []string{`model = "gpt-5.5"`, `model_provider = "trend"`, "[model_providers.trend]", `env_key = "RDSEC_API_TOKEN"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in seed:\n%s", want, s)
		}
	}
	for _, absent := range []string{"personality", "notify", "projects."} {
		if strings.Contains(s, absent) {
			t.Fatalf("%q must not be seeded:\n%s", absent, s)
		}
	}
	// Re-seed after the real config changes: seeded section replaced, not duplicated.
	if err := os.WriteFile(real, []byte("model = \"gpt-6\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := seedCodexProviderConfig(home, real); err != nil {
		t.Fatal(err)
	}
	out2, _ := os.ReadFile(filepath.Join(home, codexConfigFile))
	if strings.Contains(string(out2), "gpt-5.5") || !strings.Contains(string(out2), "gpt-6") {
		t.Fatalf("re-seed must replace:\n%s", out2)
	}
}

func TestCodexHomeLockSameMutex(t *testing.T) {
	h1a := CodexHomeLock("/h1")
	h1b := CodexHomeLock("/h1")
	if h1a != h1b {
		t.Fatal("same home must return the same mutex")
	}
	if h1a == CodexHomeLock("/h2") {
		t.Fatal("different homes must not share a mutex")
	}
}

func TestExtractProviderSectionsIgnoresNestedModelKeys(t *testing.T) {
	seed := extractProviderSections([]byte(`model = "top"

[tui]
model = "nested-must-not-leak"

[model_providers.trend]
name = "trend"

[history]
model_reasoning_effort = "high"
`))
	s := string(seed)
	if !strings.Contains(s, `model = "top"`) {
		t.Fatalf("top-level model missing:\n%s", s)
	}
	if strings.Contains(s, "nested-must-not-leak") || strings.Contains(s, "[tui]") || strings.Contains(s, "[history]") {
		t.Fatalf("nested keys/tables leaked:\n%s", s)
	}
	if c := strings.Count(s, "model ="); c != 1 {
		t.Fatalf("want exactly one top-level model key, got %d:\n%s", c, s)
	}
}

func TestSeedCodexProviderConfigIdempotentBytes(t *testing.T) {
	home := t.TempDir()
	real := filepath.Join(home, "real.toml")
	if err := os.WriteFile(real, []byte(`model = "m"`), 0o600); err != nil { // note: no trailing newline
		t.Fatal(err)
	}
	// base config without trailing newline
	if err := os.WriteFile(filepath.Join(home, codexConfigFile), []byte(`extra = 1`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := seedCodexProviderConfig(home, real); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(filepath.Join(home, codexConfigFile))
	if err := seedCodexProviderConfig(home, real); err != nil {
		t.Fatal(err)
	}
	second, _ := os.ReadFile(filepath.Join(home, codexConfigFile))
	if string(first) != string(second) {
		t.Fatalf("seed not byte-stable:\nfirst:\n%q\nsecond:\n%q", first, second)
	}
	if err := seedCodexProviderConfig(home, real); err != nil {
		t.Fatal(err)
	}
	third, _ := os.ReadFile(filepath.Join(home, codexConfigFile))
	if string(second) != string(third) {
		t.Fatalf("third application drifted:\n%q vs %q", second, third)
	}
}

func TestSeedInsertsBeforeExistingTables(t *testing.T) {
	home := t.TempDir()
	real := filepath.Join(home, "real.toml")
	if err := os.WriteFile(real, []byte("model = \"gpt-seed\"\n\n[model_providers.trend]\nname = \"trend\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// pocket base already has a table section (as codex plugin marketplace add leaves behind)
	if err := os.WriteFile(filepath.Join(home, codexConfigFile),
		[]byte("[marketplaces.m]\nsource = \"/x\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := seedCodexProviderConfig(home, real); err != nil {
		t.Fatal(err)
	}
	out, _ := os.ReadFile(filepath.Join(home, codexConfigFile))
	s := string(out)
	iModel := strings.Index(s, `model = "gpt-seed"`)
	iTable := strings.Index(s, "[marketplaces.m]")
	if iModel == -1 || iTable == -1 || iModel > iTable {
		t.Fatalf("top-level seed keys must precede any table section:\n%s", s)
	}
	// idempotent under the new placement too
	if err := seedCodexProviderConfig(home, real); err != nil {
		t.Fatal(err)
	}
	out2, _ := os.ReadFile(filepath.Join(home, codexConfigFile))
	if string(out) != string(out2) {
		t.Fatalf("re-seed drifted:\n%q\nvs\n%q", out, out2)
	}
}

func TestExtractProviderSectionsTopLevelKeysFirst(t *testing.T) {
	seed := extractProviderSections([]byte("[model_providers.trend]\nname = \"t\"\n\nmodel = \"m\"\n"))
	s := string(seed)
	// In TOML, "model = \"m\"" appearing after "[model_providers.trend]" belongs to
	// that table — it is NOT a top-level key. extractProviderSections tracks table
	// state via inProvider/inOtherTable and only emits top-level model keys when
	// outside any table header. So "model = \"m\"" here is inside model_providers and
	// should be collected as part of that table (inProvider=true), NOT as a top-level key.
	// The seed must contain the table header.
	if !strings.Contains(s, "[model_providers.trend]") {
		t.Fatalf("table missing:\n%s", s)
	}
	// If "model = \"m\"" is emitted, it must come AFTER the table header (it's a
	// field of the table, not a top-level key), so it must not appear before the table.
	if strings.Contains(s, "model = \"m\"") && strings.Index(s, "model = \"m\"") < strings.Index(s, "[model_providers.trend]") {
		t.Fatalf("nested key emitted as top-level:\n%s", s)
	}
}

func TestCodexHomeActive(t *testing.T) {
	home := t.TempDir()
	if CodexHomeActive(home) {
		t.Fatal("fresh home must be inactive")
	}
	lock, wrote, err := codexHomes.beginRun(home, &codexManagedConfig{PluginGates: map[string]bool{"a@m": true}}, "")
	if err != nil {
		t.Fatal(err)
	}
	lock.Unlock()
	if !CodexHomeActive(home) {
		t.Fatal("home with an open run must be active")
	}
	if err := codexHomes.endRun(home, wrote); err != nil {
		t.Fatal(err)
	}
	if CodexHomeActive(home) {
		t.Fatal("home must be inactive after last endRun")
	}
}

func TestSeedCannotClobberConcurrentManagedBlock(t *testing.T) {
	// This test verifies that seedCodexProviderConfig (called inside beginRun
	// when seedFrom is non-empty) cannot clobber a concurrent run's gate block.
	// Without the fix the seed runs outside the lock and can write back a stale
	// managed section, erasing a concurrent run's gate entry.
	//
	// Because the per-home lock serialises the two goroutines, the test exercises
	// the "last writer wins" ordering: whichever beginRun runs second must not
	// destroy the first run's gate entries. The key invariant is that the gated
	// run's block must be present in the file after BOTH runs have completed their
	// write→spawn window (both locks released), because the seed runs after
	// writeManagedCodexBlock inside the same lock.
	const N = 200
	for i := range N {
		home := t.TempDir()

		// Write a real-config fixture so the seed has actual content to inject.
		realCfg := filepath.Join(home, "real.toml")
		if err := os.WriteFile(realCfg, []byte("model = \"gpt-seed\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		c := newCodexHomeCoordinator()
		gate := map[string]bool{"k@m": true}
		cfgWithGates := &codexManagedConfig{PluginGates: gate}

		type result struct {
			lock  *sync.Mutex
			wrote bool
			err   error
		}

		// goroutine 1: beginRun with gates AND seed (same fixture as goroutine 2).
		// This races the seed RMW against the gate block write.
		ch1 := make(chan result, 1)
		go func() {
			lock, wrote, err := c.beginRun(home, cfgWithGates, realCfg)
			ch1 <- result{lock, wrote, err}
		}()

		// goroutine 2: beginRun with nil cfg but with seed path.
		ch2 := make(chan result, 1)
		go func() {
			lock, wrote, err := c.beginRun(home, nil, realCfg)
			ch2 <- result{lock, wrote, err}
		}()

		// Collect results in arrival order (either goroutine may win the lock
		// first) and release each spawn window immediately so the other goroutine
		// can proceed — holding both locks simultaneously would deadlock.
		var r1, r2 result
		for range 2 {
			select {
			case r := <-ch1:
				r1 = r
				r1.lock.Unlock()
			case r := <-ch2:
				r2 = r
				r2.lock.Unlock()
			}
		}

		if r1.err != nil {
			t.Fatalf("iter %d: beginRun gates: %v", i, r1.err)
		}
		if r2.err != nil {
			t.Fatalf("iter %d: beginRun seed: %v", i, r2.err)
		}

		// If the gated run wrote the block it must still be present — the seed
		// (which runs inside the lock, after any managed block write) must not
		// have clobbered it.
		if r1.wrote && !blockPresent(t, home) {
			t.Fatalf("iter %d: gate block was clobbered by concurrent seed", i)
		}

		// Check that BOTH the plugin gate AND the seeded provider line survive.
		// Since both goroutines race with seedFrom=realCfg, this verifies that the
		// seed RMW during the gate write cannot clobber the gate entry.
		if r1.wrote {
			data, err := os.ReadFile(filepath.Join(home, codexConfigFile))
			if err != nil {
				t.Fatalf("iter %d: read config.toml: %v", i, err)
			}
			s := string(data)
			if !strings.Contains(s, `"k@m"`) {
				t.Fatalf("iter %d: gate table clobbered:\n%s", i, s)
			}
			if !strings.Contains(s, `model = "gpt-seed"`) {
				t.Fatalf("iter %d: seeded provider line missing:\n%s", i, s)
			}
		}

		// Clean up.
		if err := c.endRun(home, r1.wrote); err != nil {
			t.Fatalf("iter %d: endRun 1: %v", i, err)
		}
		if err := c.endRun(home, r2.wrote); err != nil {
			t.Fatalf("iter %d: endRun 2: %v", i, err)
		}
	}
}
