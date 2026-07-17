package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

const (
	fetchHistoryDefaultLimit = 5
	fetchHistoryMaxLimit     = 10
	// fetchHistoryCharCap bounds one response's rendered text so a page of
	// max-length entries can't blow up the caller's context.
	fetchHistoryCharCap = 8000
	// fetchHistoryTurnCap bounds calls per turn so a model can't page the
	// whole history back and defeat the baton's char-budget window.
	fetchHistoryTurnCap = 8
	// fetchMessageTurnCap bounds fetch_message calls per turn, counted
	// separately from fetch_history.
	fetchMessageTurnCap = 8
	// fetchHistoryRowScanCap bounds rows scanned per call — one rendered entry
	// can span many rows (a tool-heavy turn is one entry but dozens of
	// tool_use rows). A group split by this cap re-surfaces on the next page
	// as a same-author fragment, which reads fine.
	fetchHistoryRowScanCap = 200
)

// teamFetchHistory serves the fetch_history team tool: read-only, backwards-
// paged access to this conversation's transcript — the recovery path for
// content the baton's char-budget window elided. Unlike the baton it includes
// the caller's own rows (an explicit pull; also lets a fresh session recover
// the agent's past conclusions).
func (s *Server) teamFetchHistory(ctx context.Context, ref teamTurnRef, req protocol.ReqTeamCall) protocol.RespTeamCall {
	var args struct {
		Before string `json:"before"`
		Author string `json:"author"`
		Limit  int    `json:"limit"`
	}
	if len(req.Args) > 0 {
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return protocol.RespTeamCall{ToolError: `fetch_history expects {"before"?: "<cursor>", "author"?: "<name>", "limit"?: <n>}`}
		}
	}
	limit := args.Limit
	if limit <= 0 {
		limit = fetchHistoryDefaultLimit
	}
	if limit > fetchHistoryMaxLimit {
		limit = fetchHistoryMaxLimit
	}

	// Validate cursor and author before burning the per-turn budget, so a
	// correctable mistake doesn't cost a call.
	var beforeAt, beforeID string
	if args.Before != "" {
		var found bool
		beforeAt, beforeID, found = strings.Cut(args.Before, "|")
		if !found || beforeAt == "" || beforeID == "" {
			return protocol.RespTeamCall{ToolError: `invalid cursor — call again without "before" to start from the newest messages`}
		}
	}
	authorFilter := strings.TrimSpace(args.Author)
	var authorID string
	userOnly := false
	if authorFilter != "" {
		if strings.EqualFold(authorFilter, "user") {
			userOnly = true
		} else {
			authorID = s.resolveAgentByName(ctx, ref.userID, authorFilter)
			team := s.conversationTeam(ctx, ref.convID)
			if authorID == "" || (!team[authorID] && authorID != ref.agentID) {
				return protocol.RespTeamCall{ToolError: fmt.Sprintf(
					"no teammate named %q in this conversation — use list_teammates for names, or \"user\" for the user's messages", authorFilter,
				)}
			}
		}
	}

	allowed, ok := s.teamTok.claimFetch(req.Token)
	if !ok {
		return protocol.RespTeamCall{Error: "invalid or expired turn token"}
	}
	if !allowed {
		return protocol.RespTeamCall{ToolError: fmt.Sprintf(
			"fetch_history budget for this turn (%d calls) is exhausted — work with the context you already have", fetchHistoryTurnCap,
		)}
	}

	// Unlike the baton query this filters kinds in SQL: LIMIT must count only
	// renderable rows, and there is no delivery cursor whose advance depends
	// on seeing tool_result rows.
	q := `
		SELECT m.id, m.role, m.kind, m.content, m.name, m.meta, m.created_at,
		       aa.name AS author_name, ta.name AS target_name
		FROM conversation_messages m
		LEFT JOIN agents aa ON aa.id = m.author_agent_id
		LEFT JOIN agents ta ON ta.id = m.target_agent_id
		WHERE m.conversation_id = ?
		  AND m.role IN ('user','agent')
		  AND m.kind IN ('text','tool_use')`
	qArgs := []any{ref.convID}
	if beforeAt != "" {
		// Composite (created_at, id) cursor: RFC3339 strings collide within a
		// parallel stage, so a bare created_at bound would skip or repeat rows.
		// Expanded form instead of a row-value comparison — portable across
		// SQLite and MySQL and satisfiable by the (conversation_id, created_at)
		// index.
		q += ` AND (m.created_at < ? OR (m.created_at = ? AND m.id < ?))`
		qArgs = append(qArgs, beforeAt, beforeAt, beforeID)
	}
	if userOnly {
		q += ` AND m.role = 'user'`
	} else if authorID != "" {
		q += ` AND m.author_agent_id = ?`
		qArgs = append(qArgs, authorID)
	}
	q += ` ORDER BY m.created_at DESC, m.id DESC LIMIT ?`
	qArgs = append(qArgs, fetchHistoryRowScanCap)

	rows, err := s.db.QueryContext(ctx, q, qArgs...)
	if err != nil {
		return protocol.RespTeamCall{Error: "history query failed: " + err.Error()}
	}
	defer func() { _ = rows.Close() }()
	scanned, _ := scanTranscriptRows(rows)
	// Rows come newest-first (for the LIMIT); the renderer wants chronological.
	for i, j := 0, len(scanned)-1; i < j; i, j = i+1, j-1 {
		scanned[i], scanned[j] = scanned[j], scanned[i]
	}
	entries := renderTranscriptEntries(scanned)
	if len(entries) == 0 {
		return protocol.RespTeamCall{Result: "（没有更早的消息了）"}
	}

	// Render with the uniform per-entry cap (no newest-relaxation here: a
	// page's newest entry is an arbitrary point in history, not the baton's
	// load-bearing latest word), then keep the newest entries that fit both
	// the entry limit and the char cap (the newest always survives).
	rendered := make([]string, len(entries))
	for i, e := range entries {
		rendered[i] = e.render(maxBatonTextChar)
	}
	cut := len(entries) - 1
	used := len([]rune(rendered[len(entries)-1]))
	for i := len(entries) - 2; i >= 0; i-- {
		used += len([]rune(rendered[i]))
		if len(entries)-i > limit || used > fetchHistoryCharCap {
			break
		}
		cut = i
	}

	// More may exist when this page dropped entries, or when the row scan hit
	// its cap (older rows left unfetched).
	hasMore := cut > 0 || len(scanned) == fetchHistoryRowScanCap
	var b strings.Builder
	b.WriteString("[更早的会话记录（时间正序）:]\n")
	for _, line := range rendered[cut:] {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	if hasMore {
		fmt.Fprintf(&b, "（更早还有内容,继续可调 fetch_history,before=%q）", entries[cut].anchorAt+"|"+entries[cut].anchorID)
	} else {
		b.WriteString("（已到会话开头）")
	}
	return protocol.RespTeamCall{Result: b.String()}
}

