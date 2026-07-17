// Package ticketprovider fetches issues from external trackers and shapes
// them into the batonboard task model. Currently only Jira Cloud is
// supported.
package ticketprovider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// JiraConfig holds credentials + the target Cloud site URL.
type JiraConfig struct {
	BaseURL  string
	Email    string
	APIToken string
	// HTTPClient overrides the default 30s-timeout client. Tests inject a
	// fake here; production uses the default.
	HTTPClient *http.Client
}

// Issue is the normalized shape a Jira issue takes on its way into the
// `tasks` table. Status is always "todo" — imported issues queue up for
// agent assignment, regardless of their state in Jira.
type Issue struct {
	Key         string
	Title       string
	Description string
	Priority    string // "high" | "medium" | "low"
	// Updated is the raw API "updated" timestamp (ISO 8601). Empty
	// when the field wasn't requested or wasn't present. The watcher
	// uses it as an incremental cursor; the import handler ignores it.
	Updated string
	// AssigneeEmail is the issue assignee's email, used to route the
	// imported task to a matching local user. Often empty on Jira Cloud
	// when the assignee hides their email (GDPR privacy), or when the
	// issue is unassigned — callers must tolerate "".
	AssigneeEmail string
}

// FetchJira pulls issues from /rest/api/3/search/jql using cursor pagination.
// Empty credentials return a configuration error so the handler can map it
// to a clean 400 instead of 502.
//
// Before the search loop, we hit /rest/api/3/myself to verify the API token
// is still valid. The /search/jql endpoint silently returns
// `{"issues":[],"isLast":true}` (HTTP 200) for invalid / expired credentials
// instead of 401, which is indistinguishable from a real empty result —
// see the verifyJiraAuth doc comment for details. Without this preflight
// the watcher would record a clean run for years after a token expires.
func FetchJira(ctx context.Context, cfg JiraConfig, jql string) ([]Issue, error) {
	if cfg.BaseURL == "" || cfg.Email == "" || cfg.APIToken == "" {
		return nil, fmt.Errorf("jira credentials not configured (set ATLASSIAN_DOMAIN, ATLASSIAN_EMAIL, ATLASSIAN_API_TOKEN)")
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	auth := base64.StdEncoding.EncodeToString([]byte(cfg.Email + ":" + cfg.APIToken))

	if err := verifyJiraAuth(ctx, cfg.BaseURL, auth, client); err != nil {
		return nil, err
	}

	const fields = "summary,description,priority,status,issuetype,updated,assignee"
	var (
		issues []Issue
		next   string
	)
	for {
		params := url.Values{}
		params.Set("jql", jql)
		params.Set("fields", fields)
		if next != "" {
			params.Set("nextPageToken", next)
		}
		u, err := buildJiraURL(cfg.BaseURL, params)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, fmt.Errorf("build jira request: %w", err)
		}
		req.Header.Set("Authorization", "Basic "+auth)
		req.Header.Set("Accept", "application/json")

		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("jira request: %w", err)
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("read jira body: %w", readErr)
		}
		if resp.StatusCode >= 400 {
			snippet := string(body)
			if len(snippet) > 200 {
				snippet = snippet[:200]
			}
			return nil, fmt.Errorf("jira api %d: %s", resp.StatusCode, snippet)
		}

		var page jiraPage
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("decode jira response: %w", err)
		}
		for _, raw := range page.Issues {
			issues = append(issues, mapIssue(raw))
		}
		if page.IsLast || page.NextPageToken == "" {
			break
		}
		next = page.NextPageToken
	}
	return issues, nil
}

// verifyJiraAuth hits /rest/api/3/myself with the same Basic auth header
// the search call will use. The endpoint returns 401 + a plain "Client
// must be authenticated" body when the token is invalid or expired,
// giving us a clear signal that /search/jql's empty-result behavior
// would have hidden. A 200 here doesn't *guarantee* search will succeed
// (could still be project-level perms), but it catches the common
// "token rotated, .env stale" case.
func verifyJiraAuth(ctx context.Context, baseURL, basicAuth string, client *http.Client) error {
	base, err := url.Parse(baseURL)
	if err != nil {
		return fmt.Errorf("invalid jira base url: %w", err)
	}
	base.Path = "/rest/api/3/myself"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.String(), nil)
	if err != nil {
		return fmt.Errorf("build jira auth check: %w", err)
	}
	req.Header.Set("Authorization", "Basic "+basicAuth)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("jira auth check: %w", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		snippet := strings.TrimSpace(string(body))
		if len(snippet) > 160 {
			snippet = snippet[:160]
		}
		return fmt.Errorf("jira credentials rejected (HTTP %d from /myself): %s — rotate ATLASSIAN_API_TOKEN and restart the server", resp.StatusCode, snippet)
	}
	if resp.StatusCode >= 400 {
		snippet := strings.TrimSpace(string(body))
		if len(snippet) > 160 {
			snippet = snippet[:160]
		}
		return fmt.Errorf("jira auth check failed (HTTP %d): %s", resp.StatusCode, snippet)
	}
	return nil
}

