package agentkind

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Codex reads MCP servers from $CODEX_HOME/config.toml (default ~/.codex).
// Rather than own the whole file, batonboard writes a single delimited
// "managed block" that it can rewrite or remove without touching the user's
// own configuration. This mirrors how tools like ssh-keygen manage authorized
// hosts: everything between the markers is ours, everything outside is theirs.

const (
	// managedBeginMarker / managedEndMarker delimit the batonboard-owned block
	// in config.toml. They must match byte-for-byte across write and strip so a
	// prior block is always found and replaced (idempotent rewrite). The em dash
	// is intentional and fixed — do not "fix" it to a hyphen.
	managedBeginMarker = "# >>> batonboard managed — do not edit"
	managedEndMarker   = "# <<< batonboard managed"

	// codexConfigFile is the file within CODEX_HOME that codex reads MCP servers
	// from.
	codexConfigFile = "config.toml"

	// codexMCPTable is the TOML table name for our injected server. Codex keys
	// MCP servers by the segment after "mcp_servers.".
	codexMCPTable = "batonboard_team"

	// envTeamMCPToken holds the per-turn bearer token in the Codex child
	// environment. config.toml contains only the variable name, not its value.
	envTeamMCPToken = "OPEN_TICKETS_TEAM_MCP_TOKEN"

	// providerSeedBegin / providerSeedEnd delimit the provider/model seed section
	// in the pocket config.toml, placed before the managed block.
	providerSeedBegin = "# >>> batonboard provider seed — do not edit"
	providerSeedEnd   = "# <<< batonboard provider seed"
)

// codexHomeCoordinator serialises managed-block mutations for a single
// CODEX_HOME shared by concurrent codex runs. config.toml is a process-global
// file, so without coordination three races bite (all around the write→spawn
// window; codex reads config.toml exactly once at startup, so only that window
// matters):
//
//   - run B's write replaces run A's token before A spawns → A's team-tool
//     calls authenticate as B (identity misattribution);
//   - a nil-TeamMCP run's stale-strip deletes a concurrent run's live block;
//   - A's deferred post-run strip deletes B's block before B spawns.
//
// The fix is a per-home mutex plus an active-run refcount:
//   - beginRun holds the mutex across the whole write→cmd.Start() window (the
//     caller keeps it locked until spawn returns) so no other run can mutate the
//     file while codex is reading it, and bumps the refcount;
//   - the stale-strip for a nil-TeamMCP run runs only when the refcount was
//     zero (no live block to protect);
//   - endRun decrements and strips only when the count reaches zero, so the
//     last run out cleans up and no in-flight run's block is ever removed.
type codexHomeCoordinator struct {
	mu     sync.Mutex             // guards active
	active map[string]int         // codexHome → in-flight run count
	locks  map[string]*sync.Mutex // codexHome → write→spawn serialisation lock
}

func newCodexHomeCoordinator() *codexHomeCoordinator {
	return &codexHomeCoordinator{
		active: map[string]int{},
		locks:  map[string]*sync.Mutex{},
	}
}

// codexHomes is the process-wide coordinator. All codex runs share it so runs
// pointed at the same CODEX_HOME serialise their config.toml mutations.
var codexHomes = newCodexHomeCoordinator()

// homeLock returns the per-home serialisation mutex, creating it on first use.
func (c *codexHomeCoordinator) homeLock(codexHome string) *sync.Mutex {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.locks[codexHome]
	if !ok {
		m = &sync.Mutex{}
		c.locks[codexHome] = m
	}
	return m
}

// CodexHomeLock returns the per-home mutex the run coordinator uses for the
// write→spawn window. Package-manager operations (codex plugin add — it
// rewrites config.toml itself) must hold the SAME lock so an install can
// never interleave with another run's gate-table write→spawn window.
func CodexHomeLock(codexHome string) *sync.Mutex {
	return codexHomes.homeLock(codexHome)
}

