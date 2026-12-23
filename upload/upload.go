// Package upload sends local files and folders to Google Drive, reporting
// progress as bytes leave and carrying on after dropped connections. It uses
// only the standard library; the *http.Client it is given must add the
// authorization.
//
//	plan, err := upload.Scan("photos", "notes.txt")
//	c := &upload.Client{HTTP: authorizedClient}
//	err = c.Run(ctx, plan, "root", func(p upload.Progress) { fmt.Println(p.Sent, "/", p.Total) })
package upload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	callTimeout = 60 * time.Second
	// finishTimeout covers draining buffers and Drive storing the file after
	// the last byte is handed over.
	finishTimeout = 5 * time.Minute
	// maxFailures is how many times in a row an upload may fail without
	// getting any further. With the default waits that is about four minutes.
	maxFailures = 10
)

// Client uploads to Google Drive.
type Client struct {
	HTTP         *http.Client
	BaseURL      string                          // optional; defaults to Google's
	StallTimeout time.Duration                   // optional; how long a silent connection is trusted, default 1 minute
	Backoff      func(attempt int) time.Duration // optional; the wait before each retry
}

// Error is an answer from Drive saying a request failed.
type Error struct {
	Status  int
	Reason  string
	Message string
}

func (e *Error) Error() string { return e.Message }

// Run uploads everything in plan to a Drive folder ("root" is My Drive). A file
// that fails does not stop the others; the returned error covers every failure.
//
// onProgress may be nil. It is called often, one call at a time but from
// different goroutines, so it should return quickly.
func (c *Client) Run(ctx context.Context, plan *Plan, folderID string, onProgress func(Progress)) error {
	t := &tracker{notify: onProgress, p: Progress{Total: plan.Bytes, Files: plan.Files}}
	ids := make([]string, len(plan.items))
	var failed []error
	for i, it := range plan.items {
		parent := folderID
		if it.parent >= 0 {
			parent = ids[it.parent]
		}
		if it.dir {
			id, err := c.mkdir(ctx, it.name, parent)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return errors.Join(append(failed, fmt.Errorf("creating folder %s: %w", it.name, err))...)
			}
			ids[i] = id
			continue
		}
		t.begin(it.name)
		err := c.file(ctx, it.path, it.name, parent, t)
		t.end(it.size, err == nil)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			failed = append(failed, fmt.Errorf("%s: %w", it.name, err))
			if hopeless(err) {
				break
			}
		}
	}
	return errors.Join(failed...)
}

// file uses Drive's resumable protocol: open a session, send the whole file in
// one request, and if that breaks, ask how much arrived and send the rest.
// Nothing shows up in Drive until the last byte is in.
func (c *Client) file(ctx context.Context, path, name, parentID string, t *tracker) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	size := info.Size()
	session, err := c.open(ctx, name, parentID, info)
	if err != nil {
		return err
	}

	var offset int64
	failures := 0
	for {
		err := c.send(ctx, session, f, offset, size, t)
		if err == nil {
			t.sent(size)
			return nil
		}
		// Find out what Drive has before sending more.
		for err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if now, serr := f.Stat(); serr != nil || now.Size() != size || !now.ModTime().Equal(info.ModTime()) {
				return errors.New("the file changed while it was being uploaded")
			}
			gone := sessionGone(err)
			if failures++; failures > maxFailures || !gone && !temporary(err) {
				return err
			}
			t.retrying()
			if werr := c.wait(ctx, failures-1); werr != nil {
				return werr
			}
			if gone {
				if session, err = c.open(ctx, name, parentID, info); err != nil {
					return err
				}
				offset = 0
				break
			}
			var received int64
			var complete bool
			if received, complete, err = c.received(ctx, session, size); err != nil {
				continue
			}
			if complete {
				t.sent(size)
				return nil
			}
			if received > offset {
				failures = 0
			}
			offset = received
		}
		t.sent(offset)
	}
}

// open starts an upload session and returns its address.
func (c *Client) open(ctx context.Context, name, parentID string, info fs.FileInfo) (string, error) {
	header := http.Header{"X-Upload-Content-Length": {strconv.FormatInt(info.Size(), 10)}}
	// Without a type, Drive works it out from the content.
	if t, _, err := mime.ParseMediaType(mime.TypeByExtension(filepath.Ext(name))); err == nil {
		header.Set("X-Upload-Content-Type", t)
	}
	var session string
	err := c.post(ctx, "/upload/drive/v3/files?uploadType=resumable&supportsAllDrives=true&fields=id", header, map[string]any{
		"name":         name,
		"parents":      []string{parentID},
		"modifiedTime": info.ModTime().UTC().Format(time.RFC3339),
	}, temporary, func(resp *http.Response) error {
		if session = resp.Header.Get("Location"); session == "" {
			return errors.New("Drive did not return an upload address")
		}
		return nil
	})
	return session, err
}

func (c *Client) mkdir(ctx context.Context, name, parentID string) (string, error) {
	var r struct{ ID string }
	// Repeating this after an unclear failure could create the folder twice.
	err := c.post(ctx, "/drive/v3/files?supportsAllDrives=true&fields=id", nil, map[string]any{
		"name":     name,
		"parents":  []string{parentID},
		"mimeType": "application/vnd.google-apps.folder",
	}, rateLimited, func(resp *http.Response) error { return json.NewDecoder(resp.Body).Decode(&r) })
	return r.ID, err
}

