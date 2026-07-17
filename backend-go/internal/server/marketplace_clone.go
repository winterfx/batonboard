package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/winterfx/batonboard/backend-go/internal/capabilities"
)

// marketplaceCacheDir returns the server-local cache root. Marketplace
// sources are user-scoped (bookmarks), not machine-scoped, so the canonical
// clones live next to the server's SQLite under DataDir/marketplace-cache
// — multiple daemons under one user account see the same view.
func (s *Server) marketplaceCacheDir() string {
	return filepath.Join(s.cfg.DataDir, "marketplace-cache")
}

// marketplaceURLLocks serializes git operations on a per-URL basis so two
// concurrent "add source" or "sync" requests against the same URL don't race
// inside .git/. Keyed by slug; never pruned (set of distinct URLs is small).
var (
	marketplaceURLLocksMu sync.Mutex
	marketplaceURLLocks   = map[string]*sync.Mutex{}
)

func marketplaceLockFor(slug string) *sync.Mutex {
	marketplaceURLLocksMu.Lock()
	defer marketplaceURLLocksMu.Unlock()
	m, ok := marketplaceURLLocks[slug]
	if !ok {
		m = &sync.Mutex{}
		marketplaceURLLocks[slug] = m
	}
	return m
}

// cloneMarketplaceSource performs git clone (first time) or fetch+pull
// (existing checkout) into <DataDir>/marketplace-cache/<slug>/<repo>/.
// Returns the absolute path to the working tree. token, when non-empty, is a
// GitHub PAT injected as an HTTP Authorization header so private/Enterprise
// repos clone with the user's own credential (see runMarketplaceGit).
func (s *Server) cloneMarketplaceSource(ctx context.Context, gitURL, branch, slug, token string) (string, error) {
	if slug == "" {
		return "", fmt.Errorf("empty slug")
	}
	root := s.marketplaceCacheDir()
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", fmt.Errorf("mkdir cache root: %w", err)
	}

	mu := marketplaceLockFor(slug)
	mu.Lock()
	defer mu.Unlock()

	bucket := filepath.Join(root, slug)
	if err := os.MkdirAll(bucket, 0o755); err != nil {
		return "", fmt.Errorf("mkdir bucket: %w", err)
	}
	repoDir := filepath.Join(bucket, marketplaceRepoNameFromURL(gitURL))

	if branch == "" {
		branch = "main"
	}

	if isMarketplaceWorkTree(repoDir) {
		// Fetch the wanted branch explicitly rather than relying on the
		// checkout's upstream-tracking config. A plain `git pull` merges from
		// branch.<name>.merge, so a clone left pointing at a now-deleted remote
		// branch aborts every sync with "no such ref was fetched" and never
		// self-heals. Fetching origin/<branch> by name sidesteps that.
		// --depth 1 keeps the mirror shallow (and shallows pre-existing full
		// clones): only the manifest at the branch tip is ever read.
		if out, err := runMarketplaceGit(ctx, repoDir, token, "fetch", "--quiet", "--prune", "--depth", "1", "origin", branch); err != nil {
			return "", fmt.Errorf("git fetch origin %s: %v: %s", branch, err, out)
		}
		// Force the local branch onto the freshly fetched remote tip. These are
		// read-only mirrors, so discarding any local state (-f) keeps sync
		// deterministic and repairs stale branch config from prior checkouts.
		if out, err := runMarketplaceGit(ctx, repoDir, token, "checkout", "-f", "-B", branch, "--quiet", "origin/"+branch); err != nil {
			return "", fmt.Errorf("git checkout %s: %v: %s", branch, err, out)
		}
		return repoDir, nil
	}

	// Stale non-git directory in the way — wipe it before cloning fresh.
	if _, err := os.Stat(repoDir); err == nil {
		if err := os.RemoveAll(repoDir); err != nil {
			return "", fmt.Errorf("clean stale dir: %w", err)
		}
	}
	// Shallow clone: these are read-only mirrors consumed only for the
	// manifest at the branch tip, so history is dead weight.
	args := []string{"clone", "--quiet", "--depth", "1", "--branch", branch, gitURL, filepath.Base(repoDir)}
	if out, err := runMarketplaceGit(ctx, bucket, token, args...); err != nil {
		return "", fmt.Errorf("git clone: %v: %s", err, out)
	}
	return repoDir, nil
}