// CodexHomeActive reports whether any run currently holds an open
// beginRun→endRun window on the given home. Plugin GC uses it as a skip
// guard: removing a plugin rewrites config.toml AND deletes cache dirs a
// concurrently-spawning run may be gating on, so GC must not run while
// true (callers re-try on their next trigger instead of blocking).
func CodexHomeActive(codexHome string) bool {
	codexHomes.mu.Lock()
	defer codexHomes.mu.Unlock()
	return codexHomes.active[codexHome] > 0
}

// codexManagedConfig is everything the daemon injects into the pocket
// config.toml for one spawn: the team-MCP loopback entry (chat/delegate
// only) and the per-agent plugin gate table. Gates list EVERY installed
// plugin: the agent's capabilities as true, all others as explicit false —
// codex enables plugins globally on install (design F5), so omission would
// leak other agents' plugins into this session.
type codexManagedConfig struct {
	MCP         *codexMCPEntry
	PluginGates map[string]bool
}

// beginRun opens the write→spawn window for one run and returns the per-home
// lock, still HELD. The caller MUST keep it locked until the codex process has
// spawned (cmd.Start returned), then Unlock it — this is the window during
// which config.toml must not change under codex. On return the run is counted
// as active.
//
// When cfg is non-nil (and has MCP or gates) the managed block is (re)written
// inside the lock. When cfg is nil the caller wants only a best-effort
// stale-strip; that strip runs ONLY if no other run was active on entry
// (refcount was zero), so a nil run can never delete a concurrent run's live
// block.
//
// Returns the held lock and whether a block was written (so endRun's caller can
// pass wroteBlock through). The caller is responsible for Unlock via the
// returned mutex once spawn completes, and for a matching endRun in all paths.
func (c *codexHomeCoordinator) beginRun(codexHome string, cfg *codexManagedConfig, seedFrom string) (lock *sync.Mutex, wroteBlock bool, err error) {
	lock = c.homeLock(codexHome)
	lock.Lock()

	// Seed provider config inside the lock so the read-modify-write in
	// seedCodexProviderConfig cannot race with a concurrent writeManagedCodexBlock.
	if seedFrom != "" {
		if serr := seedCodexProviderConfig(codexHome, seedFrom); serr != nil {
			slog.Warn("codex provider seed", "err", serr)
		}
	}

	c.mu.Lock()
	wasZero := c.active[codexHome] == 0
	c.active[codexHome]++
	c.mu.Unlock()

	if cfg != nil && (cfg.MCP != nil || len(cfg.PluginGates) > 0) {
		if werr := writeManagedCodexBlock(codexHome, *cfg); werr != nil {
			// Roll back the count we just took; the caller will not call endRun
			// on an error return.
			c.mu.Lock()
			c.active[codexHome]--
			c.mu.Unlock()
			lock.Unlock()
			return nil, false, werr
		}
		return lock, true, nil
	}

	// nil cfg or empty cfg: strip a stale block only when we are the sole run. If
	// another run is active its block is live and must be preserved.
	if wasZero {
		if serr := stripManagedCodexBlock(codexHome); serr != nil {
			return lock, false, serr
		}
	}
	return lock, false, nil
}

// endRun closes a run's window: it decrements the active count and, when the
// count reaches zero (this was the last in-flight run), strips the managed
// block so the per-turn token never lingers. wroteBlock is accepted for
// call-site symmetry and future auditing; the strip is unconditional on the
// last-out transition since a leftover block from any run is undesirable.
// Returns any strip error (best-effort at the call site). Safe to call once per
// beginRun that did not return an error.
//
// The decrement-and-strip is performed while holding the per-home lock so that
// a concurrent beginRun (which also holds the home lock across its write→spawn
// window) cannot have its freshly-written block erased by a racing last-out
// strip. Locking order matches beginRun: homeLock (outer) → c.mu (inner).
func (c *codexHomeCoordinator) endRun(codexHome string, wroteBlock bool) error {
	_ = wroteBlock
	lock := c.homeLock(codexHome)
	lock.Lock()
	defer lock.Unlock()

	c.mu.Lock()
	if c.active[codexHome] > 0 {
		c.active[codexHome]--
	}
	last := c.active[codexHome] == 0
	if last {
		delete(c.active, codexHome)
	}
	c.mu.Unlock()

	if !last {
		return nil
	}
	return stripManagedCodexBlock(codexHome)
}

