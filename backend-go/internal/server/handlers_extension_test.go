package server

import (
	"archive/zip"
	"bytes"
	"io"
	"strings"
	"testing"
	"testing/fstest"
)

func TestBuildExtensionZip(t *testing.T) {
	src := fstest.MapFS{
		"manifest.json":         {Data: []byte(`{"name":"x"}`)},
		"config.js":             {Data: []byte(`window.OK_SERVER_URL = 'http://localhost:8787'`)},
		"vendor/Readability.js": {Data: []byte(`function Readability(){}`)},
	}
	// Includes a base path (e.g. /kanban): the extension must hit the app under
	// its prefix, so config.js must preserve the full URL, not just the origin.
	cfg := generateExtensionConfig("https://kanban.example.com/kanban")

	buf, err := buildExtensionZip(src, cfg)
	if err != nil {
		t.Fatalf("buildExtensionZip: %v", err)
	}

	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}

	got := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open %s: %v", f.Name, err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		got[f.Name] = string(b)
	}

	// Every entry is under the single top-level folder.
	for name := range got {
		if !strings.HasPrefix(name, extZipFolder+"/") {
			t.Fatalf("entry %q not under %q", name, extZipFolder)
		}
	}

	// config.js is replaced with the generated content pointing at the server,
	// base path included.
	conf := got[extZipFolder+"/config.js"]
	if !strings.Contains(conf, "https://kanban.example.com/kanban") {
		t.Fatalf("config.js not rewritten with full server url (incl. base path), got: %q", conf)
	}
	if strings.Contains(conf, "localhost:8787") {
		t.Fatalf("config.js still has the original localhost url: %q", conf)
	}

	// Other files are copied verbatim.
	if got[extZipFolder+"/manifest.json"] != `{"name":"x"}` {
		t.Fatalf("manifest.json not preserved: %q", got[extZipFolder+"/manifest.json"])
	}
	if got[extZipFolder+"/vendor/Readability.js"] != `function Readability(){}` {
		t.Fatalf("nested file not preserved: %q", got[extZipFolder+"/vendor/Readability.js"])
	}
}