// marketplaceManifest is what readMarketplaceManifest extracts from a cloned
// source: the marketplace's canonical name (from marketplace.json.name) and
// its plugins[] array. MarketplaceName is empty when the repo has only a
// plugin.json (no marketplace.json) — Claude can't lazy-register such repos
// via `plugin marketplace add`, so callers that need install-time bookkeeping
// should skip these.
type marketplaceManifest struct {
	MarketplaceName string
	Plugins         json.RawMessage
}

// readMarketplaceManifest resolves a cloned repo into a plugins[] array
// matching Claude's marketplace.json schema. Preference order:
//
//  1. <root>/.claude-plugin/marketplace.json — extract its plugins[] array
//     and the top-level "name" field (Claude registers under this name).
//  2. <root>/.claude-plugin/plugin.json — repo is itself a single plugin;
//     wrap the manifest in a 1-element array. MarketplaceName stays empty.
func readMarketplaceManifest(localPath string) (marketplaceManifest, error) {
	if localPath == "" {
		return marketplaceManifest{}, fmt.Errorf("empty local_path")
	}

	if data, err := os.ReadFile(filepath.Join(localPath, ".claude-plugin", "marketplace.json")); err == nil {
		var manifest struct {
			Name    string          `json:"name"`
			Plugins json.RawMessage `json:"plugins"`
		}
		if err := json.Unmarshal(data, &manifest); err != nil {
			return marketplaceManifest{}, fmt.Errorf("parse marketplace.json: %w", err)
		}
		if len(manifest.Plugins) == 0 {
			return marketplaceManifest{}, fmt.Errorf("marketplace.json missing plugins[]")
		}
		plugins := enrichManifestRequires(localPath, manifest.Plugins)
		return marketplaceManifest{MarketplaceName: strings.TrimSpace(manifest.Name), Plugins: plugins}, nil
	}

	if data, err := os.ReadFile(filepath.Join(localPath, ".claude-plugin", "plugin.json")); err == nil {
		if !json.Valid(data) {
			return marketplaceManifest{}, fmt.Errorf("plugin.json is invalid JSON")
		}
		out, _ := json.Marshal([]json.RawMessage{json.RawMessage(data)})
		return marketplaceManifest{Plugins: enrichManifestRequires(localPath, out)}, nil
	}

	return marketplaceManifest{}, fmt.Errorf("no .claude-plugin/marketplace.json or .claude-plugin/plugin.json at repo root")
}

// encodeMarketplaceManifest serializes a parsed manifest into the JSON shape
// stored in marketplace_sources.manifest_json: {"name":...,"plugins":[...]}.
func encodeMarketplaceManifest(m marketplaceManifest) (string, error) {
	out, err := json.Marshal(struct {
		Name    string          `json:"name,omitempty"`
		Plugins json.RawMessage `json:"plugins"`
	}{m.MarketplaceName, m.Plugins})
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func decodeMarketplaceManifest(raw string) (marketplaceManifest, error) {
	var stored struct {
		Name    string          `json:"name"`
		Plugins json.RawMessage `json:"plugins"`
	}
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		return marketplaceManifest{}, fmt.Errorf("parse manifest_json: %w", err)
	}
	if len(stored.Plugins) == 0 {
		return marketplaceManifest{}, fmt.Errorf("manifest_json missing plugins[]")
	}
	return marketplaceManifest{MarketplaceName: strings.TrimSpace(stored.Name), Plugins: stored.Plugins}, nil
}

// sourceManifest resolves a synced source's manifest. The DB-cached
// manifest_json wins: the clone cache under DataDir sits on ephemeral storage
// (emptyDir in int), so after a pod restart local_path points at nothing while
// the DB row survives. Falling back to the on-disk clone covers rows synced
// before manifest_json existed.
func sourceManifest(manifestJSON, localPath string) (marketplaceManifest, error) {
	if strings.TrimSpace(manifestJSON) != "" {
		if m, err := decodeMarketplaceManifest(manifestJSON); err == nil {
			return m, nil
		}
	}
	return readMarketplaceManifest(localPath)
}