// codexMCPEntry is the data rendered into the managed [mcp_servers.*] table.
// Addr is the daemon's loopback streamable-HTTP MCP endpoint. The bearer token
// is read from envTeamMCPToken in the Codex child environment.
type codexMCPEntry struct {
	Addr string
}

// resolveCodexHome returns the codex home directory: $CODEX_HOME when set,
// else ~/.codex. It never fails: if the user home cannot be determined it
// falls back to a bare ".codex" relative path (best-effort — a broken HOME is
// already a degenerate environment).
func resolveCodexHome() string {
	if h := strings.TrimSpace(os.Getenv("CODEX_HOME")); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".codex"
	}
	return filepath.Join(home, ".codex")
}

// codexHomeFromEnv resolves the codex home from an explicit environment slice
// (KEY=VALUE entries), so it matches the CODEX_HOME the *child* codex process
// will see — which may differ from the daemon's own os.Environ() when a test
// (or a future per-run override) supplies a custom Env. An empty or absent
// CODEX_HOME falls back to resolveCodexHome()'s default (~/.codex).
func codexHomeFromEnv(env []string) string {
	const key = "CODEX_HOME="
	// Last assignment wins, mirroring exec's env semantics.
	found := ""
	for _, e := range env {
		if strings.HasPrefix(e, key) {
			found = e[len(key):]
		}
	}
	if strings.TrimSpace(found) != "" {
		return found
	}
	return resolveCodexHome()
}

// sortedGateKeys returns the keys of a plugin-gates map sorted alphabetically.
func sortedGateKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// renderManagedBlock renders the managed block body (markers included, no
// surrounding blank lines). Values are rendered with %q so an addr/token
// containing a quote or backslash can never break the TOML — the same safety
// json.Marshal gives claude's inline --mcp-config. Plugin gates are sorted by
// key for deterministic output.
func renderManagedBlock(cfg codexManagedConfig) string {
	var b strings.Builder
	b.WriteString(managedBeginMarker + "\n")
	if cfg.MCP != nil {
		fmt.Fprintf(&b, "[mcp_servers.%s]\n", codexMCPTable)
		fmt.Fprintf(&b, "url = %q\n", "http://"+cfg.MCP.Addr+"/mcp")
		fmt.Fprintf(&b, "bearer_token_env_var = %q\n", envTeamMCPToken)
	}
	for _, key := range sortedGateKeys(cfg.PluginGates) {
		fmt.Fprintf(&b, "[plugins.%q]\nenabled = %t\n", key, cfg.PluginGates[key])
	}
	b.WriteString(managedEndMarker)
	b.WriteByte('\n')
	return b.String()
}

// writeManagedCodexBlock writes (or replaces) the batonboard managed block
// in $codexHome/config.toml. All content outside the markers is preserved
// byte-identically; a prior managed block is removed first so exactly one
// block ever exists (idempotent). The file is written 0600 because it now
// carries the per-turn bearer token. The directory and file are created if
// absent (fresh codex install).
func writeManagedCodexBlock(codexHome string, cfg codexManagedConfig) error {
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		return fmt.Errorf("codex home: %w", err)
	}
	path := filepath.Join(codexHome, codexConfigFile)

	existing, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", codexConfigFile, err)
	}
	// Reduce to the user's content (drop any prior managed block) so a rewrite
	// is idempotent and never stacks blocks.
	base, _ := splitManaged(existing)

	block := []byte(renderManagedBlock(cfg))
	out := joinUserAndBlock(base, block)

	return writeFileAtomic600(path, out)
}

