// Package capabilities discovers Claude plugins, skills, and MCP servers
// installed on this machine, and wraps the marketplace browse / install
// shell-outs. Ported from main with the KB-pointer helper removed (KB is
// out of scope for the daemon-driven refactor).
//
// The daemon embeds this package; the server proxies RPC requests through
// the WebSocket. There's no server-side filesystem access — every read here
// is against the daemon-host's `~/.claude/` and the agent's `<workspace>/`.
package capabilities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/winterfx/batonboard/backend-go/pkg/agentkind"
)

// Plugin describes one installed Claude plugin.
type Plugin struct {
	Key         string  `json:"key,omitempty"`
	Name        string  `json:"name"`
	Scope       string  `json:"scope"`
	Enabled     *bool   `json:"enabled,omitempty"`
	Version     string  `json:"version,omitempty"`
	InstallPath string  `json:"installPath,omitempty"`
	SkillCount  int     `json:"skillCount"`
	MCPCount    int     `json:"mcpCount"`
	Skills      []Skill `json:"skills"`
	MCPs        []MCP   `json:"mcps"`
	// Requires is the dependency contract from the plugin manifest; nil when
	// the manifest declares nothing. Preflight reports whether this host can
	// satisfy it (see requires.go); nil when there is nothing to check.
	Requires  *Requires  `json:"requires,omitempty"`
	Preflight *Preflight `json:"preflight,omitempty"`
}

// Skill captures a SKILL.md's frontmatter (name + description).
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// MCP describes an MCP server entry from settings.
type MCP struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	URL    string `json:"url,omitempty"`
	Source string `json:"source,omitempty"`
}

// Scope groups plugins/skills/mcps in one filesystem scope (global or project).
type Scope struct {
	Plugins []Plugin `json:"plugins"`
	Skills  []Skill  `json:"skills"`
	MCPs    []MCP    `json:"mcps"`
}

// DiscoveryResult is what Discover returns.
type DiscoveryResult struct {
	Global    Scope  `json:"global"`
	Project   Scope  `json:"project"`
	Workspace string `json:"workspace,omitempty"`
}

// Service bundles discovery + marketplace helpers. Zero-value Service is not
// usable — use NewService.
type Service struct {
	claudeBin string
	configDir string // daemon-owned package home; "" = legacy ~/.claude behaviour

	codexBin       string // codex binary override; "" resolves via OPEN_TICKETS_CODEX_BINARY > "codex"
	codexConfigDir string // codex pocket home (CODEX_HOME for shell-outs); "" = no pocket

	// connectorNames, when set, feeds preflight the personal connector
	// store's names (read fresh per Discover) as a satisfaction source.
	connectorNames func() []string

	mu        sync.Mutex
	cache     *marketplaceCache
	homeDir   string
	globalDir string
}

// NewService constructs a Service rooted at the given home dir (override for
// tests) and `claude` binary path. Both default to OS-resolved values.
func NewService(homeDir, claudeBin string) *Service {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	return &Service{
		claudeBin: claudeBin,
		homeDir:   homeDir,
		globalDir: filepath.Join(homeDir, ".claude"),
	}
}

// WithConfigDir redirects the service to a daemon-owned claude home: discovery
// reads dir's ledger directly, and every CLI shell-out runs with
// CLAUDE_CONFIG_DIR=dir so installs/uninstalls land there instead of the
// daemon host user's real ~/.claude. Returns s for chaining.
func (s *Service) WithConfigDir(dir string) *Service {
	s.configDir = dir
	s.globalDir = dir
	return s
}

// WithConnectorNames wires the personal connector store's name lister into
// preflight, so a value configured in the Connectors UI reports as satisfied
// (source "connectors") without the daemon restarting. Returns s for chaining.
func (s *Service) WithConnectorNames(fn func() []string) *Service {
	s.connectorNames = fn
	return s
}

// command builds the exec.Cmd every claude shell-out uses: pocket redirect via
// CLAUDE_CONFIG_DIR plus the user's settings env block (auth token / base URL
// / proxies) merged in — read fresh per call so credential rotation on the
// real settings.json is picked up without a daemon restart.
func (s *Service) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, s.resolvedBin(), args...)
	env := agentkind.StripEnv(agentkind.MergeSettingsEnv(os.Environ()), "CLAUDE_CONFIG_DIR")
	if s.configDir != "" {
		env = append(env, "CLAUDE_CONFIG_DIR="+s.configDir)
	}
	cmd.Env = env
	return cmd
}

// Discover returns global capabilities plus project capabilities for the
// given workspace path (or an empty Scope if workspacePath is ""). Reads the
// daemon-host's ~/.claude and <workspace>/.claude.
func (s *Service) Discover(workspacePath string) (DiscoveryResult, error) {
	// One spawn-env snapshot for the whole call — preflight for every plugin
	// checks against the same view, and binary lookups memoize across plugins.
	var connectorNames []string
	if s.connectorNames != nil {
		connectorNames = s.connectorNames()
	}
	henv := newHostEnv(connectorNames)
	global, err := s.discoverGlobal(henv)
	if err != nil {
		return DiscoveryResult{}, err
	}
	res := DiscoveryResult{Global: global, Project: emptyScope(), Workspace: workspacePath}
	if workspacePath != "" {
		project, perr := s.discoverProject(workspacePath, henv)
		if perr != nil {
			return DiscoveryResult{}, perr
		}
		res.Project = project
	}
	return res, nil
}

func emptyScope() Scope {
	return Scope{Plugins: []Plugin{}, Skills: []Skill{}, MCPs: []MCP{}}
}

