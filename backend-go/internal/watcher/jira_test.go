package watcher

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestJiraFetchComposesJQL asserts the user's JQL gets wrapped in
// parens, the cursor clause appended with `>=`, and the ORDER BY tail
// added. This is the contract the adapter has with ticketprovider —
// breaking it would silently double-emit or drop hits.
func TestJiraFetchComposesJQL(t *testing.T) {
	var seenJQL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenJQL = r.URL.Query().Get("jql")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"issues": [{
				"key":"OT-7",
				"fields":{
					"summary":"hello",
					"priority":{"name":"High"},
					"updated":"2026-05-21T10:15:30.000+0000"
				}
			}],
			"isLast": true
		}`))
	}))
	defer srv.Close()

	res, err := jiraSource{}.Fetch(context.Background(), FetchRequest{
		Query:  "assignee = currentUser() OR reporter = currentUser()",
		Cursor: "2026-05-21 10:00",
		Creds: Credentials{
			"base_url":  srv.URL,
			"email":     "a@b",
			"api_token": "tok",
		},
	})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}

	// Composed JQL must:
	//   - wrap user JQL in parens (so OR doesn't bind across AND)
	//   - append cursor with `>=` (>, not >, to dedup-and-tolerate)
	//   - end with ORDER BY updated ASC (so we walk forward in time)
	wantSubs := []string{
		`(assignee = currentUser() OR reporter = currentUser())`,
		`AND updated >= "2026-05-21 10:00"`,
		`ORDER BY updated ASC`,
	}
	for _, s := range wantSubs {
		if !strings.Contains(seenJQL, s) {
			t.Errorf("JQL missing %q\n got: %s", s, seenJQL)
		}
	}

	if len(res.Items) != 1 {
		t.Fatalf("want 1 item, got %d", len(res.Items))
	}
	it := res.Items[0]
	if it.Key != "OT-7" || it.Title != "hello" || it.Priority != "high" {
		t.Errorf("item mapping wrong: %+v", it)
	}
	wantURL := srv.URL + "/browse/OT-7"
	if it.URL != wantURL {
		t.Errorf("url %q, want %q", it.URL, wantURL)
	}
	if res.NextCursor != "2026-05-21 10:15" {
		t.Errorf("cursor %q, want 2026-05-21 10:15", res.NextCursor)
	}
}

// TestJiraFetchEmptyQueryRejected guards against accidentally firing a
// global `ORDER BY updated ASC` (Jira's default scope = ALL issues you
// can see), which would create dozens of unrelated tasks.
func TestJiraFetchEmptyQueryRejected(t *testing.T) {
	_, err := jiraSource{}.Fetch(context.Background(), FetchRequest{
		Query: "  ",
		Creds: Credentials{"base_url": "https://x", "email": "a@b", "api_token": "t"},
	})
	if err == nil {
		t.Fatal("expected empty-query error")
	}
}

func TestJiraFetchMissingCreds(t *testing.T) {
	_, err := jiraSource{}.Fetch(context.Background(), FetchRequest{
		Query: "project = OT",
		Creds: Credentials{},
	})
	if err == nil {
		t.Fatal("expected creds error")
	}
}

func TestIsoToJQLCursor(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"2026-05-21T10:15:30.123+0000", "2026-05-21 10:15"},
		{"2026-05-21T10:15:30+0800", "2026-05-21 02:15"}, // converted to UTC
		{"2026-05-21T10:15:30Z", "2026-05-21 10:15"},
		{"", ""},
		{"not-a-date", ""},
	}
	for _, tc := range cases {
		if got := isoToJQLCursor(tc.in); got != tc.want {
			t.Errorf("isoToJQLCursor(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestJiraCursorStaysWhenAllEmpty: when every issue lacks an Updated
// (e.g. wrong field selector), the adapter must not regress the cursor
// to "" — otherwise we'd re-fetch the universe next tick.
func TestJiraCursorStaysWhenAllEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"issues":[{"key":"OT-1","fields":{"summary":"x"}}],
			"isLast":true
		}`))
	}))
	defer srv.Close()

	res, err := jiraSource{}.Fetch(context.Background(), FetchRequest{
		Query:  "project = OT",
		Cursor: "2026-01-01 00:00",
		Creds: Credentials{
			"base_url": srv.URL, "email": "a@b", "api_token": "t",
		},
	})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if res.NextCursor != "2026-01-01 00:00" {
		t.Errorf("cursor regressed: %q", res.NextCursor)
	}
}
