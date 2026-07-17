package watcher

import (
	"strings"
	"text/template"
)

// render expands tmpl with the supplied vars. Empty tmpl returns empty.
// Parse errors fall back to the raw template — better to ship a literal
// "{{.title}}" through as task title than to swallow the watcher
// silently.
func render(tmpl string, vars map[string]string) string {
	if tmpl == "" {
		return ""
	}
	t, err := template.New("watcher").Option("missingkey=zero").Parse(tmpl)
	if err != nil {
		return tmpl
	}
	var b strings.Builder
	if err := t.Execute(&b, vars); err != nil {
		return tmpl
	}
	return b.String()
}