// writeManagedCodexMCP is the old name kept for backward compat with existing
// tests — it wraps writeManagedCodexBlock with a plain MCP entry.
func writeManagedCodexMCP(codexHome string, entry codexMCPEntry) error {
	return writeManagedCodexBlock(codexHome, codexManagedConfig{MCP: &entry})
}

// stripManagedCodexBlock removes the batonboard managed block from
// $codexHome/config.toml, restoring the surrounding user content
// byte-identically. A missing file or a file with no managed block is a
// no-op success (nothing to undo). The file mode is preserved as 0600 on the
// rewrite path since it may still have held our token moments earlier.
func stripManagedCodexBlock(codexHome string) error {
	path := filepath.Join(codexHome, codexConfigFile)
	existing, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read %s: %w", codexConfigFile, err)
	}
	base, managed := splitManaged(existing)
	if managed == nil {
		// No managed block present: leave the file exactly as-is.
		return nil
	}
	return writeFileAtomic600(path, base)
}

// stripManagedCodexMCP is the old name kept for backward compat with existing
// tests — it delegates to stripManagedCodexBlock.
func stripManagedCodexMCP(codexHome string) error {
	return stripManagedCodexBlock(codexHome)
}

// managedSeparator is inserted verbatim between the user's content and the
// managed block on write, and removed verbatim on strip. Keeping it a fixed,
// non-empty string makes the write transform injective, so splitManaged can
// reconstruct the original user bytes exactly regardless of how the user's
// content was (or wasn't) newline-terminated. The two newlines also guarantee
// the begin marker lands on its own line (valid TOML) even when the user's
// content had no trailing newline.
const managedSeparator = "\n\n"

// splitManaged splits data at the managed-block begin marker. base contains
// everything before the block (the separator stripped); managed contains the
// block (begin marker through end-marker's trailing newline). If no begin
// marker is present, base == data and managed == nil.
func splitManaged(data []byte) (base, managed []byte) {
	begin := indexOfMarkerLine(data, managedBeginMarker)
	if begin < 0 {
		return data, nil
	}

	// Determine the end of the managed block.
	endLineStart := indexOfMarkerLineFrom(data, managedEndMarker, begin)
	var blockEnd int
	if endLineStart < 0 {
		// Malformed (begin without end): remove from begin to EOF.
		blockEnd = len(data)
	} else {
		// Advance past the end marker line (through its trailing newline if any).
		blockEnd = endLineStart
		if endLineStart < len(data) {
			if nl := bytes.IndexByte(data[endLineStart:], '\n'); nl >= 0 {
				blockEnd = endLineStart + nl + 1
			} else {
				blockEnd = len(data)
			}
		}
	}

	// Remove the managedSeparator that joinUserAndBlock inserted before the
	// block, if present.
	cut := begin
	sep := []byte(managedSeparator)
	if cut >= len(sep) && bytes.Equal(data[cut-len(sep):cut], sep) {
		cut -= len(sep)
	}

	base = data[:cut]
	managed = data[begin:blockEnd]
	return base, managed
}

// joinUserAndBlock appends the managed block to the user's content. When the
// user content is empty the block stands alone (no leading blank lines);
// otherwise exactly managedSeparator is inserted between them. splitManaged
// reverses this precisely so write→strip round-trips to the original bytes.
func joinUserAndBlock(base, block []byte) []byte {
	if len(base) == 0 {
		return block
	}
	out := make([]byte, 0, len(base)+len(managedSeparator)+len(block))
	out = append(out, base...)
	out = append(out, managedSeparator...)
	out = append(out, block...)
	return out
}

