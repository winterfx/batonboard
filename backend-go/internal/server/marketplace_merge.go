package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

// preregisterURLForPlugin maps a pluginId of the form "<plugin>@<marketplace>"
// back to the git URL of a sidebar source the user added, when that source
// owns the marketplace. Returns "" when the marketplace is one Claude CLI
// already knows about globally (no preregister needed) or when the pluginId
// doesn't carry an "@<marketplace>" suffix at all.
//
// Best-effort: any DB / file error returns "" and lets the install path
// proceed without preregistration (it'll just fail with a clearer error from
// Claude itself, e.g. "marketplace not found").
func (s *Server) preregisterURLForPlugin(ctx context.Context, userID, pluginID string) string {
	return preregisterURLForPluginDB(ctx, s.db, userID, pluginID)
}

// preregisterURLForPluginDB is the DB-only core of preregisterURLForPlugin, so
// callers without a *Server (e.g. the dispatcher) can resolve marketplace URLs
// too.
func preregisterURLForPluginDB(ctx context.Context, db *sql.DB, userID, pluginID string) string {
	at := strings.LastIndex(pluginID, "@")
	if at <= 0 || at >= len(pluginID)-1 {
		return ""
	}
	marketplaceName := pluginID[at+1:]
	rows, err := db.QueryContext(ctx, `
		SELECT git_url, local_path, manifest_json
		FROM marketplace_sources
		WHERE user_id = ? AND type = 'plugin' AND sync_status = 'synced'`,
		userID)
	if err != nil {
		return ""
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var gitURL string
		var localPath, manifestJSON sql.NullString
		if err := rows.Scan(&gitURL, &localPath, &manifestJSON); err != nil {
			continue
		}
		manifest, err := sourceManifest(manifestJSON.String, localPath.String)
		if err != nil || manifest.MarketplaceName == "" {
			continue
		}
		if manifest.MarketplaceName == marketplaceName {
			return cloneURL(gitURL)
		}
	}
	return ""
}

// marketplaceURLsForCapabilities maps an agent's declared capability plugin IDs
// to the dedup'd git URLs of the marketplaces they come from, looked up against
// ownerUserID's synced sidebar sources (the agent owner declared the
// capabilities, so the source belongs to them). URLs the CLI already knows
// globally resolve to "" and are skipped. The daemon registers the returned
// URLs before the per-task project install.
func marketplaceURLsForCapabilities(ctx context.Context, db *sql.DB, ownerUserID string, capabilities []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, c := range capabilities {
		url := preregisterURLForPluginDB(ctx, db, ownerUserID, c)
		if url != "" && !seen[url] {
			seen[url] = true
			out = append(out, url)
		}
	}
	return out
}

// cloneURL coerces a stored git URL into a form `claude plugin marketplace
// add` treats as a clone target rather than a direct file fetch. Given a bare
// http(s) repo URL (e.g. an enterprise GitHub host), Claude GETs it as if it
// pointed straight at a marketplace.json and chokes on the returned HTML
// ("expected object, received string"); only github.com is special-cased.
// Appending ".git" forces a git clone, which works for any host. ssh/scp-form
// and already-".git" URLs are left untouched.
func cloneURL(raw string) string {
	u := strings.TrimRight(strings.TrimSpace(raw), "/")
	if u == "" {
		return raw
	}
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return u // ssh / scp-like / local — git already clones these as-is
	}
	if strings.HasSuffix(u, ".git") {
		return u
	}
	return u + ".git"
}