// runMarketplaceGit runs git with cwd=dir, non-interactive, and returns
// combined stdout/stderr — same protocol as daemonrt.runGit, kept private
// to this package so the server doesn't import daemonrt.
//
// When token is non-empty it's attached as an HTTP Basic Authorization header
// via env-based git config (GIT_CONFIG_*), so a private GitHub Enterprise repo
// clones with the user's PAT. The header route keeps the credential out of
// argv (visible in `ps`) and out of the cloned repo's .git/config — unlike
// embedding it in the remote URL, which git would persist on disk.
func runMarketplaceGit(ctx context.Context, dir, token string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	env := append(
		os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=/bin/echo",
	)
	if token != "" {
		hdr := "Authorization: Basic " +
			base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
		env = append(
			env,
			"GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=http.extraHeader",
			"GIT_CONFIG_VALUE_0="+hdr,
		)
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// gitHubEnterpriseHost reports whether gitURL points at a GitHub Enterprise
// host — any host containing "github" other than public github.com. Per-user
// GitHub tokens in this deployment are GHE tokens, so we only attach them to
// GHE clones: a public github.com repo clones anonymously, and presenting an
// invalid GHE credential there would turn a working anonymous clone into a 401.
func gitHubEnterpriseHost(gitURL string) bool {
	u, err := url.Parse(gitURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host != "" && host != "github.com" && strings.Contains(host, "github")
}

func isMarketplaceWorkTree(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil && (info.IsDir() || info.Mode().IsRegular())
}

// marketplaceRepoNameFromURL extracts a directory-safe repo name from a git URL.
// Strips trailing .git and query params, supports both https and scp-form URLs,
// falls back to "repo" if the URL is too weird to parse.
func marketplaceRepoNameFromURL(url string) string {
	s := strings.TrimSpace(url)
	if i := strings.Index(s, "?"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSuffix(s, "/")
	s = strings.TrimSuffix(s, ".git")
	if i := strings.LastIndex(s, ":"); i >= 0 && !strings.Contains(s[i+1:], "/") {
		if name := s[i+1:]; name != "" {
			return safeDirName(name)
		}
	}
	if i := strings.LastIndex(s, "/"); i >= 0 {
		if name := s[i+1:]; name != "" {
			return safeDirName(name)
		}
	}
	return "repo"
}

func safeDirName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	out := b.String()
	if out == "" {
		return "repo"
	}
	return out
}

// enrichManifestRequires attaches each plugin entry's dependency contract —
// "requires" from its plugin.json plus "detectedEnv"/"detectedBins" scanned
// from its .mcp.json — onto the manifest's plugins[] objects. Runs at sync
// time, while the clone is on disk: the enriched array is what gets cached
// into marketplace_sources.manifest_json, so the SPA can show a plugin's
// requirements before install and after the ephemeral clone is gone.
// Best-effort throughout: entries that can't be parsed or whose source isn't
// a local path inside the clone pass through unchanged.
func enrichManifestRequires(localPath string, plugins json.RawMessage) json.RawMessage {
	var entries []map[string]any
	if err := json.Unmarshal(plugins, &entries); err != nil {
		return plugins
	}
	root, err := filepath.Abs(localPath)
	if err != nil {
		return plugins
	}
	for _, entry := range entries {
		dir := pluginSourceDir(root, entry["source"])
		if dir == "" {
			continue
		}
		req, detectedEnv, detectedBins := capabilities.DescribePluginRequires(dir)
		if req != nil {
			entry["requires"] = req
		}
		if len(detectedEnv) > 0 {
			entry["detectedEnv"] = detectedEnv
		}
		if len(detectedBins) > 0 {
			entry["detectedBins"] = detectedBins
		}
	}
	out, err := json.Marshal(entries)
	if err != nil {
		return plugins
	}
	return out
}

// pluginSourceDir resolves a marketplace.json plugin entry's source to a
// directory inside the clone. Accepts the string form ("./plugins/foo", ".")
// and the object form's "source" string field; external sources (github
// object refs) and anything escaping the clone root return "". The
// containment check matters: manifest content is remote input, and a
// "../../.." source must not walk the server's filesystem.
func pluginSourceDir(root string, source any) string {
	rel := ""
	switch v := source.(type) {
	case nil:
		rel = "." // single-plugin repo: the clone root is the plugin
	case string:
		rel = v
	case map[string]any:
		if s, ok := v["source"].(string); ok {
			rel = s
		}
	}
	if rel == "" {
		return ""
	}
	dir := filepath.Clean(filepath.Join(root, rel))
	if dir != root && !strings.HasPrefix(dir, root+string(filepath.Separator)) {
		return ""
	}
	return dir
}
