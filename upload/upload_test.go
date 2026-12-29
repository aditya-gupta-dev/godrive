package upload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type stored struct {
	Name, MimeType string
	Parents        []string
	data           []byte
	done           bool
}

// fakeDrive speaks the resumable protocol. fault may take over a data request.
type fakeDrive struct {
	*httptest.Server
	mu    sync.Mutex
	items map[string]*stored
	opens int
	puts  int
	fault func(n int, f *stored, w http.ResponseWriter, r *http.Request) bool
}

func newFake(t *testing.T) (*fakeDrive, *Client) {
	d := &fakeDrive{items: map[string]*stored{}}
	add := func(r *http.Request) string {
		f := &stored{}
		json.NewDecoder(r.Body).Decode(f)
		id := fmt.Sprintf("id%d", len(d.items)+1)
		d.items[id] = f
		return id
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /drive/v3/files", func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		fmt.Fprintf(w, `{"id":%q}`, add(r))
	})
	mux.HandleFunc("POST /upload/drive/v3/files", func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.opens++
		w.Header().Set("Location", d.URL+"/s/"+add(r))
	})
	mux.HandleFunc("PUT /s/{id}", func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		f := d.items[r.PathValue("id")]
		var from, to, size int
		cr := r.Header.Get("Content-Range")
		if strings.HasPrefix(cr, "bytes */") { // status query
			fmt.Sscanf(cr, "bytes */%d", &size)
			if !f.done {
				if len(f.data) > 0 {
					w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", len(f.data)-1))
				}
				w.WriteHeader(308)
			}
			return
		}
		d.puts++
		if d.fault != nil && d.fault(d.puts, f, w, r) {
			return
		}
		if cr != "" {
			fmt.Sscanf(cr, "bytes %d-%d/%d", &from, &to, &size)
		}
		if from != len(f.data) {
			t.Errorf("upload continued at %d, but %d bytes had arrived", from, len(f.data))
		}
		rest, _ := io.ReadAll(r.Body)
		f.data = append(f.data, rest...)
		f.done = true
	})
	d.Server = httptest.NewServer(mux)
	t.Cleanup(d.Close)
	return d, &Client{HTTP: d.Client(), BaseURL: d.URL, Backoff: func(int) time.Duration { return time.Millisecond }}
}

func (d *fakeDrive) named(name string) (string, *stored) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, f := range d.items {
		if f.Name == name && (f.done || f.MimeType != "") {
			return id, f
		}
	}
	return "", nil
}

func hangUp(w http.ResponseWriter) {
	conn, _, _ := w.(http.Hijacker).Hijack()
	conn.Close()
}

func write(t *testing.T, path string, data []byte) string {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func run(t *testing.T, c *Client, ctx context.Context, paths ...string) ([]Progress, error) {
	t.Helper()
	plan, err := Scan(paths...)
	if err != nil {
		t.Fatal(err)
	}
	var seen []Progress
	err = c.Run(ctx, plan, "root", func(p Progress) { seen = append(seen, p) })
	return seen, err
}

var big = bytes.Repeat([]byte("0123456789abcdef"), 1<<18) // 4 MiB

func TestResumesAfterDroppedConnection(t *testing.T) {
	d, c := newFake(t)
	d.fault = func(n int, f *stored, w http.ResponseWriter, r *http.Request) bool {
		if n > 2 {
			return false
		}
		part := make([]byte, 1<<20)
		io.ReadFull(r.Body, part)
		f.data = append(f.data, part...)
		hangUp(w)
		return true
	}
	seen, err := run(t, c, context.Background(), write(t, filepath.Join(t.TempDir(), "big.bin"), big))
	if err != nil {
		t.Fatal(err)
	}
	if _, f := d.named("big.bin"); f == nil || !bytes.Equal(f.data, big) {
		t.Fatal("the uploaded file differs from the original")
	}
	if d.opens != 1 || d.puts != 3 {
		t.Errorf("got %d sessions and %d requests, want 1 and 3", d.opens, d.puts)
	}
	retried := false
	for _, p := range seen {
		retried = retried || p.Retrying
	}
	if last := seen[len(seen)-1]; !retried || last.Sent != int64(len(big)) || last.FilesDone != 1 {
		t.Errorf("retry shown: %v, final progress: %+v", retried, last)
	}
	if len(seen) < 20 {
		t.Errorf("only %d progress updates for 4 MiB, so the bar would jump", len(seen))
	}
}

// The file arrived but the answer got lost: it must not be uploaded twice.
func TestLostAnswerDoesNotDuplicate(t *testing.T) {
	d, c := newFake(t)
	d.fault = func(n int, f *stored, w http.ResponseWriter, r *http.Request) bool {
		f.data, _ = io.ReadAll(r.Body)
		f.done = true
		hangUp(w)
		return true
	}
	if _, err := run(t, c, context.Background(), write(t, filepath.Join(t.TempDir(), "a"), big)); err != nil {
		t.Fatal(err)
	}
	if d.puts != 1 || len(d.items) != 1 {
		t.Errorf("got %d requests and %d files, want 1 and 1", d.puts, len(d.items))
	}
}

func TestExpiredSessionStartsAgain(t *testing.T) {
	d, c := newFake(t)
	d.fault = func(n int, f *stored, w http.ResponseWriter, r *http.Request) bool {
		if n == 1 {
			io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusNotFound)
		}
		return n == 1
	}
	if _, err := run(t, c, context.Background(), write(t, filepath.Join(t.TempDir(), "a"), big)); err != nil {
		t.Fatal(err)
	}
	if _, f := d.named("a"); d.opens != 2 || f == nil || !bytes.Equal(f.data, big) {
		t.Errorf("got %d sessions, want 2 and a complete file", d.opens)
	}
}