// mergeSidebarMarketplaces decorates the daemon-supplied MarketplaceData with
// plugins discovered in the user's sidebar marketplace_sources. The daemon's
// view comes from `claude plugin list --available --json` and only sees what
// Claude CLI has globally registered. Sidebar sources are book-marks the user
// keeps in batonboard's own DB; we read their cloned manifests directly and
// surface their plugins / marketplace chips in the Install dialog.
//
// Returns the re-encoded JSON bytes. On any parse error, returns (nil, err)
// so the caller can fall back to the daemon-only response.
func (s *Server) mergeSidebarMarketplaces(ctx context.Context, userID string, daemonRaw json.RawMessage) (json.RawMessage, error) {
	if len(daemonRaw) == 0 {
		return daemonRaw, nil
	}
	// Probe the response so we don't try to merge into a daemon error payload
	// (the daemon replies with {"error":"..."} when `claude plugin list` fails;
	// such a body has no available[] / marketplaces[], and silently re-emitting
	// it as {"available":null,"marketplaces":null} crashed the SPA — it does
	// data.available.filter(...) which throws on null).
	var probe struct {
		Error        string             `json:"error"`
		Available    *[]json.RawMessage `json:"available"`
		Marketplaces *[]json.RawMessage `json:"marketplaces"`
	}
	if err := json.Unmarshal(daemonRaw, &probe); err != nil {
		return nil, fmt.Errorf("parse daemon marketplace response: %w", err)
	}
	if probe.Error != "" || probe.Available == nil {
		// Not a MarketplaceData response — pass through unchanged so the
		// frontend's existing error-handling path sees the original payload.
		return daemonRaw, nil
	}
	data := struct {
		Available    []json.RawMessage
		Installed    json.RawMessage
		Marketplaces []json.RawMessage
	}{
		Available:    *probe.Available,
		Marketplaces: []json.RawMessage{},
	}
	if probe.Marketplaces != nil {
		data.Marketplaces = *probe.Marketplaces
	}
	// Pull installed[] back out as-is so we preserve daemon-side fields we
	// don't otherwise touch.
	var installedHolder struct {
		Installed json.RawMessage `json:"installed"`
	}
	_ = json.Unmarshal(daemonRaw, &installedHolder)
	data.Installed = installedHolder.Installed

	rows, err := s.db.QueryContext(ctx, `
		SELECT name, git_url, local_path, manifest_json
		FROM marketplace_sources
		WHERE user_id = ? AND type = 'plugin' AND sync_status = 'synced'`,
		userID)
	if err != nil {
		return nil, fmt.Errorf("query sidebar sources: %w", err)
	}
	defer func() { _ = rows.Close() }()

	// Collect existing marketplaceNames so a sidebar source whose name
	// already appears in Claude CLI's view doesn't get duplicated as a chip.
	knownMarketplaces := map[string]struct{}{}
	// aliasByCanonical maps a marketplace's canonical name → the user-typed
	// sidebar Name (alias). Used to (a) stamp the alias as "label" on the
	// sidebar chip we build, and (b) back-fill that label onto daemon-supplied
	// chips for marketplaces Claude CLI already registered globally — so the
	// alias survives the first plugin install (after which the chip flips to
	// the daemon source via the dedup above).
	aliasByCanonical := map[string]string{}
	for _, m := range data.Marketplaces {
		var entry struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(m, &entry); err == nil && entry.Name != "" {
			knownMarketplaces[entry.Name] = struct{}{}
		}
	}
	// And the set of already-listed pluginIds so we don't double-count when a
	// sidebar marketplace happens to also be globally registered with Claude.
	knownPluginIDs := map[string]struct{}{}
	for _, p := range data.Available {
		var entry struct {
			PluginID string `json:"pluginId"`
		}
		if err := json.Unmarshal(p, &entry); err == nil && entry.PluginID != "" {
			knownPluginIDs[entry.PluginID] = struct{}{}
		}
	}

	for rows.Next() {
		var sourceName, gitURL string
		var localPath, manifestJSON sql.NullString
		if err := rows.Scan(&sourceName, &gitURL, &localPath, &manifestJSON); err != nil {
			continue
		}
		manifest, err := sourceManifest(manifestJSON.String, localPath.String)
		if err != nil {
			continue
		}
		// Use marketplace.json's "name" as the canonical marketplaceName so
		// the merged pluginIds match what Claude CLI will assign once the
		// marketplace is lazy-registered at install time. Falls back to the
		// user-typed sidebar name when the manifest doesn't have one (e.g.
		// plugin.json-only repos, which can't be lazy-registered anyway).
		marketplaceName := manifest.MarketplaceName
		if marketplaceName == "" {
			marketplaceName = sourceName
		}
		// Remember the alias when it differs from the canonical name, so chips
		// (sidebar or daemon-supplied) can display the user-typed Name.
		if sourceName != "" && sourceName != marketplaceName {
			if _, seen := aliasByCanonical[marketplaceName]; !seen {
				aliasByCanonical[marketplaceName] = sourceName
			}
		}
		var plugins []json.RawMessage
		if err := json.Unmarshal(manifest.Plugins, &plugins); err != nil {
			continue
		}
		appendedAny := false
		for _, p := range plugins {
			entry, ok := buildSidebarMarketplacePlugin(p, marketplaceName)
			if !ok {
				continue
			}
			var idCheck struct {
				PluginID string `json:"pluginId"`
			}
			_ = json.Unmarshal(entry, &idCheck)
			if _, dup := knownPluginIDs[idCheck.PluginID]; dup {
				continue
			}
			knownPluginIDs[idCheck.PluginID] = struct{}{}
			data.Available = append(data.Available, entry)
			appendedAny = true
		}
		if appendedAny {
			if _, exists := knownMarketplaces[marketplaceName]; !exists {
				chipFields := map[string]string{
					"name":     marketplaceName,
					"type":     "sidebar",
					"location": gitURL,
				}
				if alias := aliasByCanonical[marketplaceName]; alias != "" {
					chipFields["label"] = alias
				}
				chip, err := json.Marshal(chipFields)
				if err == nil {
					data.Marketplaces = append(data.Marketplaces, chip)
					knownMarketplaces[marketplaceName] = struct{}{}
				}
			}
		}
	}

	// Back-fill the user's alias onto chips that came from the daemon (or were
	// built above without one). Keyed by canonical "name", so a marketplace
	// the user aliased keeps showing that alias even after a plugin install
	// flips its chip over to Claude CLI's global registry.
	if len(aliasByCanonical) > 0 {
		for i, m := range data.Marketplaces {
			var chip map[string]json.RawMessage
			if err := json.Unmarshal(m, &chip); err != nil {
				continue
			}
			if _, hasLabel := chip["label"]; hasLabel {
				continue
			}
			var name string
			if raw, ok := chip["name"]; ok {
				_ = json.Unmarshal(raw, &name)
			}
			alias := aliasByCanonical[name]
			if alias == "" {
				continue
			}
			labelRaw, err := json.Marshal(alias)
			if err != nil {
				continue
			}
			chip["label"] = labelRaw
			if reencoded, err := json.Marshal(chip); err == nil {
				data.Marketplaces[i] = reencoded
			}
		}
	}

	// Re-emit the envelope. Always non-nil arrays so the SPA's .filter() /
	// .map() on these fields stays safe; preserve "installed" verbatim
	// (daemon owns that truth) when present.
	if data.Available == nil {
		data.Available = []json.RawMessage{}
	}
	if data.Marketplaces == nil {
		data.Marketplaces = []json.RawMessage{}
	}
	out := map[string]any{
		"available":    data.Available,
		"marketplaces": data.Marketplaces,
	}
	if len(data.Installed) > 0 {
		out["installed"] = data.Installed
	} else {
		out["installed"] = []any{}
	}
	return json.Marshal(out)
}

