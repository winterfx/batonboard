package watcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// githubSource watches one GitHub (or GitHub Enterprise) organisation
// for open PRs the authenticated user cares about. The `event` field
// selects which relationship to watch:
//
//	review_requested  PRs where you're a requested reviewer (default)
//	authored          PRs you opened yourself
//
// query (JSON, stored verbatim in watchers.query):
//
//	{"base_url":"https://github.example.com","org":"example-org","event":"authored"}
//
// `event` is optional and defaults to review_requested so watchers
// created before this field existed keep their original behaviour.
//
// Credentials:
//
//	token   personal access token with repo scope on the target host
//
// cursor  = ISO 8601 `updated_at` of the most recent hit observed; fed
// back to the search API as `updated:>=cursor` next tick. Re-emissions
// of the same PR are absorbed by idx_tasks_external dedup.
type githubSource struct{}

func (githubSource) Key() string { return "github" }

const (
	eventReviewRequested = "review_requested"
	eventAuthored        = "authored"
)

// ghEventQualifier maps a watcher event to its GitHub search qualifier.
var ghEventQualifier = map[string]string{
	eventReviewRequested: "review-requested:@me",
	eventAuthored:        "author:@me",
}

type githubQuery struct {
	BaseURL string `json:"base_url"`
	Org     string `json:"org"`
	Event   string `json:"event,omitempty"`
}

func (githubSource) Fetch(ctx context.Context, req FetchRequest) (FetchResult, error) {
	q, err := parseGitHubQuery(req.Query)
	if err != nil {
		return FetchResult{}, err
	}
	token := strings.TrimSpace(req.Creds["token"])
	if token == "" {
		return FetchResult{}, errors.New("github token not configured (GITHUB_TOKEN)")
	}

	client := &http.Client{Timeout: 30 * time.Second}
	return fetchGitHub(ctx, client, q, token, req.Cursor)
}

// fetchGitHub is split out so tests can inject an httptest.Client. The
// HTTP client is the one external dependency; everything else is pure
// transformation.
func fetchGitHub(ctx context.Context, client *http.Client, q githubQuery, token, cursor string) (FetchResult, error) {
	qualifier := ghEventQualifier[q.Event]
	if qualifier == "" {
		qualifier = ghEventQualifier[eventReviewRequested]
	}
	search := "is:pr is:open " + qualifier + " org:" + q.Org
	if cursor != "" {
		search += " updated:>=" + cursor
	}
	params := url.Values{}
	params.Set("q", search)
	params.Set("sort", "updated")
	params.Set("order", "asc")
	params.Set("per_page", "100")

	endpoint := q.BaseURL + "/api/v3/search/issues?" + params.Encode()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return FetchResult{}, fmt.Errorf("build github request: %w", err)
	}
	httpReq.Header.Set("Accept", "application/vnd.github+json")
	httpReq.Header.Set("Authorization", "Bearer "+token)
	httpReq.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := client.Do(httpReq)
	if err != nil {
		return FetchResult{}, fmt.Errorf("github request: %w", err)
	}
	body, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		return FetchResult{}, fmt.Errorf("read github body: %w", readErr)
	}
	if resp.StatusCode >= 400 {
		snippet := string(body)
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		return FetchResult{}, fmt.Errorf("github api %d: %s", resp.StatusCode, snippet)
	}

	var page ghSearchPage
	if err := json.Unmarshal(body, &page); err != nil {
		return FetchResult{}, fmt.Errorf("decode github response: %w", err)
	}

	items := make([]Item, 0, len(page.Items))
	maxCursor := cursor
	for _, hit := range page.Items {
		repo := repoFromAPIURL(hit.RepositoryURL)
		key := fmt.Sprintf("%s/%s#%d", q.Org, repo, hit.Number)
		items = append(items, Item{
			Key:         key,
			URL:         hit.HTMLURL,
			Title:       hit.Title,
			Description: capLen(hit.Body, 2000),
			Fields: map[string]string{
				"pr_number": strconv.Itoa(hit.Number),
				"repo":      repo,
				"org":       q.Org,
				"author":    hit.User.Login,
			},
		})
		if hit.UpdatedAt > maxCursor {
			maxCursor = hit.UpdatedAt
		}
	}
	return FetchResult{Items: items, NextCursor: maxCursor}, nil
}

type ghSearchPage struct {
	Items []ghHit `json:"items"`
}

type ghHit struct {
	Number        int    `json:"number"`
	Title         string `json:"title"`
	Body          string `json:"body"`
	HTMLURL       string `json:"html_url"`
	RepositoryURL string `json:"repository_url"`
	UpdatedAt     string `json:"updated_at"`
	User          struct {
		Login string `json:"login"`
	} `json:"user"`
}

// repoFromAPIURL takes a repository_url like
// "https://api.github.com/repos/foo/bar" (or, on GHE, ".../api/v3/repos/foo/bar")
// and returns "bar". Used to build human-readable task keys.
func repoFromAPIURL(s string) string {
	if i := strings.LastIndex(s, "/"); i >= 0 {
		return s[i+1:]
	}
	return s
}

func parseGitHubQuery(s string) (githubQuery, error) {
	var q githubQuery
	if err := json.Unmarshal([]byte(s), &q); err != nil {
		return q, errors.New("github query is not valid JSON")
	}
	q.BaseURL = strings.TrimRight(strings.TrimSpace(q.BaseURL), "/")
	q.Org = strings.TrimSpace(q.Org)
	if q.BaseURL == "" || q.Org == "" {
		return q, errors.New("github query needs base_url + org")
	}
	// Empty event = legacy watcher created before the field existed; keep
	// the original requested-reviewer behaviour.
	q.Event = strings.TrimSpace(q.Event)
	if q.Event == "" {
		q.Event = eventReviewRequested
	}
	if _, ok := ghEventQualifier[q.Event]; !ok {
		return q, fmt.Errorf("github query has unknown event %q", q.Event)
	}
	return q, nil
}

func capLen(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func init() { Register(githubSource{}) }