func buildJiraURL(baseURL string, q url.Values) (string, error) {
	base, err := url.Parse(baseURL)
	if err != nil {
		return "", fmt.Errorf("invalid jira base url: %w", err)
	}
	base.Path = "/rest/api/3/search/jql"
	base.RawQuery = q.Encode()
	return base.String(), nil
}

type jiraPage struct {
	Issues        []jiraIssue `json:"issues"`
	NextPageToken string      `json:"nextPageToken"`
	IsLast        bool        `json:"isLast"`
}

type jiraIssue struct {
	Key    string `json:"key"`
	Fields struct {
		Summary     string          `json:"summary"`
		Description json.RawMessage `json:"description"`
		Priority    *struct {
			Name string `json:"name"`
		} `json:"priority"`
		Updated  string `json:"updated"`
		Assignee *struct {
			EmailAddress string `json:"emailAddress"`
		} `json:"assignee"`
	} `json:"fields"`
}

// priorityMap collapses Jira's priority names into our 3-level enum so
// imported tasks slot cleanly into the existing kanban. Handles both
// standard Jira priorities (Highest/High/Medium/Low/Lowest) and
// PCT-style priorities (P1/P2/P3/P4).
var priorityMap = map[string]string{
	"highest":  "high",
	"high":     "high",
	"medium":   "medium",
	"low":      "low",
	"lowest":   "low",
	"critical": "high",
	"blocker":  "high",
	"minor":    "low",
	"trivial":  "low",
}

// priorityPrefixMap handles P-level schemes ("P1", "P2 - High", etc.),
// collapsing them into our 3-level enum. It must only ever yield
// high/medium/low — the tasks.priority CHECK rejects anything else, and an
// INSERT OR IGNORE then silently drops the whole imported row.
var priorityPrefixMap = map[string]string{
	"p1": "high",
	"p2": "high",
	"p3": "medium",
	"p4": "low",
	"p5": "low",
}

func mapIssue(iss jiraIssue) Issue {
	priorityName := "medium"
	if iss.Fields.Priority != nil {
		priorityName = strings.ToLower(iss.Fields.Priority.Name)
	}
	priority, ok := priorityMap[priorityName]
	if !ok {
		// Try prefix match for "p1 - critical", "p2 - high", etc.
		for prefix, p := range priorityPrefixMap {
			if strings.HasPrefix(priorityName, prefix) {
				priority = p
				ok = true
				break
			}
		}
		if !ok {
			priority = "medium"
		}
	}
	title := iss.Fields.Summary
	if title == "" {
		title = iss.Key
	}
	var assigneeEmail string
	if iss.Fields.Assignee != nil {
		assigneeEmail = strings.TrimSpace(iss.Fields.Assignee.EmailAddress)
	}
	return Issue{
		Key:           iss.Key,
		Title:         title,
		Description:   extractPlainText(iss.Fields.Description),
		Priority:      priority,
		Updated:       iss.Fields.Updated,
		AssigneeEmail: assigneeEmail,
	}
}

// extractPlainText walks ADF (Atlassian Document Format) JSON and returns the
// concatenated text nodes, capped at 2000 chars. Older Jira responses may
// return a plain string for description — handled by the first unmarshal.
func extractPlainText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil {
		return capLen(asString, 2000)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ""
	}
	var parts []string
	walkADF(doc, &parts)
	return capLen(strings.Join(parts, " "), 2000)
}

func walkADF(node any, out *[]string) {
	m, ok := node.(map[string]any)
	if !ok {
		return
	}
	if t, _ := m["type"].(string); t == "text" {
		if txt, ok := m["text"].(string); ok {
			*out = append(*out, txt)
		}
		return
	}
	if children, ok := m["content"].([]any); ok {
		for _, ch := range children {
			walkADF(ch, out)
		}
	}
}

func capLen(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