type installedPluginsFile struct {
	Plugins map[string][]struct {
		Scope       string `json:"scope"`
		ProjectPath string `json:"projectPath"`
		InstallPath string `json:"installPath"`
		Version     string `json:"version"`
	} `json:"plugins"`
}

type settingsFile struct {
	EnabledPlugins map[string]bool          `json:"enabledPlugins"`
	MCPServers     map[string]mcpServerConf `json:"mcpServers"`
}

type mcpServerConf struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	Headers map[string]string `json:"headers"`
}

func (s *Service) discoverGlobal(henv *hostEnv) (Scope, error) {
	settings, _ := readJSON[settingsFile](filepath.Join(s.globalDir, "settings.json"))
	installed, _ := readJSON[installedPluginsFile](filepath.Join(s.globalDir, "plugins", "installed_plugins.json"))

	scope := emptyScope()
	for pluginKey, entries := range installed.Plugins {
		name := pluginKey
		if at := strings.Index(name, "@"); at > 0 {
			name = name[:at]
		}
		enabled := true
		if v, ok := settings.EnabledPlugins[pluginKey]; ok {
			enabled = v
		}
		for _, e := range entries {
			if e.Scope != "user" {
				continue
			}
			info := describePlugin(e.InstallPath)
			enabledCopy := enabled
			scope.Plugins = append(scope.Plugins, Plugin{
				Key:         pluginKey,
				Name:        name,
				Scope:       "global",
				Enabled:     &enabledCopy,
				Version:     firstNonEmpty(e.Version, info.Version),
				InstallPath: e.InstallPath,
				SkillCount:  len(info.Skills),
				MCPCount:    len(info.MCPs),
				Skills:      info.Skills,
				MCPs:        info.MCPs,
				Requires:    info.Requires,
				Preflight:   buildPreflight(info.Requires, info.DetectedEnv, info.DetectedBins, henv),
			})
		}
	}

	standaloneSkills, _ := readSkillsDir(filepath.Join(s.globalDir, "skills"))
	scope.Skills = standaloneSkills
	scope.MCPs = mcpServersFrom(settings.MCPServers, "")
	return scope, nil
}

func (s *Service) discoverProject(workspacePath string, henv *hostEnv) (Scope, error) {
	abs, err := filepath.Abs(workspacePath)
	if err != nil {
		return Scope{}, fmt.Errorf("abs workspace: %w", err)
	}
	// Compare against the symlink-resolved canonical path too. On
	// macOS `/tmp` → `/private/tmp`, and `claude plugin install` writes
	// the resolved form into installed_plugins.json while our DB
	// stores the un-resolved form the user typed. Without this,
	// `/tmp/agents/foo` would never match `/private/tmp/agents/foo`
	// and project-scope installs would look invisible.
	absCanonical := abs
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		absCanonical = r
	}
	settings, _ := readJSON[settingsFile](filepath.Join(abs, ".claude", "settings.json"))
	mcpFile, _ := readJSON[settingsFile](filepath.Join(abs, ".mcp.json"))
	installed, _ := readJSON[installedPluginsFile](filepath.Join(s.globalDir, "plugins", "installed_plugins.json"))

	scope := emptyScope()
	seenKeys := map[string]bool{}
	for pluginKey, entries := range installed.Plugins {
		name := pluginKey
		if at := strings.Index(name, "@"); at > 0 {
			name = name[:at]
		}
		for _, e := range entries {
			if e.Scope != "project" {
				continue
			}
			rp, rerr := filepath.Abs(e.ProjectPath)
			if rerr != nil {
				continue
			}
			rpCanonical := rp
			if r, err := filepath.EvalSymlinks(rp); err == nil {
				rpCanonical = r
			}
			if rp != abs && rp != absCanonical && rpCanonical != abs && rpCanonical != absCanonical {
				continue
			}
			info := describePlugin(e.InstallPath)
			scope.Plugins = append(scope.Plugins, Plugin{
				Key:         pluginKey,
				Name:        name,
				Scope:       "project",
				Version:     firstNonEmpty(e.Version, info.Version),
				InstallPath: e.InstallPath,
				SkillCount:  len(info.Skills),
				MCPCount:    len(info.MCPs),
				Skills:      info.Skills,
				MCPs:        info.MCPs,
				Requires:    info.Requires,
				Preflight:   buildPreflight(info.Requires, info.DetectedEnv, info.DetectedBins, henv),
			})
			seenKeys[pluginKey] = true
		}
	}

	// Workspace-level `enabledPlugins` entries that don't have a matching
	// project-scope install record still get loaded by Claude at session
	// start — it resolves the plugin by key against its global cache, the
	// per-scope install record is metadata for uninstall bookkeeping, not
	// a gate on loading. Surface those so the UI reflects what the agent
	// actually has access to. Pick any install record we can read skills
	// from (preferring project entries since they tend to point at the
	// version the user picked), falling back to user-scope.
	for pluginKey, enabled := range settings.EnabledPlugins {
		if !enabled || seenKeys[pluginKey] {
			continue
		}
		entries, ok := installed.Plugins[pluginKey]
		if !ok {
			continue // enabled but never installed anywhere — silently broken, skip
		}
		var src *struct {
			Scope, ProjectPath, InstallPath, Version string
		}
		for _, e := range entries {
			if e.InstallPath == "" {
				continue
			}
			src = &struct {
				Scope, ProjectPath, InstallPath, Version string
			}{e.Scope, e.ProjectPath, e.InstallPath, e.Version}
			if e.Scope == "project" {
				break // prefer project; user-scope fallback is fine
			}
		}
		if src == nil {
			continue
		}
		name := pluginKey
		if at := strings.Index(name, "@"); at > 0 {
			name = name[:at]
		}
		info := describePlugin(src.InstallPath)
		scope.Plugins = append(scope.Plugins, Plugin{
			Key:         pluginKey,
			Name:        name,
			Scope:       "project",
			Version:     firstNonEmpty(src.Version, info.Version),
			InstallPath: src.InstallPath,
			SkillCount:  len(info.Skills),
			MCPCount:    len(info.MCPs),
			Skills:      info.Skills,
			MCPs:        info.MCPs,
			Requires:    info.Requires,
			Preflight:   buildPreflight(info.Requires, info.DetectedEnv, info.DetectedBins, henv),
		})
		seenKeys[pluginKey] = true
	}

	skills, _ := readSkillsDir(filepath.Join(abs, ".claude", "skills"))
	scope.Skills = skills
	scope.MCPs = append(
		mcpServersFrom(settings.MCPServers, ".claude/settings.json"),
		mcpServersFrom(mcpFile.MCPServers, ".mcp.json")...,
	)
	return scope, nil
}

