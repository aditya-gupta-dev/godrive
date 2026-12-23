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

func TestResolveFolder(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		q, folder := r.FormValue("q"), `{"id":%q,"name":%q,"mimeType":"application/vnd.google-apps.folder"}`
		var files []string
		switch {
		case strings.Contains(q, "'Photos'") && strings.Contains(q, "'root' in parents"):
			files = []string{fmt.Sprintf(folder, "p", "Photos"), fmt.Sprintf(folder, "q", "photos")}
		case strings.Contains(q, "'2024'") && strings.Contains(q, "'p' in parents"):
			files = []string{fmt.Sprintf(folder, "y", "2024")}
		case strings.Contains(q, "'Twice'"):
			files = []string{fmt.Sprintf(folder, "1", "Twice"), fmt.Sprintf(folder, "2", "Twice")}
		}
		io.WriteString(w, `{"files":[`+strings.Join(files, ",")+`]}`)
	})
	for spec, want := range map[string]string{
		"": "root", "/": "root", "Photos/2024": "y", "/Photos/": "p", "Nope": "", "Twice": "",
		"https://drive.google.com/drive/u/0/folders/1a-B_c?usp=sharing": "1a-B_c",
	} {
		if got, err := c.ResolveFolder(context.Background(), spec); got != want || (err == nil) != (want != "") {
			t.Errorf("ResolveFolder(%q) = %q, %v; want %q", spec, got, err, want)
		}
	}
}
