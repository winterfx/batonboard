package watcher

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/winterfx/batonboard/backend-go/internal/ticketprovider"
)

// jiraSource pulls issues from Jira Cloud.
//
// query  = raw JQL written by the user (e.g. `assignee = currentUser()
//
//	AND status != Done`). The adapter wraps it in parens before
//	appending the cursor clause so user-supplied OR isn't
//	accidentally captured by the AND.
//
// cursor = JQL-formatted "yyyy-MM-dd HH:mm" timestamp (UTC). We pick
//
//	minute granularity because Jira JQL drops seconds anyway,
//	and use `>=` not `>` so an update at the exact cursor minute
//	isn't dropped — re-emissions are absorbed by the existing
//	idx_tasks_external dedup index.
//
// Credentials keys (provided by cmd/server's CredsLoader):
//
//	base_url   ATLASSIAN_DOMAIN  (already normalised to full URL)
//	email      ATLASSIAN_EMAIL
//	api_token  ATLASSIAN_API_TOKEN
type jiraSource struct{}

func (jiraSource) Key() string { return "jira" }

// jqlCursorLayout is what Jira accepts in JQL date literals. The API
// returns ISO 8601 with timezone; we normalise to UTC at this
// resolution.
const jqlCursorLayout = "2006-01-02 15:04"

func (jiraSource) Fetch(ctx context.Context, req FetchRequest) (FetchResult, error) {
	base := strings.TrimSpace(req.Creds["base_url"])
	email := strings.TrimSpace(req.Creds["email"])
	token := strings.TrimSpace(req.Creds["api_token"])
	if base == "" || email == "" || token == "" {
		return FetchResult{}, errors.New("jira credentials not configured")
	}
	jql := strings.TrimSpace(req.Query)
	if jql == "" {
		return FetchResult{}, errors.New("jira query is empty")
	}
	full := fmt.Sprintf("(%s)", jql)
	if req.Cursor != "" {
		full += fmt.Sprintf(` AND updated >= "%s"`, req.Cursor)
	}
	full += " ORDER BY updated ASC"

	issues, err := ticketprovider.FetchJira(ctx, ticketprovider.JiraConfig{
		BaseURL:  base,
		Email:    email,
		APIToken: token,
	}, full)
	if err != nil {
		return FetchResult{}, err
	}

	browseBase := strings.TrimRight(base, "/")
	items := make([]Item, 0, len(issues))
	maxCursor := req.Cursor
	for _, is := range issues {
		items = append(items, Item{
			Key:         is.Key,
			URL:         browseBase + "/browse/" + is.Key,
			Title:       is.Title,
			Description: is.Description,
			Priority:    is.Priority,
			Fields: map[string]string{
				"jira_key":            is.Key,
				"jira_priority":       is.Priority,
				"jira_assignee_email": is.AssigneeEmail,
			},
		})
		if c := isoToJQLCursor(is.Updated); c != "" && c > maxCursor {
			maxCursor = c
		}
	}
	return FetchResult{Items: items, NextCursor: maxCursor}, nil
}

// isoToJQLCursor parses one of the timestamp shapes the Jira API
// returns and reformats to UTC "yyyy-MM-dd HH:mm". Returns empty when
// the input doesn't match any known layout — caller treats empty as
// "leave cursor unchanged".
func isoToJQLCursor(s string) string {
	if s == "" {
		return ""
	}
	layouts := []string{
		"2006-01-02T15:04:05.000-0700",
		"2006-01-02T15:04:05-0700",
		"2006-01-02T15:04:05.000Z",
		time.RFC3339,
		time.RFC3339Nano,
	}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC().Format(jqlCursorLayout)
		}
	}
	return ""
}

func init() { Register(jiraSource{}) }