// joinBaseAndManaged re-joins base and managed (as returned by splitManaged).
// When managed is nil (no managed block), returns base unchanged.
func joinBaseAndManaged(base, managed []byte) []byte {
	if managed == nil {
		return base
	}
	return joinUserAndBlock(base, managed)
}

// stripSpan removes the text between begin and end markers (inclusive of both
// marker lines and their trailing newlines) from data. It handles an optional
// preceding blank separator. Idempotent; returns data unchanged if begin is not
// found.
func stripSpan(data []byte, begin, end string) []byte {
	bIdx := indexOfMarkerLine(data, begin)
	if bIdx < 0 {
		return data
	}
	eIdx := indexOfMarkerLineFrom(data, end, bIdx)
	var blockEnd int
	if eIdx < 0 {
		blockEnd = len(data)
	} else {
		blockEnd = eIdx
		if eIdx < len(data) {
			if nl := bytes.IndexByte(data[eIdx:], '\n'); nl >= 0 {
				blockEnd = eIdx + nl + 1
			} else {
				blockEnd = len(data)
			}
		}
	}

	// Strip a preceding separator if present.
	cut := bIdx
	sep := []byte(managedSeparator)
	if cut >= len(sep) && bytes.Equal(data[cut-len(sep):cut], sep) {
		cut -= len(sep)
	}

	out := make([]byte, 0, len(data)-(blockEnd-cut))
	out = append(out, data[:cut]...)
	out = append(out, data[blockEnd:]...)
	return out
}

// normalizeCodexPluginTables removes every [plugins.*] table from the
// user/base portion of the pocket config.toml (outside the managed
// markers). `codex plugin add` writes its own [plugins."k"] enabled=true
// table; left in place it would duplicate the managed block's table for the
// same key — a TOML parse error. The managed block is the single source of
// enable state; install-written tables are noise to be swept after every
// package operation. Idempotent; missing config is a no-op.
func normalizeCodexPluginTables(codexHome string) error {
	path := filepath.Join(codexHome, codexConfigFile)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	base, managed := splitManaged(data)
	lines := strings.Split(string(base), "\n")
	var out []string
	skipping := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			skipping = strings.HasPrefix(trimmed, `[plugins.`) || trimmed == "[plugins]"
		}
		if !skipping {
			out = append(out, line)
		}
	}
	cleaned := []byte(strings.Join(out, "\n"))
	if string(cleaned) == string(base) {
		return nil
	}
	return writeFileAtomic600(path, joinBaseAndManaged(cleaned, managed))
}

// NormalizeCodexPluginTables is the exported accessor for normalizeCodexPluginTables.
// The capabilities package calls this after every package-manager operation to
// sweep codex-CLI-written [plugins.*] tables from the base portion of the pocket
// config.toml (the managed block carries the authoritative gate state).
func NormalizeCodexPluginTables(codexHome string) error {
	return normalizeCodexPluginTables(codexHome)
}

