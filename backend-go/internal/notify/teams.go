package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

var client = &http.Client{Timeout: 10 * time.Second}

// Mention is a reviewer to @mention in the card. Email is the user's
// UPN/email, used as the Teams mention id; Name is the display text
// (falls back to Email when empty).
//
// Note: @mentions only render on the newer Teams "Workflows" incoming
// webhook (Power Automate). The legacy Office 365 connector webhook
// silently ignores the msteams.entities block.
type Mention struct {
	Name  string
	Email string
}

// ReviewMessage shapes the "task ready for review" notification.
// Heading is the bold lead line; Title is the task title.
// Priority and OpenURL are optional — empty strings drop the
// corresponding card sections so a GitHub PR (no priority) doesn't
// render an empty "Priority:" row. Mentions, when non-empty, add a
// "Reviewers:" line that @mentions each reviewer.
type ReviewMessage struct {
	Heading  string
	Title    string
	Priority string // "high" | "medium" | "low" | ""
	OpenURL  string // dashboard deep-link to the task, optional
	Mentions []Mention
}

// SendTeams posts a review notification to a Teams incoming-webhook URL as an
// adaptive card.
func SendTeams(ctx context.Context, webhookURL string, m ReviewMessage) error {
	body := []map[string]any{
		{"type": "TextBlock", "weight": "Bolder", "size": "Medium", "text": m.Heading, "wrap": true},
		{"type": "TextBlock", "text": m.Title, "wrap": true},
	}
	if label := formatPriority(m.Priority); label != "" {
		body = append(body, map[string]any{
			"type":  "FactSet",
			"facts": []map[string]string{{"title": "Priority", "value": label}},
		})
	}
	card := map[string]any{
		"type":    "AdaptiveCard",
		"version": "1.4",
		"$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
		"body":    body,
	}
	// Reviewer @mentions: each needs a <at>name</at> token that appears
	// verbatim in both the visible TextBlock and the msteams.entities
	// list, with the email as the mention id. Built from one filtered set
	// so the visible tokens and the entities never diverge.
	if entities, tokens := mentionEntities(m.Mentions); len(entities) > 0 {
		body = append(body, map[string]any{
			"type": "TextBlock",
			"text": "Reviewers: " + strings.Join(tokens, ", "),
			"wrap": true,
		})
		card["body"] = body
		card["msteams"] = map[string]any{"entities": entities}
	}
	if m.OpenURL != "" {
		card["actions"] = []map[string]any{{
			"type":  "Action.OpenUrl",
			"title": "Open in Kanban",
			"url":   m.OpenURL,
		}}
	}
	content, _ := json.Marshal(card)
	envelope, _ := json.Marshal(map[string]any{
		"type": "message",
		"attachments": []map[string]any{{
			"contentType": "application/vnd.microsoft.card.adaptive",
			"contentUrl":  nil,
			"content":     string(content),
		}},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL, bytes.NewReader(envelope))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return fmt.Errorf("teams %d: %s", resp.StatusCode, body)
	}
	return nil
}

// mentionLabel is the display text for a mention — the name, or the
// email when no name is set.
func mentionLabel(m Mention) string {
	if strings.TrimSpace(m.Name) != "" {
		return m.Name
	}
	return m.Email
}

// mentionEntities builds the msteams.entities list and the matching
// visible <at>…</at> tokens from a single pass. Mentions without an email
// (no usable id) are dropped — a mention with no id won't resolve.
func mentionEntities(mentions []Mention) (entities []map[string]any, tokens []string) {
	for _, m := range mentions {
		if strings.TrimSpace(m.Email) == "" {
			continue
		}
		label := mentionLabel(m)
		tok := "<at>" + label + "</at>"
		tokens = append(tokens, tok)
		entities = append(entities, map[string]any{
			"type":      "mention",
			"text":      tok,
			"mentioned": map[string]any{"id": m.Email, "name": label},
		})
	}
	return entities, tokens
}

// formatPriority maps the internal 3-level enum to a display label
// with a coloured emoji so the badge reads at a glance even in
// Teams' compact card view.
func formatPriority(p string) string {
	switch p {
	case "high":
		return "🔴 High"
	case "medium":
		return "🟡 Medium"
	case "low":
		return "🟢 Low"
	}
	return ""
}
