package drive

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func serve(t *testing.T, h http.HandlerFunc) *Client {
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return &Client{HTTP: s.Client(), BaseURL: s.URL, Backoff: func(int) time.Duration { return 0 }}
}

func TestListReadsEveryPage(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("pageToken") == "" {
			io.WriteString(w, `{"nextPageToken":"2","files":[{"id":"1","name":"b.txt","size":"12","modifiedTime":"2026-01-02T03:04:05.000Z"}]}`)
			return
		}
		io.WriteString(w, `{"files":[{"id":"2","name":"Z","mimeType":"application/vnd.google-apps.folder"},
			{"id":"3","name":"A","mimeType":"application/vnd.google-apps.shortcut","shortcutDetails":{"targetId":"9","targetMimeType":"application/vnd.google-apps.document"}}]}`)
	})
	files, err := c.List(context.Background(), "root")
	if err != nil || len(files) != 3 {
		t.Fatalf("got %v, %v", files, err)
	}
	if !files[0].IsFolder() || files[2].Size != 12 || files[2].Modified.Year() != 2026 {
		t.Errorf("wrong order or details: %+v", files)
	}
	if s := files[1]; !s.Shortcut || s.ID != "3" || s.TargetID != "9" || s.Kind() != "Doc" {
		t.Errorf("shortcut read as %+v", s)
	}
}

func TestQueriesAreEscaped(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if want := `name contains 'it\'s \\ here' and trashed = false`; r.FormValue("q") != want {
			t.Errorf("query is %s", r.FormValue("q"))
		}
		io.WriteString(w, `{}`)
	})
	if _, _, err := c.Search(context.Background(), `it's \ here`); err != nil {
		t.Fatal(err)
	}
}

func TestSearchStopsAtTheLimit(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"nextPageToken":"x","files":[`+strings.TrimSuffix(strings.Repeat(`{"id":"1"},`, 300), ",")+`]}`)
	})
	files, more, err := c.Search(context.Background(), "a")
	if err != nil || len(files) != SearchLimit || !more {
		t.Errorf("got %d files, more %v, %v", len(files), more, err)
	}
}

func TestRetries(t *testing.T) {
	for _, tt := range []struct {
		status int
		body   string
		mkdir  bool
		calls  int
	}{
		{500, ``, false, 5},
		{500, ``, true, 1}, // may have worked, so repeating could make two folders
		{429, ``, true, 5},
		{403, `{"error":{"message":"slow down","errors":[{"reason":"userRateLimitExceeded"}]}}`, true, 5},
		{403, `{"error":{"message":"not yours","errors":[{"reason":"insufficientFilePermissions"}]}}`, false, 1},
	} {
		calls := 0
		c := serve(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(tt.status)
			io.WriteString(w, tt.body)
		})
		var err error
		if tt.mkdir {
			_, err = c.Mkdir(context.Background(), "a", "root")
		} else {
			_, err = c.List(context.Background(), "root")
		}
		if err == nil || calls != tt.calls {
			t.Errorf("%d %s: %d calls, want %d; error %v", tt.status, tt.body, calls, tt.calls, err)
		}
	}
}

func TestResolve(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("q")
		item := func(id, name, kind string) string {
			return fmt.Sprintf(`{"id":%q,"name":%q,"mimeType":"application/vnd.google-apps.%s"}`, id, name, kind)
		}
		var files []string
		switch {
		case r.URL.Path == "/drive/v3/files/1a-B_c":
			io.WriteString(w, item("1a-B_c", "Linked", "document"))
			return
		case strings.Contains(q, "'Photos'") && strings.Contains(q, "'root' in parents"):
			files = []string{item("p", "Photos", "folder"), item("q", "photos", "folder"), item("d", "Photos", "document")}
		case strings.Contains(q, "'2024'") && strings.Contains(q, "'p' in parents"):
			files = []string{item("y", "2024", "folder")}
		case strings.Contains(q, "'Twice'"):
			files = []string{item("1", "Twice", "folder"), item("2", "Twice", "folder")}
		case strings.Contains(q, "'note'"):
			files = []string{item("n", "Note", "document")}
		}
		io.WriteString(w, `{"files":[`+strings.Join(files, ",")+`]}`)
	})
	for spec, want := range map[string]string{
		"": "root", "/": "root", "Photos/2024": "y", "/Photos/2024/": "y", "note": "n", "note/x": "", "Nope": "", "Twice": "",
		"Photos": "", // a folder and a document
		"https://drive.google.com/drive/u/0/folders/1a-B_c?usp=sharing": "1a-B_c",
		"https://docs.google.com/document/d/1a-B_c/edit":                "1a-B_c",
		"https://drive.google.com/open?id=1a-B_c":                       "1a-B_c",
	} {
		if got, err := c.Resolve(context.Background(), spec); got.ID != want || (err == nil) != (want != "") {
			t.Errorf("Resolve(%q) = %q, %v; want %q", spec, got.ID, err, want)
		}
	}
}

func TestChanges(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.FormValue("pageToken") {
		case "1":
			io.WriteString(w, `{"nextPageToken":"2","changes":[{"fileId":"a","file":{"parents":["p"]}},{"changeType":"drive"}]}`)
		case "2":
			io.WriteString(w, `{"newStartPageToken":"3","changes":[{"fileId":"b","removed":true},{"fileId":"c","file":{"parents":["p"],"trashed":true}}]}`)
		}
	})
	first, next, more, err := c.Changes(context.Background(), "1")
	if err != nil || len(first) != 1 || first[0].Gone || first[0].Parents[0] != "p" || next != "2" || !more {
		t.Errorf("first page: %+v %q %v %v", first, next, more, err)
	}
	last, next, more, err := c.Changes(context.Background(), next)
	if err != nil || len(last) != 2 || !last[0].Gone || !last[1].Gone || next != "3" || more {
		t.Errorf("last page: %+v %q %v %v", last, next, more, err)
	}
}