type pluginInfo struct {
	Version     string
	Description string
	Skills      []Skill
	MCPs        []MCP
	Requires    *Requires
	// DetectedEnv/DetectedBins come from scanning the plugin's .mcp.json for
	// ${VAR} placeholders and bare runner commands — see scanMCPServers.
	DetectedEnv  []string
	DetectedBins []string
}

type pluginManifest struct {
	Version     string    `json:"version"`
	Description string    `json:"description"`
	Requires    *Requires `json:"requires"`
}

func describePlugin(installPath string) pluginInfo {
	if installPath == "" {
		return pluginInfo{Skills: []Skill{}, MCPs: []MCP{}}
	}
	manifest, _ := readJSON[pluginManifest](filepath.Join(installPath, ".claude-plugin", "plugin.json"))
	skills, _ := readSkillsDir(filepath.Join(installPath, "skills"))
	mcpDef, _ := readJSON[settingsFile](filepath.Join(installPath, ".mcp.json"))
	detectedEnv, detectedBins := scanMCPServers(mcpDef.MCPServers)
	return pluginInfo{
		Version:      manifest.Version,
		Description:  manifest.Description,
		Skills:       skills,
		MCPs:         mcpServersFrom(mcpDef.MCPServers, ""),
		Requires:     manifest.Requires,
		DetectedEnv:  detectedEnv,
		DetectedBins: detectedBins,
	}
}

// readSkillsDir scans <dir>/<name>/SKILL.md files and pulls minimal YAML
// frontmatter (name + description) out of each.
func readSkillsDir(dir string) ([]Skill, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []Skill{}, err
	}
	var out []Skill
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		body, readErr := os.ReadFile(filepath.Join(dir, entry.Name(), "SKILL.md"))
		if readErr != nil {
			continue
		}
		fm := parseFrontmatter(string(body))
		name := fm["name"]
		if name == "" {
			name = entry.Name()
		}
		desc := collapseSpaces(fm["description"])
		if len(desc) > 220 {
			desc = desc[:220]
		}
		out = append(out, Skill{Name: name, Description: desc})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	if out == nil {
		out = []Skill{}
	}
	return out, nil
}

func mcpServersFrom(servers map[string]mcpServerConf, source string) []MCP {
	if len(servers) == 0 {
		return []MCP{}
	}
	out := make([]MCP, 0, len(servers))
	for name, cfg := range servers {
		t := cfg.Type
		if t == "" {
			t = "stdio"
		}
		out = append(out, MCP{Name: name, Type: t, URL: cfg.URL, Source: source})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// parseFrontmatter is the minimal SKILL.md YAML parser — only handles
// top-level `key: value` and `key: "quoted value"`.
func parseFrontmatter(text string) map[string]string {
	out := map[string]string{}
	if !strings.HasPrefix(text, "---") {
		return out
	}
	end := strings.Index(text[3:], "\n---")
	if end < 0 {
		return out
	}
	block := text[3 : 3+end]
	for _, raw := range strings.Split(block, "\n") {
		m := frontmatterLineRE.FindStringSubmatch(raw)
		if m == nil {
			continue
		}
		val := strings.TrimSpace(m[2])
		if (strings.HasPrefix(val, `"`) && strings.HasSuffix(val, `"`)) ||
			(strings.HasPrefix(val, `'`) && strings.HasSuffix(val, `'`)) {
			val = val[1 : len(val)-1]
		}
		out[m[1]] = val
	}
	return out
}

var (
	frontmatterLineRE = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_-]*)\s*:\s*(.*)$`)
	whitespaceRE      = regexp.MustCompile(`\s+`)
)

func collapseSpaces(s string) string {
	return strings.TrimSpace(whitespaceRE.ReplaceAllString(s, " "))
}

func firstNonEmpty(a ...string) string {
	for _, s := range a {
		if s != "" {
			return s
		}
	}
	return ""
}

// --- marketplace ---------------------------------------------------------

// MarketplaceData is the response shape of ListMarketplacePlugins.
type MarketplaceData struct {
	Available    []MarketplacePlugin `json:"available"`
	Installed    json.RawMessage     `json:"installed"`
	Marketplaces []MarketplaceEntry  `json:"marketplaces"`
}

// MarketplacePlugin is one row in MarketplaceData.Available.
type MarketplacePlugin struct {
	PluginID        string   `json:"pluginId"`
	Name            string   `json:"name"`
	Description     string   `json:"description"`
	MarketplaceName string   `json:"marketplaceName"`
	Installed       bool     `json:"installed"` // any scope; clients should prefer InstalledScopes
	Version         string   `json:"version,omitempty"`
	Skills          []string `json:"skills"`
	// InstalledScopes carries one entry per install record claude CLI
	// reports for this plugin. Clients use it to decide whether the
	// plugin is installed at the *currently selected* scope (and, for
	// project scope, the currently selected workspace path).
	InstalledScopes []MarketplaceInstall `json:"installedScopes"`
}

// MarketplaceInstall mirrors one entry from `claude plugin list
// --available --json` `installed[]`. ProjectPath is set only when
// Scope == "project".
type MarketplaceInstall struct {
	Scope       string `json:"scope"`
	ProjectPath string `json:"projectPath,omitempty"`
}

// MarketplaceEntry describes a registered marketplace.
type MarketplaceEntry struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Location    string `json:"location"`
	LastUpdated string `json:"lastUpdated,omitempty"`
}