// teamFetchMessage serves the fetch_message team tool: the full, untruncated
// text behind one truncation annotation. For an agent row this is the whole
// turn's text (a turn streams as multiple rows and the annotation cites the
// first); for a user row, the single message. Only user/agent text rows are
// readable; tool_use/tool_result/error rows are not (matching the render
// filter). The not-found and not-readable cases share one error so ids can't
// be used to probe row kinds.
func (s *Server) teamFetchMessage(ctx context.Context, ref teamTurnRef, req protocol.ReqTeamCall) protocol.RespTeamCall {
	var args struct {
		ID string `json:"id"`
	}
	if len(req.Args) > 0 {
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return protocol.RespTeamCall{ToolError: `fetch_message expects {"id": "<message id>"}`}
		}
	}
	args.ID = strings.TrimSpace(args.ID)
	if args.ID == "" {
		return protocol.RespTeamCall{ToolError: "id is required — use the id cited by a truncated entry"}
	}
	allowed, ok := s.teamTok.claimFetchMessage(req.Token)
	if !ok {
		return protocol.RespTeamCall{Error: "invalid or expired turn token"}
	}
	if !allowed {
		return protocol.RespTeamCall{ToolError: fmt.Sprintf(
			"fetch_message budget for this turn (%d calls) is exhausted — work with the context you already have", fetchMessageTurnCap,
		)}
	}
	var role, content, createdAt string
	var turnID sql.NullString
	var authorName sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT m.role, m.content, m.created_at, m.turn_id, aa.name
		FROM conversation_messages m
		LEFT JOIN agents aa ON aa.id = m.author_agent_id
		WHERE m.id = ? AND m.conversation_id = ?
		  AND m.role IN ('user','agent') AND m.kind = 'text'`,
		args.ID, ref.convID).Scan(&role, &content, &createdAt, &turnID, &authorName)
	if err != nil {
		return protocol.RespTeamCall{ToolError: "message not found or not readable"}
	}
	// An agent turn streams as MULTIPLE text rows, and the truncation
	// annotation cites the turn's first row — so "the full message" is the
	// whole turn, not one row. Reassemble via turn_id (rows from before the
	// turn_id column stay single-row: better partial than an error).
	if role == "agent" && turnID.String != "" {
		if full := s.turnText(ctx, ref.convID, turnID.String); full != "" {
			content = full
		}
	}
	author := authorName.String
	switch {
	case role == "user":
		author = "你"
	case author == "":
		author = "agent"
	default:
		author = "@" + author
	}
	return protocol.RespTeamCall{Result: fmt.Sprintf("[%s 于 %s 的完整消息:]\n%s", author, createdAt, content)}
}

// turnText concatenates every text row of one turn in stream order — the
// same joining renderTranscriptEntries applies when it builds the entry the
// truncation annotation came from.
func (s *Server) turnText(ctx context.Context, convID, turnID string) string {
	rows, err := s.db.QueryContext(ctx, `
		SELECT content FROM conversation_messages
		WHERE conversation_id = ? AND turn_id = ? AND role = 'agent' AND kind = 'text'
		ORDER BY created_at, id`, convID, turnID)
	if err != nil {
		return ""
	}
	defer func() { _ = rows.Close() }()
	var b strings.Builder
	for rows.Next() {
		var c string
		if rows.Scan(&c) != nil {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(c)
	}
	return b.String()
}
