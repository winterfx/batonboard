// Plugin dependency contract + preflight.
//
// A plugin's manifest (.claude-plugin/plugin.json) may declare what it needs
// to run — credentials (env vars), CLI binaries, or named services — under a
// "requires" key. Declaration is best-effort by design: skills and hooks call
// CLIs from free text no scanner can see, so an absent "requires" means "the
// author declared nothing", never "the plugin needs nothing".
//
// To narrow that gap, discovery also scans the plugin's .mcp.json for
// ${VAR}-style placeholders (env values, args, url, headers) and for runner
// binaries (npx/uvx/docker/...). Scan results that the manifest doesn't cover
// are surfaced as undeclared checks — lint output for the author, a "bare"
// connector hint for the UI.
//
// Preflight answers one question per requirement: would an agent spawned by
// this daemon see it satisfied? It checks the same environment a spawn gets
// (daemon process env overlaid with the claude settings.json env block, and
// that env's PATH for binaries). Detection only — results carry presence and
// provenance, never values.

package capabilities

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/winterfx/batonboard/backend-go/pkg/agentkind"
)

// Requires is the dependency contract from the plugin manifest.
type Requires struct {
	// Services names connector-catalog entries ("jira", "grafana") whose
	// field sets are defined centrally. Pass-through for now — the catalog
	// arrives with the connector subsystem.
	Services []string `json:"services,omitempty"`
	Env      []EnvReq `json:"env,omitempty"`
	Bins     []BinReq `json:"bins,omitempty"`
}

// EnvReq declares one environment variable the plugin reads.
type EnvReq struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Type is "secret" (default — render as a password field, mask in
	// transcripts) or "string" (plain config such as a site name).
	Type     string   `json:"type,omitempty"`
	Optional bool     `json:"optional,omitempty"`
	Aliases  []string `json:"aliases,omitempty"`
	HelpURL  string   `json:"helpUrl,omitempty"`
}

// BinReq declares one CLI binary the plugin shells out to.
type BinReq struct {
	Name        string `json:"name"`
	InstallHint string `json:"installHint,omitempty"`
	Optional    bool   `json:"optional,omitempty"`
}

// Preflight reports whether the daemon host can satisfy a plugin's
// requirements. Ready is false when any blocking check fails: a declared
// non-optional env/bin that's missing, or a scanned-but-undeclared MCP runner
// binary that's absent (the server cannot start without it). Undeclared env
// placeholders never block — ${VAR:-default} forms are already filtered out
// by the scanner, but an undeclared plain ${VAR} may still be satisfied some
// way the daemon can't see.
type Preflight struct {
	Env   []EnvCheck `json:"env,omitempty"`
	Bins  []BinCheck `json:"bins,omitempty"`
	Ready bool       `json:"ready"`
}

// EnvCheck is one env requirement's preflight result.
type EnvCheck struct {
	Name      string `json:"name"`
	Declared  bool   `json:"declared"`
	Optional  bool   `json:"optional,omitempty"`
	Satisfied bool   `json:"satisfied"`
	// Source is where the value would come from: "claude-settings" (the
	// settings.json env block, which wins at spawn) or "process-env".
	Source string `json:"source,omitempty"`
	// Via is set when an alias matched instead of Name.
	Via string `json:"via,omitempty"`
}

// BinCheck is one binary requirement's preflight result.
type BinCheck struct {
	Name        string `json:"name"`
	Declared    bool   `json:"declared"`
	Optional    bool   `json:"optional,omitempty"`
	Found       bool   `json:"found"`
	Path        string `json:"path,omitempty"`
	InstallHint string `json:"installHint,omitempty"`
}

