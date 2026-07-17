package server

// plugin_gc.go — server-side plugin garbage collection trigger.
//
// gcPluginsAllRuntimes computes the union of every agent's declared
// capabilities and fans req:gc_plugins out to all online runtimes so each
// daemon can remove pocket-installed plugins that no agent still needs.
// Fire-and-forget: failures are logged; the next agent mutation retries
// naturally.

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"sort"
	"time"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

const gcPluginsRPCTimeout = 5 * time.Minute

// agentCapabilitiesUnion queries every agent's capabilities column and returns
// the sorted, deduped union of all declared plugin IDs. Exported as a package-
// level unexported func so plugin_gc_test.go can exercise it against a real DB.
func agentCapabilitiesUnion(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT capabilities FROM agents`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	seen := map[string]bool{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			continue
		}
		for _, cap := range parseCapabilities(raw) {
			if cap != "" {
				seen[cap] = true
			}
		}
	}

	union := make([]string, 0, len(seen))
	for k := range seen {
		union = append(union, k)
	}
	sort.Strings(union)
	return union, nil
}

// gcPluginsAllRuntimes computes the union of every agent's capabilities and
// fans req:gc_plugins to all online runtimes. Fire-and-forget: failures are
// logged; the next agent mutation retries naturally.
func (s *Server) gcPluginsAllRuntimes(ctx context.Context) {
	keep, err := agentCapabilitiesUnion(ctx, s.db)
	if err != nil {
		slog.Error("plugin GC: failed to compute capabilities union", "err", err)
		return
	}

	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT id FROM runtimes`)
	if err != nil {
		slog.Error("plugin GC: failed to list runtimes", "err", err)
		return
	}
	defer func() { _ = rows.Close() }()

	var runtimeIDs []string
	for rows.Next() {
		var rid string
		if err := rows.Scan(&rid); err == nil {
			runtimeIDs = append(runtimeIDs, rid)
		}
	}

	for _, rid := range runtimeIDs {
		rpcCtx, cancel := context.WithTimeout(context.Background(), gcPluginsRPCTimeout)
		var resp json.RawMessage
		rpcErr := s.hub.RPCWithTimeout(rpcCtx, rid,
			protocol.TypeReqGCPlugins,
			protocol.ReqGCPlugins{Keep: keep},
			&resp, gcPluginsRPCTimeout)
		cancel()
		if rpcErr != nil {
			// Best-effort: offline or old-daemon runtimes log and move on.
			slog.Info("plugin GC: rpc failed (best-effort)",
				"runtime", rid, "err", rpcErr)
			continue
		}
		// Decode the response for per-runtime summary logging.
		var gcResp protocol.RespGCPlugins
		if len(resp) > 0 {
			_ = json.Unmarshal(resp, &gcResp)
		}
		slog.Info(
			"plugin GC: runtime result",
			"runtime", rid,
			"claude_removed", gcResp.ClaudeRemoved,
			"codex_removed", gcResp.CodexRemoved,
			"codex_skipped", gcResp.CodexSkipped,
			"errors", gcResp.Errors,
		)
	}
}
