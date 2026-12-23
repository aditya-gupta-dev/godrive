package download

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func serve(t *testing.T, h http.HandlerFunc) *Client {
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return &Client{HTTP: s.Client(), BaseURL: s.URL}
}

func TestSavesWithoutReplacing(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "new") })
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("old"), 0o644)
	var last Progress
	path, err := c.Run(context.Background(), File{ID: "1", Name: "a.txt"}, dir, func(p Progress) { last = p })
	if err != nil || path != filepath.Join(dir, "a (1).txt") {
		t.Fatalf("got %q, %v", path, err)
	}
	old, _ := os.ReadFile(filepath.Join(dir, "a.txt"))
	got, _ := os.ReadFile(path)
	if string(old) != "old" || string(got) != "new" || last != (Progress{3, 3}) {
		t.Errorf("old %q, new %q, progress %+v", old, got, last)
	}
}

func TestExportsGoogleFiles(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/drive/v3/files/1/export" || r.FormValue("mimeType") != "application/pdf" {
			t.Errorf("unexpected request %s", r.URL)
		}
	})
	path, err := c.Run(context.Background(), File{ID: "1", Name: "Plan", MIME: googlePrefix + "document"}, t.TempDir(), nil)
	if err != nil || filepath.Base(path) != "Plan.pdf" {
		t.Errorf("got %q, %v", path, err)
	}
	if _, err := c.Run(context.Background(), File{ID: "1", Name: "F", MIME: googlePrefix + "form"}, t.TempDir(), nil); err == nil {
		t.Error("a form cannot be exported, but no error came back")
	}
}

func TestBrokenDownloadLeavesNothing(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, "short")
	})
	dir := t.TempDir()
	if _, err := c.Run(context.Background(), File{ID: "1", Name: "a"}, dir, nil); err == nil {
		t.Error("no error for a truncated download")
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("left behind %v", left)
	}
}

func TestNamesStayInsideTheFolder(t *testing.T) {
	for in, want := range map[string]string{"../../etc/passwd": ".._.._etc_passwd", "..": "download", "": "download", "a\x1b[2J": "a_[2J", "ok.txt": "ok.txt"} {
		if got := localName(in); got != want {
			t.Errorf("localName(%q) = %q, want %q", in, got, want)
		}
	}
}