func TestStalledConnectionIsRetried(t *testing.T) {
	d, c := newFake(t)
	c.StallTimeout = 100 * time.Millisecond
	d.fault = func(n int, f *stored, w http.ResponseWriter, r *http.Request) bool {
		if n == 1 {
			time.Sleep(400 * time.Millisecond) // reads nothing, answers nothing
			hangUp(w)
		}
		return n == 1
	}
	// Bigger than the socket buffers, so sending really does block.
	data := bytes.Repeat(big, 6)
	if _, err := run(t, c, context.Background(), write(t, filepath.Join(t.TempDir(), "a"), data)); err != nil {
		t.Fatal(err)
	}
	if _, f := d.named("a"); f == nil || !bytes.Equal(f.data, data) {
		t.Error("the uploaded file differs from the original")
	}
}

func TestFolderKeepsStructure(t *testing.T) {
	d, c := newFake(t)
	dir := filepath.Join(t.TempDir(), "trip")
	write(t, filepath.Join(dir, "one.txt"), []byte("1"))
	write(t, filepath.Join(dir, "sub", "two.txt"), []byte("22"))
	write(t, filepath.Join(dir, "sub", "empty"), nil)
	if err := os.Symlink("one.txt", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	plan, err := Scan(dir)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Files != 3 || plan.Bytes != 3 || plan.Skipped != 1 {
		t.Errorf("plan is %+v", plan)
	}
	if err := c.Run(context.Background(), plan, "root", nil); err != nil {
		t.Fatal(err)
	}
	trip, top := d.named("trip")
	sub, inner := d.named("sub")
	if top == nil || inner == nil || top.Parents[0] != "root" || inner.Parents[0] != trip {
		t.Fatalf("folders are misplaced: %+v %+v", top, inner)
	}
	for name, parent := range map[string]string{"one.txt": trip, "two.txt": sub, "empty": sub} {
		if _, f := d.named(name); f == nil || f.Parents[0] != parent {
			t.Errorf("%s is missing or misplaced: %+v", name, f)
		}
	}
}

func TestScanTopLeavesOutSubfolders(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "one.txt"), []byte("1"))
	write(t, filepath.Join(dir, "sub", "deeper", "two.txt"), []byte("22"))
	plan, err := ScanTop(dir, filepath.Join(dir, "one.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.items) != 3 || plan.Files != 2 || plan.Bytes != 2 || plan.LeftOut != 1 {
		t.Errorf("plan is %+v", plan)
	}
}

func TestOneBadFileDoesNotStopTheRest(t *testing.T) {
	d, c := newFake(t)
	d.fault = func(n int, f *stored, w http.ResponseWriter, r *http.Request) bool {
		if f.Name == "bad" {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":{"message":"No thanks."}}`)
		}
		return f.Name == "bad"
	}
	dir := t.TempDir()
	_, err := run(t, c, context.Background(), write(t, filepath.Join(dir, "bad"), []byte("x")), write(t, filepath.Join(dir, "good"), []byte("y")))
	if err == nil || err.Error() != "bad: No thanks." {
		t.Errorf("error is %v", err)
	}
	if _, f := d.named("good"); f == nil {
		t.Error("the good file was not uploaded")
	}
}

type expired struct{}

func (expired) Error() string                                   { return "signed out" }
func (expired) Permanent() bool                                 { return true }
func (expired) RoundTrip(*http.Request) (*http.Response, error) { return nil, expired{} }

func TestPermanentErrorsAreNotRetried(t *testing.T) {
	waits := 0
	c := &Client{HTTP: &http.Client{Transport: expired{}}, Backoff: func(int) time.Duration { waits++; return 0 }}
	dir := t.TempDir()
	_, err := run(t, c, context.Background(), write(t, filepath.Join(dir, "a"), nil), write(t, filepath.Join(dir, "b"), nil))
	if !errors.Is(err, expired{}) || waits != 0 || strings.Contains(err.Error(), "\n") {
		t.Errorf("err %q after %d waits; want one error at once", err, waits)
	}
}

func TestCancel(t *testing.T) {
	d, c := newFake(t)
	ctx, cancel := context.WithCancel(context.Background())
	d.fault = func(n int, f *stored, w http.ResponseWriter, r *http.Request) bool {
		cancel()
		hangUp(w)
		return true
	}
	if _, err := run(t, c, ctx, write(t, filepath.Join(t.TempDir(), "a"), big)); !errors.Is(err, context.Canceled) {
		t.Errorf("error is %v", err)
	}
}