// seedCodexProviderConfig refreshes the provider/model seed section of the
// pocket config.toml from the daemon host user's real codex config. Only
// provider-relevant content is copied: top-level `model`, `model_provider`,
// `model_reasoning_effort` keys and [model_providers.*] tables. Personal
// state (projects trust, notify, personality, plugins, MCP) never crosses.
// The seed lives between its own markers and is REPLACED on every call so
// provider changes on the real config propagate at next spawn.
func seedCodexProviderConfig(codexHome, realConfigPath string) error {
	real, err := os.ReadFile(realConfigPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	seed := extractProviderSections(real)

	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		return err
	}
	path := filepath.Join(codexHome, codexConfigFile)
	data, _ := os.ReadFile(path) // missing = empty
	base, managed := splitManaged(data)
	base = stripSpan(base, providerSeedBegin, providerSeedEnd)
	var b strings.Builder
	if len(seed) > 0 {
		// Insert the seed section at the TOP of base so top-level keys (model,
		// model_provider, …) appear before any [table] headers that may already
		// exist in base (e.g. [marketplaces.*] written by `codex plugin marketplace
		// add`). In TOML, a key line after a [table] header belongs to that table,
		// so appending at the end would silently turn top-level keys into table keys
		// — confirmed against codex 0.142.5 in task-7-report.md.
		//
		// Layout: <seed block>\n\n<remaining base>
		// stripSpan already removed the old seed span, so base is now the full
		// remaining content (trimmed of any surrounding separator). We emit the seed
		// block first, then the separator, then base (trimmed of leading newlines to
		// avoid double-blank-line accumulation across repeated calls).
		b.WriteString(providerSeedBegin + "\n")
		b.Write(seed)
		b.WriteString(providerSeedEnd + "\n")
		trimmedBase := bytes.TrimLeft(base, "\n")
		if len(trimmedBase) > 0 {
			b.WriteString(managedSeparator)
			b.Write(trimmedBase)
		}
	} else {
		b.Write(base)
	}
	return writeFileAtomic600(path, joinBaseAndManaged([]byte(b.String()), managed))
}

// extractProviderSections pulls the provider-relevant lines out of a real
// codex config: top-level model keys, and [model_providers.*] tables (header
// through the line before the next table header).
//
// "Top-level" means outside any [table] section — i.e. only keys that appear
// before the first table header, or directly under [model_providers.*] (which
// is itself collected). Keys nested inside [tui], [history], etc. are skipped
// so they never shadow or duplicate the real top-level values.
func extractProviderSections(data []byte) []byte {
	lines := strings.Split(string(data), "\n")
	var out []string
	// inProvider: we are inside a [model_providers.*] table (collect everything).
	// inOtherTable: we are inside some other [table] (skip model-key lines).
	inProvider := false
	inOtherTable := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			inProvider = strings.HasPrefix(trimmed, "[model_providers.")
			inOtherTable = !inProvider
		}
		if inProvider {
			out = append(out, line)
			continue
		}
		// Only collect top-level model keys (not keys inside any other table).
		if !inOtherTable {
			for _, k := range []string{"model ", "model =", "model_provider ", "model_provider =", "model_reasoning_effort"} {
				if strings.HasPrefix(trimmed, k) {
					out = append(out, line)
					break
				}
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return []byte(strings.Join(out, "\n") + "\n")
}

// indexOfMarkerLine returns the byte offset of the start of the line that
// exactly equals marker (ignoring a trailing \r), or -1.
func indexOfMarkerLine(data []byte, marker string) int {
	return indexOfMarkerLineFrom(data, marker, 0)
}

// indexOfMarkerLineFrom is indexOfMarkerLine starting the scan at offset from.
func indexOfMarkerLineFrom(data []byte, marker string, from int) int {
	m := []byte(marker)
	for i := from; i < len(data); {
		// Find the end of the current line.
		lineEnd := bytes.IndexByte(data[i:], '\n')
		var line []byte
		var next int
		if lineEnd < 0 {
			line = data[i:]
			next = len(data)
		} else {
			line = data[i : i+lineEnd]
			next = i + lineEnd + 1
		}
		if bytes.Equal(bytes.TrimRight(line, "\r"), m) {
			return i
		}
		i = next
	}
	return -1
}

// writeFileAtomic600 writes data to path atomically with mode 0600 by writing a
// sibling temp file and renaming. The rename keeps the token from ever being
// briefly world-readable and avoids a torn file if the process dies mid-write.
// If path is a symlink, the rename replaces the link itself with a regular
// file (we deliberately do not follow it: config.toml is expected to be a real
// file, and following a symlink to write 0600 elsewhere would be surprising).
func writeFileAtomic600(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".config.toml.*")
	if err != nil {
		return fmt.Errorf("temp config: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // no-op after a successful rename
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp config: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename config: %w", err)
	}
	return nil
}