type marketplaceCache struct {
	ts   time.Time
	data MarketplaceData
}

const marketplaceTTL = 30 * time.Second

// ListMarketplacePlugins runs `claude plugin list --available --json`, caches
// the result for 30s, and decorates `available` with `installed=true` if the
// plugin id appears in the `installed` list.
func (s *Service) ListMarketplacePlugins(ctx context.Context, force bool) (MarketplaceData, error) {
	s.mu.Lock()
	if !force && s.cache != nil && time.Since(s.cache.ts) < marketplaceTTL {
		data := s.cache.data
		s.mu.Unlock()
		return data, nil
	}
	s.mu.Unlock()

	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := s.command(cctx, "plugin", "list", "--available", "--json")
	// stdout of `claude plugin list --available --json` is the cross product
	// of every registered marketplace's plugins — easily 100-300 KB when the
	// official catalog is registered. We route it through a temp *os.File so
	// Go hands the file fd directly to claude (no pipe, no 64 KiB BIG_PIPE
	// truncation on macOS); stderr stays small so its in-memory buffer is
	// still fine.
	stdout, stderr, runErr := runCaptureToTempFile(cmd)
	if runErr != nil {
		hint := strings.TrimSpace(stderr)
		if hint == "" {
			hint = strings.TrimSpace(stdout)
		}
		if hint != "" {
			return MarketplaceData{}, fmt.Errorf("claude plugin list: %w: %s", runErr, hint)
		}
		return MarketplaceData{}, fmt.Errorf("claude plugin list: %w", runErr)
	}

	out := []byte(stdout)
	if len(strings.TrimSpace(string(out))) == 0 {
		// Empty stdout with exit 0 — pass stderr through if there's anything
		// to say. Common cause: a registered marketplace whose remote 404s,
		// in which case claude bails before printing JSON.
		if msg := strings.TrimSpace(stderr); msg != "" {
			return MarketplaceData{}, fmt.Errorf("claude plugin list returned no JSON: %s", msg)
		}
		return MarketplaceData{}, fmt.Errorf("claude plugin list returned no output — check `claude plugin list --available --json` manually")
	}

	var parsed struct {
		Available []struct {
			PluginID        string          `json:"pluginId"`
			Name            string          `json:"name"`
			Description     string          `json:"description"`
			MarketplaceName string          `json:"marketplaceName"`
			Version         string          `json:"version"`
			Source          json.RawMessage `json:"source"`
			Skills          []string        `json:"skills"`
		} `json:"available"`
		Installed []struct {
			ID          string `json:"id"`
			Scope       string `json:"scope"`
			ProjectPath string `json:"projectPath"`
			Version     string `json:"version"`
			InstallPath string `json:"installPath"`
		} `json:"installed"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		// Show length + head + tail so we can tell at a glance whether
		// claude is sending a complete-but-malformed payload, or whether
		// something is truncating mid-stream.
		s := string(out)
		const w = 200
		head, tail := s, ""
		if len(s) > 2*w {
			head = s[:w]
			tail = s[len(s)-w:]
		}
		return MarketplaceData{}, fmt.Errorf("decode marketplace JSON: %w (len=%d, head=%q, tail=%q, stderr=%q)",
			err, len(out), head, tail, strings.TrimSpace(stderr))
	}
	installedByID := map[string][]MarketplaceInstall{}
	// installedMeta carries one representative install record per id so
	// we can synthesize a MarketplacePlugin row when claude CLI hides
	// the plugin from `available[]` (which it does once any scope has
	// it installed — leaves users staring at "No plugins match" when
	// they filter by a marketplace whose only plugin was just installed).
	type installedMeta struct {
		version     string
		installPath string
	}
	installedMetaByID := map[string]installedMeta{}
	for _, p := range parsed.Installed {
		installedByID[p.ID] = append(installedByID[p.ID], MarketplaceInstall{
			Scope:       p.Scope,
			ProjectPath: p.ProjectPath,
		})
		// Last-write-wins on metadata is fine; all install records
		// for the same id share the same installPath/version.
		installedMetaByID[p.ID] = installedMeta{version: p.Version, installPath: p.InstallPath}
	}
	available := make([]MarketplacePlugin, 0, len(parsed.Available)+len(installedMetaByID))
	seen := map[string]struct{}{}
	for _, p := range parsed.Available {
		scopes := installedByID[p.PluginID]
		if scopes == nil {
			scopes = []MarketplaceInstall{}
		}
		version := p.Version
		if version == "" && len(p.Source) > 0 {
			var src struct {
				Version string `json:"version"`
			}
			_ = json.Unmarshal(p.Source, &src) // source may be a string
			version = src.Version
		}
		skills := p.Skills
		if skills == nil {
			skills = []string{}
		}
		available = append(available, MarketplacePlugin{
			PluginID:        p.PluginID,
			Name:            p.Name,
			Description:     p.Description,
			MarketplaceName: p.MarketplaceName,
			Installed:       len(scopes) > 0,
			Version:         version,
			Skills:          skills,
			InstalledScopes: scopes,
		})
		seen[p.PluginID] = struct{}{}
	}
	// Backfill: any installed plugin that doesn't appear in available[]
	// (because claude CLI strips it post-install). Name/description/skills
	// come from the plugin's own .claude-plugin/plugin.json + skills/ dir
	// — same path describePlugin() uses for the per-agent capability view.
	for id, meta := range installedMetaByID {
		if _, ok := seen[id]; ok {
			continue
		}
		name, marketplaceName := splitPluginID(id)
		info := describePlugin(meta.installPath)
		skillNames := make([]string, 0, len(info.Skills))
		for _, s := range info.Skills {
			skillNames = append(skillNames, s.Name)
		}
		version := meta.version
		if version == "" {
			version = info.Version
		}
		available = append(available, MarketplacePlugin{
			PluginID:        id,
			Name:            name,
			Description:     info.Description,
			MarketplaceName: marketplaceName,
			Installed:       true,
			Version:         version,
			Skills:          skillNames,
			InstalledScopes: installedByID[id],
		})
	}

	known, _ := readJSON[map[string]knownMarketplaceEntry](
		filepath.Join(s.globalDir, "plugins", "known_marketplaces.json"),
	)
	marketplaces := make([]MarketplaceEntry, 0, len(known))
	for name, info := range known {
		marketplaces = append(marketplaces, MarketplaceEntry{
			Name:        name,
			Type:        firstNonEmpty(info.Source.Source, "unknown"),
			Location:    firstNonEmpty(info.Source.Path, info.Source.Repo, info.Source.URL),
			LastUpdated: info.LastUpdated,
		})
	}
	sort.SliceStable(marketplaces, func(i, j int) bool { return marketplaces[i].Name < marketplaces[j].Name })

	rawInstalled, _ := json.Marshal(parsed.Installed)

	data := MarketplaceData{
		Available:    available,
		Installed:    rawInstalled,
		Marketplaces: marketplaces,
	}
	s.mu.Lock()
	s.cache = &marketplaceCache{ts: time.Now(), data: data}
	s.mu.Unlock()
	return data, nil
}

type knownMarketplaceEntry struct {
	Source struct {
		Source string `json:"source"`
		Path   string `json:"path"`
		Repo   string `json:"repo"`
		URL    string `json:"url"`
	} `json:"source"`
	LastUpdated string `json:"lastUpdated"`
}

// InstallMarketplacePlugin runs `claude plugin install <pluginId> --scope <scope>`.
// For project scope, cwd is set to workspacePath. Cache is invalidated on success.
//
// preregisterURL, when non-empty, makes the daemon first run
// `claude plugin marketplace add <preregisterURL>` so Claude CLI knows about a
// sidebar-only marketplace before the install command resolves its pluginId.
// The add step is treated as best-effort idempotent: if Claude returns "already
// added" (non-zero exit, message contains the URL or the marketplace name),
// we proceed with the install; if it fails for any other reason, we still try
// the install and let it surface the real error.
func (s *Service) InstallMarketplacePlugin(ctx context.Context, pluginID, scope, workspacePath, preregisterURL string) (InstallResult, error) {
	if pluginID == "" {
		return InstallResult{}, errors.New("pluginId is required")
	}
	switch scope {
	case "user", "project", "local":
	default:
		return InstallResult{}, fmt.Errorf("invalid scope: %s", scope)
	}
	if scope == "project" && workspacePath == "" {
		return InstallResult{}, errors.New("workspacePath is required for project-scope install")
	}

	var preregisterOutput string
	if preregisterURL != "" {
		preregisterOutput = s.preregisterMarketplace(ctx, preregisterURL)
	}

	cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	args := []string{"plugin", "install", pluginID, "--scope", scope}
	cmd := s.command(cctx, args...)
	if scope == "project" {
		abs, err := filepath.Abs(workspacePath)
		if err != nil {
			return InstallResult{}, fmt.Errorf("abs workspace: %w", err)
		}
		cmd.Dir = abs
		// With an explicit cmd.Env the child no longer inherits a PWD matching
		// cmd.Dir, and bash would reset $PWD to getcwd()'s canonical form
		// (/private/var/... on macOS). Pin PWD to the workspace path so child
		// processes see the same (possibly symlinked) path the daemon uses.
		cmd.Env = append(cmd.Env, "PWD="+abs)
	}
	command := "claude " + strings.Join(args, " ")
	stdout, stderr, runErr := runCapture(cmd)
	if preregisterOutput != "" {
		// Surface marketplace-add output as a prefix on stderr so the
		// SPA's toast description shows what happened end-to-end when
		// install itself fails. Successful installs hide it (already
		// captured in stdout).
		if runErr != nil {
			stderr = preregisterOutput + "\n" + stderr
		}
	}
	if runErr != nil {
		// Some commands write nothing on failure (e.g. claude bailing
		// before any output, or exec resolution errors). Surface the
		// exec error string so the SPA doesn't show "unknown error".
		return InstallResult{
			OK:      false,
			Command: command,
			Stdout:  stdout,
			Stderr:  stderr,
			Error:   runErr.Error(),
		}, nil
	}

	s.mu.Lock()
	s.cache = nil
	s.mu.Unlock()
	return InstallResult{OK: true, Command: command, Stdout: stdout, Stderr: stderr}, nil
}

// InstallPathsFor resolves capability keys to their local install paths using
// the claude ledger only — no installs, no shell-outs. Keys without an install
// record are skipped. Used to read requires contracts for connector-env
// filtering: a codex-only plugin not present in the claude cache contributes
// nothing to the whitelist and simply receives no connector env.
func (s *Service) InstallPathsFor(keys []string) []string {
	var out []string
	for _, key := range keys {
		if p := s.pluginInstallPath(strings.TrimSpace(key)); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// pluginInstallPath returns the local install (cache) directory for an
// installed plugin key, or "" if the host has no install record for it. The
// install path is the shared cache version dir and is the same regardless of
// which scope(s) the plugin is recorded under, so any record's path works.
func (s *Service) pluginInstallPath(key string) string {
	installed, _ := readJSON[installedPluginsFile](filepath.Join(s.globalDir, "plugins", "installed_plugins.json"))
	for _, e := range installed.Plugins[key] {
		if e.InstallPath != "" {
			return e.InstallPath
		}
	}
	return ""
}

// ResolvePluginDirs maps capability keys to local plugin directories for
// claude's session-only --plugin-dir. It installs nothing project-scope and
// touches no workspace settings: a key
// already present in installed_plugins.json resolves to its cache path with no
// shell-out; a key missing on this host is installed at USER scope first
// (preregistering its marketplace), then resolved. Best-effort — a key that
// can't be resolved is skipped and reported in errs, not fatal, so the turn
// still runs with whatever plugins did resolve.
func (s *Service) ResolvePluginDirs(ctx context.Context, declared, marketplaceURLs []string) (dirs, errs []string) {
	seen := map[string]bool{}
	for _, key := range declared {
		key = strings.TrimSpace(key)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true

		path := s.pluginInstallPath(key)
		if path == "" {
			// Not on this host yet: preregister source marketplaces, refresh
			// the key's marketplace so it resolves, then install at user scope.
			for _, url := range marketplaceURLs {
				if url = strings.TrimSpace(url); url != "" {
					_ = s.preregisterMarketplace(ctx, url)
				}
			}
			if mkt := marketplaceFromKey(key); mkt != "" {
				_ = s.refreshMarketplaceMetadata(ctx, mkt)
			}
			if _, err := s.InstallMarketplacePlugin(ctx, key, "user", "", ""); err != nil {
				errs = append(errs, fmt.Sprintf("install %s: %s", key, err))
				continue
			}
			path = s.pluginInstallPath(key)
		}
		if path == "" {
			errs = append(errs, fmt.Sprintf("resolve %s: no install path", key))
			continue
		}
		dirs = append(dirs, path)
	}
	return dirs, errs
}

// --- project-scope plugin registration per task workspace ---------------
//
// claude only LOADS a project-scope plugin's skills when installed_plugins.json
// has an entry whose projectPath == the session cwd. A per-task workspace has
// its own cwd, so each one needs its own project install record. We manage
// that via the CLI (`claude plugin install/uninstall --scope project`,
// cwd=workspace) rather than hand-editing the file — the CLI also keeps the
// workspace's enabledPlugins in sync, and owns the file's format. The
// workspace's .claude must be a real dir (taskspace materializes it that way)
// or the CLI refuses the settings write (SymlinkWriteRefusedError).

// pluginKeysBoundToWorkspace returns plugin keys that already have a
// project-scope entry whose projectPath matches workspaceAbs. Match mirrors
// discoverProject: literal and symlink-resolved on both sides, since the CLI
// records the resolved path.
func (s *Service) pluginKeysBoundToWorkspace(workspaceAbs string) map[string]bool {
	installed, _ := readJSON[installedPluginsFile](filepath.Join(s.globalDir, "plugins", "installed_plugins.json"))
	wsCanonical := workspaceAbs
	if r, err := filepath.EvalSymlinks(workspaceAbs); err == nil {
		wsCanonical = r
	}
	out := map[string]bool{}
	for key, entries := range installed.Plugins {
		for _, e := range entries {
			if e.Scope != "project" || e.ProjectPath == "" {
				continue
			}
			rp, err := filepath.Abs(e.ProjectPath)
			if err != nil {
				continue
			}
			rpCanonical := rp
			if r, err := filepath.EvalSymlinks(rp); err == nil {
				rpCanonical = r
			}
			if rp == workspaceAbs || rp == wsCanonical || rpCanonical == workspaceAbs || rpCanonical == wsCanonical {
				out[key] = true
				break
			}
		}
	}
	return out
}

// runProjectPluginCmd shells `claude plugin <verb> <key> --scope project`
// (with -y for uninstall) from cwd=workspaceAbs. Returns a flattened error
// on failure.
// marketplaceFromKey returns the marketplace name from a capability key of the
// form "plugin@marketplace" (e.g. "v1-knowledge@v1-knowledge" -> "v1-knowledge").
// Returns "" when the key has no "@" suffix.
func marketplaceFromKey(key string) string {
	if at := strings.LastIndex(key, "@"); at >= 0 && at+1 < len(key) {
		return key[at+1:]
	}
	return ""
}

func (s *Service) runProjectPluginCmd(ctx context.Context, workspaceAbs, verb, key string) error {
	cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	args := []string{"plugin", verb, key, "--scope", "project"}
	if verb == "uninstall" {
		args = append(args, "-y")
	}
	cmd := s.command(cctx, args...)
	cmd.Dir = workspaceAbs
	// Same PWD-pinning rationale as in the install path above: an explicit
	// cmd.Env drops the inherited PWD, so we pin it to the workspace path to
	// prevent bash from substituting the canonical (/private/var/...) form.
	cmd.Env = append(cmd.Env, "PWD="+workspaceAbs)
	stdout, stderr, err := runCapture(cmd)
	if err != nil {
		detail := strings.TrimSpace(stderr + " " + stdout)
		if detail == "" {
			detail = err.Error()
		}
		return errors.New(detail)
	}
	return nil
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ProjectPluginUninstallResult reports the outcome of uninstalling all
// project-scope plugins bound to one workspace. Removed holds the plugin
// keys (e.g. "foo@mkt") that uninstalled cleanly; Errors carries
// "<key>: <message>" for failures.
type ProjectPluginUninstallResult struct {
	Removed []string `json:"removed"`
	Errors  []string `json:"errors,omitempty"`
}

// UninstallProjectPlugins removes EVERY project-scope plugin bound to the
// given workspace (cwd=workspace). Used for teardown — task archive/delete
// and agent delete — so installed_plugins.json doesn't keep dead projectPath
// rows and the workspace's enabledPlugins is cleared. Call BEFORE removing
// the workspace directory. Codex → no-op.
func (s *Service) UninstallProjectPlugins(ctx context.Context, workspacePath string) ProjectPluginUninstallResult {
	var res ProjectPluginUninstallResult
	if workspacePath == "" {
		return res
	}
	abs, err := filepath.Abs(workspacePath)
	if err != nil {
		res.Errors = append(res.Errors, fmt.Sprintf("abs workspace: %s", err))
		return res
	}
	for _, key := range sortedKeys(s.pluginKeysBoundToWorkspace(abs)) {
		if err := s.runProjectPluginCmd(ctx, abs, "uninstall", key); err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %s", key, err))
			continue
		}
		res.Removed = append(res.Removed, key)
	}
	s.mu.Lock()
	s.cache = nil
	s.mu.Unlock()
	return res
}

// preregisterMarketplace runs `claude plugin marketplace add <url>` and
// swallows the "already added" idempotent case so callers can proceed to
// install unconditionally. Returns combined output for diagnostics; never
// fails the caller (any error is left for the install command to surface).
func (s *Service) preregisterMarketplace(ctx context.Context, url string) string {
	cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	cmd := s.command(cctx, "plugin", "marketplace", "add", url)
	stdout, stderr, err := runCapture(cmd)
	out := strings.TrimSpace(stdout + "\n" + stderr)
	if err != nil {
		// Idempotency hint: Claude prints something containing "already" /
		// "exists" when the marketplace is already registered. Treat these
		// as success for our purposes — the install step will resolve the
		// pluginId either way.
		lower := strings.ToLower(out)
		if strings.Contains(lower, "already") || strings.Contains(lower, "exists") {
			return ""
		}
		return out
	}
	// On success, also drop the cached `plugin list --available` so the
	// follow-up `plugin install` sees the new marketplace's entries.
	s.mu.Lock()
	s.cache = nil
	s.mu.Unlock()
	return ""
}

// RemoveMarketplace runs `claude plugin marketplace remove <name>` and treats
// "not found" as idempotent success — the batonboard delete flow uses this
// to fan-out cleanup across every runtime owned by the user, and most of
// those runtimes will never have registered the marketplace in the first
// place. Drops the cached `plugin list --available` on success so a follow-up
// list reflects the removal.
func (s *Service) RemoveMarketplace(ctx context.Context, name string) InstallResult {
	name = strings.TrimSpace(name)
	if name == "" {
		return InstallResult{OK: false, Error: "name is required"}
	}
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := s.command(cctx, "plugin", "marketplace", "remove", name)
	command := "claude plugin marketplace remove " + name
	stdout, stderr, err := runCapture(cmd)
	if err != nil {
		lower := strings.ToLower(stdout + "\n" + stderr)
		if strings.Contains(lower, "not found") || strings.Contains(lower, "no such") || strings.Contains(lower, "does not exist") || strings.Contains(lower, "doesn't exist") {
			return InstallResult{OK: true, Command: command, Stdout: stdout, Stderr: stderr}
		}
		return InstallResult{OK: false, Command: command, Stdout: stdout, Stderr: stderr, Error: err.Error()}
	}
	s.mu.Lock()
	s.cache = nil
	s.mu.Unlock()
	return InstallResult{OK: true, Command: command, Stdout: stdout, Stderr: stderr}
}

// UpdateMarketplacePluginsResult is what UpdatePluginsFromMarketplace returns.
// Updated holds the pluginIds that ran update successfully. Errors carries
// human-readable "<pluginId>: <message>" strings for the ones that failed.
type UpdateMarketplacePluginsResult struct {
	Updated []string `json:"updated"`
	Errors  []string `json:"errors,omitempty"`
}

// UpdatePluginsFromMarketplace enumerates installed plugins via
// `claude plugin list --json`, filters to ids ending with `@<marketplace>`,
// and shells `claude plugin update <id>` for each unique pluginId. Used by
// the server's sidebar-Sync fan-out — batonboard's marketplace cache and
// Claude CLI's plugin cache live in different directories, so a Sync click
// alone would not refresh the SKILL.md / hooks an agent actually loads.
//
// A pluginId that appears in `plugin list` under multiple scopes (user +
// project, or multiple project paths) all share one on-disk install, so we
// only run update once per unique id. Drops the available-plugins cache on
// success so a follow-up list reflects the new versions.
func (s *Service) UpdatePluginsFromMarketplace(ctx context.Context, marketplace string) UpdateMarketplacePluginsResult {
	marketplace = strings.TrimSpace(marketplace)
	if marketplace == "" {
		return UpdateMarketplacePluginsResult{Errors: []string{"marketplace name is required"}}
	}

	var res UpdateMarketplacePluginsResult

	// Refresh the CLI's local marketplace clone first so the version lookup below
	// sees upstream changes. `plugin update` reads the locally cloned
	// marketplace metadata and silently no-ops when the version matches — without
	// this refresh it never learns an upstream bump happened. Non-fatal: on
	// failure we still try plugin list/update against whatever metadata exists.
	if refreshErr := s.refreshMarketplaceMetadata(ctx, marketplace); refreshErr != "" {
		res.Errors = append(res.Errors, fmt.Sprintf("marketplace update %s: %s", marketplace, refreshErr))
	}

	listCtx, listCancel := context.WithTimeout(ctx, 30*time.Second)
	defer listCancel()
	listCmd := s.command(listCtx, "plugin", "list", "--json")
	stdout, stderr, err := runCapture(listCmd)
	if err != nil {
		res.Errors = append(res.Errors,
			fmt.Sprintf("plugin list failed: %s: %s", err.Error(), strings.TrimSpace(stderr+stdout)))
		return res
	}
	var listed []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(stdout), &listed); err != nil {
		res.Errors = append(res.Errors, fmt.Sprintf("decode plugin list: %s", err.Error()))
		return res
	}

	suffix := "@" + marketplace
	seen := map[string]bool{}
	var targets []string
	for _, p := range listed {
		if !strings.HasSuffix(p.ID, suffix) {
			continue
		}
		if seen[p.ID] {
			continue
		}
		seen[p.ID] = true
		targets = append(targets, p.ID)
	}
	if len(targets) == 0 {
		return res
	}

	for _, id := range targets {
		updCtx, updCancel := context.WithTimeout(ctx, 3*time.Minute)
		updCmd := s.command(updCtx, "plugin", "update", id)
		uOut, uErr, runErr := runCapture(updCmd)
		updCancel()
		if runErr != nil {
			detail := strings.TrimSpace(uErr + " " + uOut)
			if detail == "" {
				detail = runErr.Error()
			}
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %s", id, detail))
			continue
		}
		res.Updated = append(res.Updated, id)
	}
	s.mu.Lock()
	s.cache = nil
	s.mu.Unlock()
	return res
}

// refreshMarketplaceMetadata runs `claude plugin marketplace update <name>` so the
// CLI re-pulls the marketplace's git source. Without this, the `plugin update`
// calls in UpdatePluginsFromMarketplace resolve versions from a stale local
// marketplace clone and silently no-op even when upstream bumped the version.
// Best-effort: returns a diagnostic string on failure (caller records it but does
// not abort — attempting an update against stale metadata is still better than
// skipping entirely). Mirrors preregisterMarketplace's shell-out style.
func (s *Service) refreshMarketplaceMetadata(ctx context.Context, marketplace string) string {
	cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	cmd := s.command(cctx, "plugin", "marketplace", "update", marketplace)
	stdout, stderr, err := runCapture(cmd)
	if err != nil {
		return strings.TrimSpace(stdout + "\n" + stderr)
	}
	s.mu.Lock()
	s.cache = nil
	s.mu.Unlock()
	return ""
}

// InstallResult captures the outcome of one shell-out.
type InstallResult struct {
	OK      bool   `json:"ok"`
	Command string `json:"command,omitempty"`
	Stdout  string `json:"stdout,omitempty"`
	Stderr  string `json:"stderr,omitempty"`
	Error   string `json:"error,omitempty"`
}

func (s *Service) resolvedBin() string {
	if s.claudeBin != "" {
		return s.claudeBin
	}
	return "claude"
}

// splitPluginID splits a claude pluginId of the form "<name>@<marketplace>"
// into its two halves. Falls back to (id, "") when the "@" is missing.
func splitPluginID(id string) (name, marketplace string) {
	if i := strings.LastIndex(id, "@"); i > 0 && i < len(id)-1 {
		return id[:i], id[i+1:]
	}
	return id, ""
}

func runCapture(cmd *exec.Cmd) (string, string, error) {
	var stdoutBuf, stderrBuf strings.Builder
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	err := cmd.Run()
	return stdoutBuf.String(), stderrBuf.String(), err
}

// runCaptureToTempFile runs cmd with stdout streamed to a freshly-created
// temp file (and stderr to an in-memory buffer). Use this instead of
// runCapture for commands whose stdout can exceed the OS pipe buffer
// (~64 KiB on macOS). Setting Cmd.Stdout to an *os.File makes Go pass the
// file fd straight to the child — no pipe is created, so no buffer limit
// applies and the child never blocks on a full pipe waiting for us to
// drain it.
func runCaptureToTempFile(cmd *exec.Cmd) (string, string, error) {
	tmp, err := os.CreateTemp("", "claude-stdout-*")
	if err != nil {
		return "", "", fmt.Errorf("create stdout tempfile: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()

	var stderrBuf strings.Builder
	cmd.Stdout = tmp
	cmd.Stderr = &stderrBuf
	runErr := cmd.Run()

	// Close before reading so any buffered writes (Go's runtime may keep a
	// small write buffer per file) are flushed. Close errors are diagnostic
	// only — the real outcome is runErr / the contents we read back.
	_ = tmp.Close()

	data, readErr := os.ReadFile(tmpPath)
	if readErr != nil && runErr == nil {
		return "", stderrBuf.String(), fmt.Errorf("read stdout tempfile: %w", readErr)
	}
	return string(data), stderrBuf.String(), runErr
}

// readJSON unmarshals filePath into a value of type T. Missing or unparseable
// files return the zero value + nil error so callers can keep going.
func readJSON[T any](filePath string) (T, error) {
	var zero T
	body, err := os.ReadFile(filePath)
	if err != nil {
		return zero, err
	}
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		return zero, err
	}
	return v, nil
}
