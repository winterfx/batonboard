package connstore

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSetListValuesDelete(t *testing.T) {
	s := New(t.TempDir())
	if err := s.Set("JIRA_TOKEN", "secret-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("GRAFANA_KEY", "secret-2"); err != nil {
		t.Fatal(err)
	}

	entries := s.List()
	if len(entries) != 2 || entries[0].Name != "GRAFANA_KEY" || entries[1].Name != "JIRA_TOKEN" {
		t.Fatalf("list mismatch: %+v", entries)
	}
	if entries[0].UpdatedAt == "" {
		t.Error("expected updated_at stamp")
	}

	values := s.Values()
	if values["JIRA_TOKEN"] != "secret-1" || values["GRAFANA_KEY"] != "secret-2" {
		t.Fatalf("values mismatch: %v", values)
	}

	if err := s.Delete("JIRA_TOKEN"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("JIRA_TOKEN"); err != nil {
		t.Errorf("delete should be idempotent: %v", err)
	}
	if got := s.Names(); len(got) != 1 || got[0] != "GRAFANA_KEY" {
		t.Fatalf("names after delete: %v", got)
	}
}

func TestFilePermissions(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	if err := s.Set("K", "v"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, "connectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("store must be 0600, got %v", fi.Mode().Perm())
	}
}

func TestValidation(t *testing.T) {
	s := New(t.TempDir())
	if err := s.Set("bad name", "v"); err == nil {
		t.Error("space in name should be rejected")
	}
	if err := s.Set("OK_NAME", ""); err == nil {
		t.Error("empty value should be rejected")
	}
	if err := s.Delete("bad;name"); err == nil {
		t.Error("invalid delete name should be rejected")
	}
}

func TestMissingFileReadsEmpty(t *testing.T) {
	s := New(t.TempDir())
	if len(s.List()) != 0 || len(s.Values()) != 0 {
		t.Error("missing file should read as empty store")
	}
}