func (c *Client) post(ctx context.Context, path string, header http.Header, in any, retry func(error) bool, read func(*http.Response) error) error {
	base := c.BaseURL
	if base == "" {
		base = "https://www.googleapis.com"
	}
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	once := func() error {
		ctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewReader(body))
		if err != nil {
			return err
		}
		for k, v := range header {
			req.Header[k] = v
		}
		req.Header.Set("Content-Type", "application/json; charset=UTF-8")
		resp, err := c.HTTP.Do(req)
		if err != nil {
			return shorten(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			return readError(resp)
		}
		return read(resp)
	}
	for attempt := 0; ; attempt++ {
		err := once()
		if err == nil || ctx.Err() != nil || attempt >= 4 || !retry(err) {
			return err
		}
		if err := c.wait(ctx, attempt); err != nil {
			return err
		}
	}
}

// send uploads the file from offset to the end.
func (c *Client) send(parent context.Context, session string, f *os.File, offset, size int64, t *tracker) error {
	stall := c.StallTimeout
	if stall == 0 {
		stall = time.Minute
	}
	// A dead network can leave a request hanging for many minutes, so cancel it
	// when no data moves.
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	errStalled := errors.New("the connection stopped responding")
	watchdog := time.AfterFunc(stall, func() { cancel(errStalled) })
	defer watchdog.Stop()

	var body io.Reader = http.NoBody
	if size > offset {
		sent := offset
		body = &meteredReader{r: io.NewSectionReader(f, offset, size-offset), onRead: func(n int) {
			sent += int64(n)
			t.sent(sent)
			if sent < size {
				watchdog.Reset(stall)
			} else {
				watchdog.Reset(finishTimeout)
			}
		}}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, session, body)
	if err != nil {
		return err
	}
	req.ContentLength = size - offset
	if offset > 0 {
		req.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, size-1, size))
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		if context.Cause(ctx) == errStalled {
			return errStalled
		}
		return shorten(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusPermanentRedirect { // "resume incomplete" in this protocol
		return errors.New("Drive received only part of the file")
	}
	if resp.StatusCode/100 != 2 {
		return readError(resp)
	}
	return nil
}

// received asks how many bytes of an interrupted upload Drive already has.
func (c *Client) received(ctx context.Context, session string, size int64) (n int64, complete bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, session, http.NoBody)
	if err != nil {
		return 0, false, err
	}
	req.Header.Set("Content-Range", fmt.Sprintf("bytes */%d", size))
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, false, shorten(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 2 {
		return size, true, nil
	}
	if resp.StatusCode != http.StatusPermanentRedirect {
		return 0, false, readError(resp)
	}
	// "bytes=0-99" means 100 bytes arrived; no header means none did.
	_, last, ok := strings.Cut(resp.Header.Get("Range"), "-")
	if !ok {
		return 0, false, nil
	}
	end, err := strconv.ParseInt(last, 10, 64)
	if err != nil || end < 0 || end >= size-1 {
		return 0, false, fmt.Errorf("Drive sent an unexpected range %q", resp.Header.Get("Range"))
	}
	return end + 1, false, nil
}

func (c *Client) wait(ctx context.Context, attempt int) error {
	d := min(time.Second<<min(attempt, 5), 30*time.Second)
	if c.Backoff != nil {
		d = c.Backoff(attempt)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

type meteredReader struct {
	r      io.Reader
	onRead func(n int)
}

func (m *meteredReader) Read(p []byte) (int, error) {
	n, err := m.r.Read(p)
	if n > 0 {
		m.onRead(n)
	}
	return n, err
}

func rateLimited(err error) bool {
	var e *Error
	return errors.As(err, &e) && (e.Status == http.StatusTooManyRequests ||
		e.Reason == "rateLimitExceeded" || e.Reason == "userRateLimitExceeded")
}

// temporary reports whether trying again later could work.
func temporary(err error) bool {
	if refused(err) {
		return false
	}
	var disk *fs.PathError // reading the local file failed
	if errors.As(err, &disk) {
		return false
	}
	var e *Error
	if errors.As(err, &e) {
		return rateLimited(err) || e.Status == http.StatusRequestTimeout || e.Status >= 500
	}
	return true // the network failed before there was an answer
}

// refused recognizes errors from the HTTP client itself that say retrying is
// pointless, such as an expired sign-in, by their Permanent method.
func refused(err error) bool {
	var p interface{ Permanent() bool }
	return errors.As(err, &p) && p.Permanent()
}

// hopeless reports whether every other file would fail the same way.
func hopeless(err error) bool {
	var e *Error
	return refused(err) || errors.As(err, &e) &&
		(e.Status == http.StatusUnauthorized || e.Reason == "storageQuotaExceeded" || e.Reason == "accessNotConfigured")
}

func sessionGone(err error) bool {
	var e *Error
	return errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Status == http.StatusGone)
}

// shorten drops the long request URL that net/http puts in its errors.
func shorten(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err
	}
	return err
}

func readError(resp *http.Response) error {
	e := &Error{Status: resp.StatusCode, Message: "Google Drive answered " + strconv.Itoa(resp.StatusCode) + " " + http.StatusText(resp.StatusCode)}
	var body struct {
		Error struct {
			Message string
			Errors  []struct{ Reason string }
		}
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body) == nil {
		if body.Error.Message != "" {
			e.Message = body.Error.Message
		}
		if len(body.Error.Errors) > 0 {
			e.Reason = body.Error.Errors[0].Reason
		}
	}
	return e
}
