// Package download saves Google Drive files to disk, converting Google Docs,
// Sheets and Slides on the way. It uses only the standard library; the
// *http.Client it is given must add the authorization.
//
//	c := &download.Client{HTTP: authorizedClient}
//	path, err := c.Run(ctx, download.File{ID: id, Name: "report.pdf"}, "/tmp", nil)
package download

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const googlePrefix = "application/vnd.google-apps."

// Google-format files have no bytes of their own and must be converted.
var exports = map[string]struct{ mime, ext string }{
	googlePrefix + "document":     {"application/pdf", ".pdf"},
	googlePrefix + "presentation": {"application/pdf", ".pdf"},
	googlePrefix + "spreadsheet":  {"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", ".xlsx"},
	googlePrefix + "drawing":      {"image/png", ".png"},
}

// File says what to download. MIME matters only for Google-format files.
type File struct {
	ID, Name, MIME string
}

// Progress is the state of a running download, in bytes. Total is 0 when Drive
// does not say how big the file is.
type Progress struct {
	Total, Received int64
}

// Client downloads from Google Drive.
type Client struct {
	HTTP         *http.Client
	BaseURL      string        // optional; defaults to Google's
	StallTimeout time.Duration // optional; how long a silent connection is trusted, default 1 minute
}

// Run saves file into the folder dir and returns the path it got. It never
// replaces an existing file. onProgress may be nil.
func (c *Client) Run(parent context.Context, file File, dir string, onProgress func(Progress)) (string, error) {
	base := c.BaseURL
	if base == "" {
		base = "https://www.googleapis.com"
	}
	name := localName(file.Name)
	address := base + "/drive/v3/files/" + url.PathEscape(file.ID)
	if kind, ok := strings.CutPrefix(file.MIME, googlePrefix); ok {
		to, ok := exports[file.MIME]
		if !ok {
			return "", fmt.Errorf("a Google %s can't be downloaded", kind)
		}
		if !strings.EqualFold(filepath.Ext(name), to.ext) {
			name += to.ext
		}
		address += "/export?mimeType=" + url.QueryEscape(to.mime)
	} else {
		address += "?alt=media&supportsAllDrives=true"
	}

	stall := c.StallTimeout
	if stall == 0 {
		stall = time.Minute
	}
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	errStalled := errors.New("the connection stopped responding")
	watchdog := time.AfterFunc(stall, func() { cancel(errStalled) })
	defer watchdog.Stop()
	explain := func(err error) error {
		var u *url.Error
		switch {
		case context.Cause(ctx) == errStalled:
			return errStalled
		case errors.As(err, &u): // drop the long request URL
			return u.Err
		}
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", explain(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", readError(resp)
	}

	// Download under a temporary name so a broken download never looks complete.
	tmp, err := os.CreateTemp(dir, ".download-*.part")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	p := Progress{Total: max(resp.ContentLength, 0)}
	_, err = io.Copy(tmp, readerFunc(func(b []byte) (int, error) {
		n, err := resp.Body.Read(b)
		if n > 0 {
			watchdog.Reset(stall)
			p.Received += int64(n)
			if onProgress != nil {
				onProgress(p)
			}
		}
		return n, err
	}))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", explain(err)
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil { // CreateTemp makes files private
		return "", err
	}
	dst, err := unusedPath(dir, name)
	if err != nil {
		return "", err
	}
	return dst, os.Rename(tmp.Name(), dst)
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// localName makes a Drive name safe to use as a single local file name. Drive
// allows anything in names, including slashes.
func localName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r < 0x20 || r == 0x7f {
			return '_'
		}
		return r
	}, name)
	if name == "" || name == "." || name == ".." {
		return "download"
	}
	return name
}

// unusedPath picks "name", or "name (1)" and so on when that is taken.
func unusedPath(dir, name string) (string, error) {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; ; i++ {
		path := filepath.Join(dir, name)
		if i > 0 {
			path = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		}
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			return path, nil
		} else if err != nil {
			return "", err
		}
	}
}

func readError(resp *http.Response) error {
	var body struct{ Error struct{ Message string } }
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body) == nil && body.Error.Message != "" {
		return errors.New(body.Error.Message)
	}
	return errors.New("Google Drive answered " + strconv.Itoa(resp.StatusCode) + " " + http.StatusText(resp.StatusCode))
}