// buildSidebarMarketplacePlugin converts one entry from a marketplace.json's
// plugins[] array into the MarketplacePlugin shape the daemon emits, so the
// merged response is type-uniform to the frontend. marketplaceName must be
// the canonical name Claude CLI will use after lazy-registering this source
// (i.e., marketplace.json's "name" field) so pluginIds match across the
// merge / install boundary. Returns (entry, true) on success; (nil, false)
// if the source entry is too malformed to surface.
func buildSidebarMarketplacePlugin(rawPlugin json.RawMessage, marketplaceName string) (json.RawMessage, bool) {
	var p struct {
		Name        string   `json:"name"`
		DisplayName string   `json:"displayName"`
		Description string   `json:"description"`
		Version     string   `json:"version"`
		Skills      []string `json:"skills"`
	}
	if err := json.Unmarshal(rawPlugin, &p); err != nil {
		return nil, false
	}
	name := strings.TrimSpace(p.Name)
	if name == "" {
		name = strings.TrimSpace(p.DisplayName)
	}
	if name == "" {
		return nil, false
	}
	skillNames := make([]string, 0, len(p.Skills))
	for _, sp := range p.Skills {
		sp = strings.TrimSpace(sp)
		if sp == "" {
			continue
		}
		// skills[] entries are relative paths like "./skills/iam-tool". Take
		// the basename so the UI shows the skill name, matching what the
		// daemon's Skills field carries from `claude plugin list --available`.
		base := path.Base(filepath.ToSlash(sp))
		if base != "." && base != "/" && base != "" {
			skillNames = append(skillNames, base)
		}
	}
	entry := map[string]any{
		"pluginId":        name + "@" + marketplaceName,
		"name":            name,
		"description":     strings.TrimSpace(p.Description),
		"marketplaceName": marketplaceName,
		"installed":       false,
		"version":         strings.TrimSpace(p.Version),
		"skills":          skillNames,
		"installedScopes": []any{},
	}
	out, err := json.Marshal(entry)
	if err != nil {
		return nil, false
	}
	return out, true
}
