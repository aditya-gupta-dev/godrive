// Package drivetest is an in-memory imitation of the Google Drive API, for
// testing programs that use Drive without an account or a network.
package drivetest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const folderMIME = "application/vnd.google-apps.folder"

// File is a stored file or folder.
type File struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	MIME     string    `json:"mimeType"`
	Parents  []string  `json:"parents"`
	Size     int64     `json:"size,string"`
	Modified time.Time `json:"modifiedTime"`
	Trashed  bool      `json:"trashed"`
	Shared   bool      `json:"-"`
	Content  []byte    `json:"-"`
}

// Server is the fake Drive. Use URL as the API's base address.
type Server struct {
	*httptest.Server
	// ByteRate limits upload speed, in bytes per second, when set.
	ByteRate int

	mu       sync.Mutex
	files    []*File
	sessions map[string]*File
	next     int
}

func New() *Server {
	s := &Server{sessions: map[string]*File{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /drive/v3/about", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{
			"user":         map[string]string{"emailAddress": "you@example.com"},
			"storageQuota": map[string]string{"limit": "16106127360", "usage": "6549825126"},
		})
	})
	mux.HandleFunc("GET /drive/v3/drives", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"drives": []any{}})
	})
	mux.HandleFunc("GET /drive/v3/files", s.list)
	mux.HandleFunc("POST /drive/v3/files", s.create)
	mux.HandleFunc("GET /drive/v3/files/{id}", s.get)
	mux.HandleFunc("GET /drive/v3/files/{id}/export", s.get)
	mux.HandleFunc("PATCH /drive/v3/files/{id}", s.update)
	mux.HandleFunc("POST /upload/drive/v3/files", s.openUpload)
	mux.HandleFunc("PUT /session/{id}", s.receive)
	s.Server = httptest.NewServer(mux)
	return s
}

// Add stores f, filling in an ID, and returns the ID.
func (s *Server) Add(f File) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.add(&f)
}

func (s *Server) add(f *File) string {
	if f.ID == "" {
		s.next++
		f.ID = fmt.Sprintf("id%d", s.next)
	}
	if f.Size == 0 {
		f.Size = int64(len(f.Content))
	}
	s.files = append(s.files, f)
	return f.ID
}

// Find returns a copy of the first file with this name.
func (s *Server) Find(name string) (File, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.files {
		if f.Name == name {
			return *f, true
		}
	}
	return File{}, false
}

var (
	inParent = regexp.MustCompile(`'([^']+)' in parents`)
	named    = regexp.MustCompile(`name (=|contains) '((?:[^'\\]|\\.)*)'`)
	unescape = strings.NewReplacer(`\\`, `\`, `\'`, `'`)
)

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := r.FormValue("q")
	found := []*File{}
	for _, f := range s.files {
		if f.Trashed || strings.Contains(q, "sharedWithMe = true") != f.Shared {
			continue
		}
		if m := inParent.FindStringSubmatch(q); m != nil && !slices.Contains(f.Parents, m[1]) {
			continue
		}
		if m := named.FindStringSubmatch(q); m != nil {
			want, have := strings.ToLower(unescape.Replace(m[2])), strings.ToLower(f.Name)
			if m[1] == "=" && have != want || m[1] == "contains" && !strings.Contains(have, want) {
				continue
			}
		}
		if strings.Contains(q, "mimeType = '"+folderMIME+"'") && f.MIME != folderMIME {
			continue
		}
		found = append(found, f)
	}
	reply(w, map[string]any{"files": found})
}

func (s *Server) find(w http.ResponseWriter, r *http.Request) *File {
	for _, f := range s.files {
		if f.ID == r.PathValue("id") {
			return f
		}
	}
	w.WriteHeader(http.StatusNotFound)
	fmt.Fprint(w, `{"error":{"message":"File not found.","errors":[{"reason":"notFound"}]}}`)
	return nil
}

func (s *Server) get(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.find(w, r)
	switch {
	case f == nil:
	case r.FormValue("alt") == "media" || strings.HasSuffix(r.URL.Path, "/export"):
		_, _ = w.Write(f.Content)
	default:
		reply(w, f)
	}
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := &File{Modified: time.Now()}
	_ = json.NewDecoder(r.Body).Decode(f)
	s.add(f)
	reply(w, f)
}

func (s *Server) update(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.find(w, r)
	if f == nil {
		return
	}
	_ = json.NewDecoder(r.Body).Decode(f)
	if add := r.FormValue("addParents"); add != "" {
		gone := strings.Split(r.FormValue("removeParents"), ",")
		f.Parents = slices.DeleteFunc(f.Parents, func(p string) bool { return slices.Contains(gone, p) })
		f.Parents = append(f.Parents, add)
	}
	reply(w, f)
}

func (s *Server) openUpload(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := &File{}
	_ = json.NewDecoder(r.Body).Decode(f)
	f.MIME = r.Header.Get("X-Upload-Content-Type")
	s.next++
	id := fmt.Sprintf("s%d", s.next)
	s.sessions[id] = f
	w.Header().Set("Location", s.URL+"/session/"+id)
}

// receive accepts a whole file in one request.
func (s *Server) receive(w http.ResponseWriter, r *http.Request) {
	var body io.Reader = r.Body
	if s.ByteRate > 0 {
		body = &slowReader{r.Body, s.ByteRate}
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.sessions[r.PathValue("id")]
	if f == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	f.Content = data
	s.add(f)
	reply(w, f)
}

type slowReader struct {
	r    io.Reader
	rate int
}

func (s *slowReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p[:min(len(p), max(1, s.rate/20))])
	time.Sleep(time.Duration(n) * time.Second / time.Duration(s.rate))
	return n, err
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