// placeholderRE matches ${VAR} and ${VAR:-default}. Group 2 (the default)
// makes the reference satisfiable without any host config, so the scanner
// skips those.
var placeholderRE = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(:-[^}]*)?\}`)

// scanMCPServers extracts, from a plugin's .mcp.json server map, the env
// placeholder names and bare runner commands the servers depend on.
//
// Placeholders are collected from all four value positions claude expands
// (env values, args, url, header values). CLAUDE_PLUGIN_ROOT is excluded —
// claude itself provides it. Commands are reported as bins only when they are
// bare names: a path (contains a separator) resolves relative to the plugin
// or the filesystem, not PATH, and a command containing a placeholder can't
// be checked at all.
func scanMCPServers(servers map[string]mcpServerConf) (envNames, bins []string) {
	envSet := map[string]bool{}
	binSet := map[string]bool{}
	collect := func(s string) {
		for _, m := range placeholderRE.FindAllStringSubmatch(s, -1) {
			if m[2] != "" || m[1] == "CLAUDE_PLUGIN_ROOT" {
				continue
			}
			envSet[m[1]] = true
		}
	}
	for _, cfg := range servers {
		collect(cfg.URL)
		collect(cfg.Command)
		for _, a := range cfg.Args {
			collect(a)
		}
		for _, v := range cfg.Env {
			collect(v)
		}
		for _, v := range cfg.Headers {
			collect(v)
		}
		cmd := strings.TrimSpace(cfg.Command)
		if cmd != "" && !strings.ContainsRune(cmd, os.PathSeparator) && !strings.Contains(cmd, "${") {
			binSet[cmd] = true
		}
	}
	return sortedKeys(envSet), sortedKeys(binSet)
}

// hostEnv is the environment an agent spawn would see, snapshotted once per
// Discover call: the personal connector store (injected as ExtraEnv, wins at
// spawn), the claude settings.json env block, the daemon process env, and
// the merged env's PATH for binary lookups. Binary lookups are memoized —
// the same runner (npx) appears in most plugins.
type hostEnv struct {
	connectors map[string]bool
	settings   map[string]string
	procEnv    map[string]string
	pathDirs   []string
	binCache   map[string]string
}

func newHostEnv(connectorNames []string) *hostEnv {
	h := newHostEnvFrom(agentkind.SettingsEnv(), os.Environ())
	for _, n := range connectorNames {
		h.connectors[n] = true
	}
	return h
}

func newHostEnvFrom(settings map[string]string, environ []string) *hostEnv {
	procEnv := make(map[string]string, len(environ))
	for _, e := range environ {
		if i := strings.IndexByte(e, '='); i > 0 {
			procEnv[e[:i]] = e[i+1:]
		}
	}
	path := settings["PATH"]
	if path == "" {
		path = procEnv["PATH"]
	}
	return &hostEnv{
		connectors: map[string]bool{},
		settings:   settings,
		procEnv:    procEnv,
		pathDirs:   filepath.SplitList(path),
		binCache:   map[string]string{},
	}
}

// lookupEnv reports whether name is visible to a spawn and from which source.
// Connector-store values win (they merge as ExtraEnv, over everything), then
// the settings block over process env, mirroring the spawn merge order.
func (h *hostEnv) lookupEnv(name string) (source string, ok bool) {
	if h.connectors[name] {
		return "connectors", true
	}
	if _, ok := h.settings[name]; ok {
		return "claude-settings", true
	}
	if _, ok := h.procEnv[name]; ok {
		return "process-env", true
	}
	return "", false
}

// lookupBin resolves a bare command name against the spawn env's PATH.
// exec.LookPath is not used because it reads the daemon's own PATH, which a
// settings.json env block may override for spawns.
func (h *hostEnv) lookupBin(name string) (string, bool) {
	if p, hit := h.binCache[name]; hit {
		return p, p != ""
	}
	for _, dir := range h.pathDirs {
		if dir == "" {
			continue
		}
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			h.binCache[name] = p
			return p, true
		}
	}
	h.binCache[name] = ""
	return "", false
}

// DescribePluginRequires reads a plugin directory's dependency contract: the
// manifest's requires block plus the ${VAR} placeholders and runner bins
// scanned from its .mcp.json. Used by the server at marketplace-sync time to
// enrich cached manifests, so the SPA can show what a plugin needs before it
// is installed anywhere. Zero values mean "nothing declared/detected".
func DescribePluginRequires(dir string) (req *Requires, detectedEnv, detectedBins []string) {
	manifest, _ := readJSON[pluginManifest](filepath.Join(dir, ".claude-plugin", "plugin.json"))
	mcpDef, _ := readJSON[settingsFile](filepath.Join(dir, ".mcp.json"))
	detectedEnv, detectedBins = scanMCPServers(mcpDef.MCPServers)
	return manifest.Requires, detectedEnv, detectedBins
}

// EnvWhitelist returns the env-var names the plugins at the given install
// paths may receive from a dispatch's CapabilityEnv: every requires.env name
// and alias, plus every ${VAR} placeholder scanned from each plugin's
// .mcp.json. This is the injection gate — a connector value whose name no
// dispatched plugin declares or references never reaches the agent process,
// so a plugin can't harvest team credentials by name-guessing at runtime
// (it would have to declare the name, which is visible in the capability UI).
func EnvWhitelist(installPaths []string) map[string]bool {
	out := map[string]bool{}
	for _, dir := range installPaths {
		if dir == "" {
			continue
		}
		manifest, _ := readJSON[pluginManifest](filepath.Join(dir, ".claude-plugin", "plugin.json"))
		if manifest.Requires != nil {
			for _, e := range manifest.Requires.Env {
				if e.Name != "" {
					out[e.Name] = true
				}
				for _, a := range e.Aliases {
					if a != "" {
						out[a] = true
					}
				}
			}
		}
		mcpDef, _ := readJSON[settingsFile](filepath.Join(dir, ".mcp.json"))
		detected, _ := scanMCPServers(mcpDef.MCPServers)
		for _, name := range detected {
			out[name] = true
		}
	}
	return out
}

// FilterEnv narrows a dispatch's CapabilityEnv to the whitelisted names.
// Returns nil when nothing survives so callers can skip injection entirely.
func FilterEnv(env map[string]string, allowed map[string]bool) map[string]string {
	if len(env) == 0 || len(allowed) == 0 {
		return nil
	}
	out := map[string]string{}
	for k, v := range env {
		if allowed[k] {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// EnvProbe is one ProbeEnv result: would a spawn see this variable, and from
// which source ("connectors", "claude-settings", "process-env").
type EnvProbe struct {
	Name      string `json:"name"`
	Satisfied bool   `json:"satisfied"`
	Source    string `json:"source,omitempty"`
}

// ProbeEnv answers, for arbitrary env-var names, the same question preflight
// answers for installed plugins: would an agent spawned by this daemon see
// the variable satisfied? Serves requirement badges for plugins that aren't
// installed here (e.g. a marketplace source browsed in the SPA), where no
// local plugin dir exists to run a full preflight against. Detection only —
// results carry presence and provenance, never values.
func (s *Service) ProbeEnv(names []string) []EnvProbe {
	var connectorNames []string
	if s.connectorNames != nil {
		connectorNames = s.connectorNames()
	}
	henv := newHostEnv(connectorNames)
	out := make([]EnvProbe, 0, len(names))
	for _, n := range names {
		src, ok := henv.lookupEnv(n)
		out = append(out, EnvProbe{Name: n, Satisfied: ok, Source: src})
	}
	return out
}

// buildPreflight combines the manifest's declarations with the .mcp.json scan
// and checks each against the host. Returns nil when there is nothing to
// check so plugins without dependencies don't grow a noisy always-ready block.
func buildPreflight(req *Requires, detectedEnv, detectedBins []string, henv *hostEnv) *Preflight {
	if (req == nil || len(req.Env)+len(req.Bins) == 0) && len(detectedEnv) == 0 && len(detectedBins) == 0 {
		return nil
	}
	pf := &Preflight{Ready: true}
	declaredEnv := map[string]bool{}
	declaredBins := map[string]bool{}
	if req != nil {
		for _, e := range req.Env {
			if e.Name == "" {
				continue
			}
			declaredEnv[e.Name] = true
			check := EnvCheck{Name: e.Name, Declared: true, Optional: e.Optional}
			for _, n := range append([]string{e.Name}, e.Aliases...) {
				declaredEnv[n] = true
				if src, ok := henv.lookupEnv(n); ok && !check.Satisfied {
					check.Satisfied = true
					check.Source = src
					if n != e.Name {
						check.Via = n
					}
				}
			}
			if !check.Satisfied && !e.Optional {
				pf.Ready = false
			}
			pf.Env = append(pf.Env, check)
		}
		for _, b := range req.Bins {
			if b.Name == "" {
				continue
			}
			declaredBins[b.Name] = true
			check := BinCheck{Name: b.Name, Declared: true, Optional: b.Optional, InstallHint: b.InstallHint}
			if p, ok := henv.lookupBin(b.Name); ok {
				check.Found = true
				check.Path = p
			}
			if !check.Found && !b.Optional {
				pf.Ready = false
			}
			pf.Bins = append(pf.Bins, check)
		}
	}
	for _, name := range detectedEnv {
		if declaredEnv[name] {
			continue
		}
		check := EnvCheck{Name: name}
		if src, ok := henv.lookupEnv(name); ok {
			check.Satisfied = true
			check.Source = src
		}
		pf.Env = append(pf.Env, check)
	}
	for _, name := range detectedBins {
		if declaredBins[name] {
			continue
		}
		check := BinCheck{Name: name}
		if p, ok := henv.lookupBin(name); ok {
			check.Found = true
			check.Path = p
		}
		if !check.Found {
			pf.Ready = false
		}
		pf.Bins = append(pf.Bins, check)
	}
	return pf
}
