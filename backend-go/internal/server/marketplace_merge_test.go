package server

import "testing"

func TestCloneURL(t *testing.T) {
	cases := map[string]string{
		// bare enterprise / github http(s) repo URLs get ".git" so Claude
		// clones instead of fetching the page as a manifest.
		"https://github.example.com/example-org/knowledge":           "https://github.example.com/example-org/knowledge.git",
		"https://github.com/trend-ai-taskforce/ai-skill-marketplace": "https://github.com/trend-ai-taskforce/ai-skill-marketplace.git",
		"http://example.com/o/r":                                     "http://example.com/o/r.git",
		// trailing slash trimmed before appending.
		"https://github.example.com/example-org/knowledge/": "https://github.example.com/example-org/knowledge.git",
		// already-.git and non-http forms untouched.
		"https://github.com/o/r.git": "https://github.com/o/r.git",
		"git@github.com:o/r.git":     "git@github.com:o/r.git",
		"ssh://git@host/o/r":         "ssh://git@host/o/r",
		"/Users/example/Developer/x": "/Users/example/Developer/x",
		"":                           "",
	}
	for in, want := range cases {
		if got := cloneURL(in); got != want {
			t.Errorf("cloneURL(%q) = %q, want %q", in, got, want)
		}
	}
}
