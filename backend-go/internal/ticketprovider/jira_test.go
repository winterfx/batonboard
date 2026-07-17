package ticketprovider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFetchJiraPaginates(t *testing.T) {
	page := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/rest/api/3/myself", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"accountId":"acc-1"}`))
	})
	mux.HandleFunc("/rest/api/3/search/jql", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got == "" {
			t.Errorf("missing auth header")
		}
		if r.URL.Query().Get("jql") == "" {
			t.Errorf("missing jql")
		}
		w.Header().Set("Content-Type", "application/json")
		page++
		switch page {
		case 1:
			_, _ = w.Write([]byte(`{
				"issues": [{"key":"OT-1","fields":{"summary":"first","priority":{"name":"High"}}}],
				"nextPageToken": "next",
				"isLast": false
			}`))
		case 2:
			_, _ = w.Write([]byte(`{
				"issues": [{"key":"OT-2","fields":{"summary":"second","priority":{"name":"Low"}}}],
				"isLast": true
			}`))
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	got, err := FetchJira(context.Background(), JiraConfig{
		BaseURL: srv.URL, Email: "a@b", APIToken: "tok", HTTPClient: srv.Client(),
	}, "project = OT")
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 issues, got %d", len(got))
	}
	if got[0].Key != "OT-1" || got[0].Title != "first" || got[0].Priority != "high" {
		t.Errorf("first issue wrong: %+v", got[0])
	}
	if got[1].Key != "OT-2" || got[1].Priority != "low" {
		t.Errorf("second issue wrong: %+v", got[1])
	}
}

func TestFetchJiraAssignee(t *testing.T) {
	var gotFields string
	mux := http.NewServeMux()
	mux.HandleFunc("/rest/api/3/myself", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"accountId":"acc-1"}`))
	})
	mux.HandleFunc("/rest/api/3/search/jql", func(w http.ResponseWriter, r *http.Request) {
		gotFields = r.URL.Query().Get("fields")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"issues": [
				{"key":"OT-1","fields":{"summary":"assigned","assignee":{"emailAddress":"dev@example.com"}}},
				{"key":"OT-2","fields":{"summary":"unassigned","assignee":null}}
			],
			"isLast": true
		}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	got, err := FetchJira(context.Background(), JiraConfig{
		BaseURL: srv.URL, Email: "a@b", APIToken: "tok", HTTPClient: srv.Client(),
	}, "project = OT")
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if !strings.Contains(gotFields, "assignee") {
		t.Errorf("fields param missing assignee: %q", gotFields)
	}
	if got[0].AssigneeEmail != "dev@example.com" {
		t.Errorf("want assignee email, got %q", got[0].AssigneeEmail)
	}
	if got[1].AssigneeEmail != "" {
		t.Errorf("unassigned issue should have empty email, got %q", got[1].AssigneeEmail)
	}
}

func TestFetchJiraMissingCreds(t *testing.T) {
	_, err := FetchJira(context.Background(), JiraConfig{BaseURL: "https://x.atlassian.net"}, "jql")
	if err == nil {
		t.Fatal("expected error for missing creds")
	}
}

func TestFetchJiraAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"errorMessages":["bad token"]}`))
	}))
	defer srv.Close()
	_, err := FetchJira(context.Background(), JiraConfig{
		BaseURL: srv.URL, Email: "a@b", APIToken: "tok", HTTPClient: srv.Client(),
	}, "jql")
	if err == nil {
		t.Fatal("expected error")
	}
}

// Mirrors the production silent-failure: /search/jql returns 200 with an
// empty array for invalid creds. The new /myself preflight must turn that
// into a loud error instead of "0 issues, all good."
func TestFetchJiraDetectsExpiredTokenViaMyself(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/rest/api/3/myself", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`Client must be authenticated to access this resource.`))
	})
	mux.HandleFunc("/rest/api/3/search/jql", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"issues":[],"isLast":true}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	_, err := FetchJira(context.Background(), JiraConfig{
		BaseURL: srv.URL, Email: "a@b", APIToken: "stale", HTTPClient: srv.Client(),
	}, "project = OT")
	if err == nil {
		t.Fatal("expected error when /myself returns 401")
	}
	if !strings.Contains(err.Error(), "credentials rejected") {
		t.Errorf("error should mention rejected creds, got: %v", err)
	}
}

func TestExtractPlainTextFromADF(t *testing.T) {
	adf := json.RawMessage(`{
		"type":"doc",
		"content":[
			{"type":"paragraph","content":[
				{"type":"text","text":"Hello"},
				{"type":"text","text":" world"}
			]}
		]
	}`)
	got := extractPlainText(adf)
	want := "Hello  world"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestExtractPlainTextFromString(t *testing.T) {
	got := extractPlainText(json.RawMessage(`"legacy plain string"`))
	if got != "legacy plain string" {
		t.Errorf("got %q", got)
	}
}

func TestPriorityMap(t *testing.T) {
	cases := []struct {
		jiraName string
		want     string
	}{
		{"Highest", "high"},
		{"High", "high"},
		{"Medium", "medium"},
		{"Low", "low"},
		{"Lowest", "low"},
		{"Unknown", "medium"},
		{"", "medium"},
		// P-level schemes must collapse to the 3-level enum — never "p3",
		// which the tasks.priority CHECK rejects (dropping the import).
		{"P1", "high"},
		{"P2", "high"},
		{"P3", "medium"},
		{"P4", "low"},
		{"P5", "low"},
		{"P1 - Critical", "high"},
		{"P2 - High", "high"},
		{"P4 - Low", "low"},
	}
	for _, tc := range cases {
		iss := jiraIssue{Key: "X-1"}
		if tc.jiraName != "" {
			iss.Fields.Priority = &struct {
				Name string `json:"name"`
			}{Name: tc.jiraName}
		}
		got := mapIssue(iss).Priority
		if got != tc.want {
			t.Errorf("Jira %q → got %q, want %q", tc.jiraName, got, tc.want)
		}
	}
}
