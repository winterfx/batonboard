package watcher

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestGitHubFetchComposesQuery asserts the search query string, the
// auth header, and the item mapping. These three together are the
// adapter's full contract with GHE.
func TestGitHubFetchComposesQuery(t *testing.T) {
	var (
		seenQ    string
		seenAuth string
		seenPath string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenQ = r.URL.Query().Get("q")
		seenAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		// repository_url shape matches GHE's actual /api/v3/repos/... response.
		_, _ = w.Write([]byte(`{
			"items": [{
				"number": 42,
				"title": "fix flake in ci",
				"body": "see attached log",
				"html_url": "https://gh.example.com/example-org/foo/pull/42",
				"repository_url": "https://gh.example.com/api/v3/repos/example-org/foo",
				"updated_at": "2026-05-21T10:15:30Z",
				"user": {"login": "alice"}
			}]
		}`))
	}))
	defer srv.Close()

	res, err := fetchGitHub(context.Background(), srv.Client(),
		githubQuery{BaseURL: srv.URL, Org: "example-org"}, "tok-xyz", "2026-05-20T00:00:00Z")
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}

	if seenPath != "/api/v3/search/issues" {
		t.Errorf("path %q, want /api/v3/search/issues (GHE prefix)", seenPath)
	}
	if seenAuth != "Bearer tok-xyz" {
		t.Errorf("auth %q, want Bearer tok-xyz", seenAuth)
	}
	wantSubs := []string{
		"is:pr is:open",
		"review-requested:@me",
		"org:example-org",
		"updated:>=2026-05-20T00:00:00Z",
	}
	for _, s := range wantSubs {
		if !strings.Contains(seenQ, s) {
			t.Errorf("q missing %q\n got: %s", s, seenQ)
		}
	}

	if len(res.Items) != 1 {
		t.Fatalf("want 1 item, got %d", len(res.Items))
	}
	it := res.Items[0]
	if it.Key != "example-org/foo#42" {
		t.Errorf("key %q, want example-org/foo#42", it.Key)
	}
	if it.URL != "https://gh.example.com/example-org/foo/pull/42" {
		t.Errorf("url %q", it.URL)
	}
	if it.Title != "fix flake in ci" {
		t.Errorf("title %q", it.Title)
	}
	if it.Fields["pr_number"] != "42" || it.Fields["repo"] != "foo" ||
		it.Fields["org"] != "example-org" || it.Fields["author"] != "alice" {
		t.Errorf("fields %+v", it.Fields)
	}
	if res.NextCursor != "2026-05-21T10:15:30Z" {
		t.Errorf("cursor %q", res.NextCursor)
	}
}

// TestGitHubFetchAuthoredEvent: the authored event swaps the
// requested-reviewer qualifier for author:@me.
func TestGitHubFetchAuthoredEvent(t *testing.T) {
	var seenQ string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenQ = r.URL.Query().Get("q")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()

	_, err := fetchGitHub(context.Background(), srv.Client(),
		githubQuery{BaseURL: srv.URL, Org: "x", Event: eventAuthored}, "tok", "")
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if !strings.Contains(seenQ, "author:@me") {
		t.Errorf("q missing author:@me\n got: %s", seenQ)
	}
	if strings.Contains(seenQ, "review-requested:@me") {
		t.Errorf("authored query should not include review-requested:@me\n got: %s", seenQ)
	}
}

// TestParseGitHubQueryEvent: event defaults to review_requested and
// rejects unknown values.
func TestParseGitHubQueryEvent(t *testing.T) {
	def, err := parseGitHubQuery(`{"base_url":"https://x","org":"o"}`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if def.Event != eventReviewRequested {
		t.Errorf("default event = %q, want %q", def.Event, eventReviewRequested)
	}

	auth, err := parseGitHubQuery(`{"base_url":"https://x","org":"o","event":"authored"}`)
	if err != nil {
		t.Fatalf("parse authored: %v", err)
	}
	if auth.Event != eventAuthored {
		t.Errorf("event = %q, want %q", auth.Event, eventAuthored)
	}

	if _, err := parseGitHubQuery(`{"base_url":"https://x","org":"o","event":"bogus"}`); err == nil {
		t.Error("expected error on unknown event")
	}
}

// TestGitHubFetchNoCursorOmitsClause: bare-bones first run must not
// inject an empty `updated:>=` predicate (GH would reject it as
// invalid search syntax and the watcher would silently fail).
func TestGitHubFetchNoCursorOmitsClause(t *testing.T) {
	var seenQ string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenQ = r.URL.Query().Get("q")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()

	_, err := fetchGitHub(context.Background(), srv.Client(),
		githubQuery{BaseURL: srv.URL, Org: "x"}, "tok", "")
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if strings.Contains(seenQ, "updated:") {
		t.Errorf("first-run query should not include updated clause: %s", seenQ)
	}
}

func TestParseGitHubQuery(t *testing.T) {
	cases := []struct {
		in      string
		wantErr bool
	}{
		{`{"base_url":"https://gh.example.com","org":"o"}`, false},
		{`{"base_url":"https://gh.example.com/","org":"o"}`, false},
		{`{"base_url":"","org":"o"}`, true},
		{`{"base_url":"https://x","org":""}`, true},
		{`not json`, true},
	}
	for _, tc := range cases {
		_, err := parseGitHubQuery(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("parseGitHubQuery(%q) err=%v wantErr=%v", tc.in, err, tc.wantErr)
		}
	}
}

func TestGitHubFetchAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"bad token"}`))
	}))
	defer srv.Close()

	_, err := fetchGitHub(context.Background(), srv.Client(),
		githubQuery{BaseURL: srv.URL, Org: "x"}, "tok", "")
	if err == nil {
		t.Fatal("expected error on 401")
	}
}

func TestRepoFromAPIURL(t *testing.T) {
	cases := map[string]string{
		"https://api.github.com/repos/foo/bar":        "bar",
		"https://gh.example.com/api/v3/repos/foo/bar": "bar",
		"":           "",
		"nosegments": "nosegments",
	}
	for in, want := range cases {
		if got := repoFromAPIURL(in); got != want {
			t.Errorf("repoFromAPIURL(%q) = %q, want %q", in, got, want)
		}
	}
}
