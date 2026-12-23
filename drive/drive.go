// Package drive browses and organizes files in Google Drive. It uses only the
// standard library; the *http.Client it is given must add the authorization.
//
//	c := &drive.Client{HTTP: authorizedClient}
//	files, err := c.List(ctx, drive.RootID)
package drive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// RootID is Drive's alias for the top of My Drive.
	RootID = "root"
	// FolderMIME is the type Drive gives folders.
	FolderMIME = googlePrefix + "folder"
	// SearchLimit caps how many matches Search returns.
	SearchLimit = 500

	googlePrefix = "application/vnd.google-apps."
	shortcutMIME = googlePrefix + "shortcut"
	callTimeout  = 60 * time.Second
	maxRetries   = 4
)

// File is a file or folder in Drive. For a shortcut, TargetID and MIME describe
// what it points to, while ID is the shortcut itself.
type File struct {
	ID       string
	TargetID string
	Name     string
	MIME     string
	Size     int64
	Modified time.Time
	Shortcut bool
}

func (f File) IsFolder() bool { return f.MIME == FolderMIME }

// Kind is a short label for Google-format files such as "Doc", or "" for
// everything else.
func (f File) Kind() string {
	k, ok := strings.CutPrefix(f.MIME, googlePrefix)
	if !ok || k == "" || f.IsFolder() {
		return ""
	}
	switch k {
	case "document":
		return "Doc"
	case "spreadsheet":
		return "Sheet"
	case "presentation":
		return "Slides"
	}
	return strings.ToUpper(k[:1]) + k[1:]
}

// Client talks to Drive on behalf of one user.
type Client struct {
	HTTP    *http.Client
	BaseURL string                          // optional; defaults to Google's
	Backoff func(attempt int) time.Duration // optional; the wait before each retry
}

// Error is an answer from Drive saying a request failed.
type Error struct {
	Status  int
	Reason  string
	Message string
}

func (e *Error) Error() string { return e.Message }

// Account describes the signed-in user.
type Account struct {
	Email string
	Used  int64
	Limit int64 // 0 when storage is unlimited
}

func (c *Client) Account(ctx context.Context) (Account, error) {
	var r struct {
		User         struct{ EmailAddress string }
		StorageQuota struct {
			Limit, Usage int64 `json:",string"`
		}
	}
	err := c.do(ctx, http.MethodGet, "/about", url.Values{"fields": {"user(emailAddress),storageQuota(limit,usage)"}}, nil, &r)
	return Account{Email: r.User.EmailAddress, Used: r.StorageQuota.Usage, Limit: r.StorageQuota.Limit}, err
}

// List returns everything in a folder, folders first.
func (c *Client) List(ctx context.Context, folderID string) ([]File, error) {
	files, _, err := c.query(ctx, quote(folderID)+" in parents and trashed = false", "user", 0)
	return files, err
}

// SharedWithMe returns the items other people have shared with the user.
func (c *Client) SharedWithMe(ctx context.Context) ([]File, error) {
	files, _, err := c.query(ctx, "sharedWithMe = true and trashed = false", "user", 0)
	return files, err
}

// Search finds files by name. more is true when there were over SearchLimit.
func (c *Client) Search(ctx context.Context, text string) (files []File, more bool, err error) {
	return c.query(ctx, "name contains "+quote(text)+" and trashed = false", "allDrives", SearchLimit)
}

// SharedDrives returns the shared drives as folders.
func (c *Client) SharedDrives(ctx context.Context) ([]File, error) {
	var out []File
	q := url.Values{"pageSize": {"100"}, "fields": {"nextPageToken,drives(id,name)"}}
	for {
		var r struct {
			NextPageToken string
			Drives        []struct{ ID, Name string }
		}
		if err := c.do(ctx, http.MethodGet, "/drives", q, nil, &r); err != nil {
			return nil, err
		}
		for _, d := range r.Drives {
			out = append(out, File{ID: d.ID, TargetID: d.ID, Name: d.Name, MIME: FolderMIME})
		}
		if r.NextPageToken == "" {
			sortFiles(out)
			return out, nil
		}
		q.Set("pageToken", r.NextPageToken)
	}
}

func (c *Client) query(ctx context.Context, q, corpora string, limit int) (out []File, more bool, err error) {
	v := url.Values{
		"q":                         {q},
		"corpora":                   {corpora},
		"pageSize":                  {"1000"},
		"supportsAllDrives":         {"true"},
		"includeItemsFromAllDrives": {"true"},
		"fields":                    {"nextPageToken,files(id,name,mimeType,size,modifiedTime,shortcutDetails(targetId,targetMimeType))"},
	}
	for {
		var r struct {
			NextPageToken string
			Files         []struct {
				ID, Name, MimeType string
				Size               int64 `json:",string"`
				ModifiedTime       time.Time
				ShortcutDetails    struct{ TargetID, TargetMimeType string }
			}
		}
		if err := c.do(ctx, http.MethodGet, "/files", v, nil, &r); err != nil {
			return nil, false, err
		}
		for _, f := range r.Files {
			file := File{ID: f.ID, TargetID: f.ID, Name: f.Name, MIME: f.MimeType, Size: f.Size, Modified: f.ModifiedTime}
			if f.MimeType == shortcutMIME && f.ShortcutDetails.TargetID != "" {
				file.Shortcut, file.TargetID, file.MIME = true, f.ShortcutDetails.TargetID, f.ShortcutDetails.TargetMimeType
			}
			out = append(out, file)
		}
		full := limit > 0 && len(out) >= limit
		if full {
			more = len(out) > limit || r.NextPageToken != ""
			out = out[:limit]
		}
		if full || r.NextPageToken == "" {
			sortFiles(out)
			return out, more, nil
		}
		v.Set("pageToken", r.NextPageToken)
	}
}

func sortFiles(files []File) {
	slices.SortStableFunc(files, func(a, b File) int {
		if a.IsFolder() != b.IsFolder() {
			if a.IsFolder() {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
}

// quote makes s a string literal in Drive's query language.
func quote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

func editParams() url.Values {
	return url.Values{"supportsAllDrives": {"true"}, "fields": {"id"}}
}

// Mkdir creates a folder and returns its ID.
func (c *Client) Mkdir(ctx context.Context, name, parentID string) (string, error) {
	var r struct{ ID string }
	body := map[string]any{"name": name, "mimeType": FolderMIME, "parents": []string{parentID}}
	err := c.do(ctx, http.MethodPost, "/files", editParams(), body, &r)
	return r.ID, err
}

func (c *Client) Rename(ctx context.Context, id, name string) error {
	return c.do(ctx, http.MethodPatch, "/files/"+url.PathEscape(id), editParams(), map[string]any{"name": name}, nil)
}

// Trash moves an item to Drive's trash, from where it can be restored for 30 days.
func (c *Client) Trash(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPatch, "/files/"+url.PathEscape(id), editParams(), map[string]any{"trashed": true}, nil)
}

// Move takes an item out of its current folder and puts it in destID.
func (c *Client) Move(ctx context.Context, id, destID string) error {
	path := "/files/" + url.PathEscape(id)
	var r struct{ Parents []string }
	err := c.do(ctx, http.MethodGet, path, url.Values{"supportsAllDrives": {"true"}, "fields": {"parents"}}, nil, &r)
	if err != nil {
		return err
	}
	q := editParams()
	q.Set("addParents", destID)
	if len(r.Parents) > 0 {
		q.Set("removeParents", strings.Join(r.Parents, ","))
	}
	return c.do(ctx, http.MethodPatch, path, q, map[string]any{}, nil)
}

var folderLink = regexp.MustCompile(`^https?://drive\.google\.com/.*/folders/([\w-]+)`)

// ResolveFolder turns a My Drive path such as "Photos/2024", or a folder link
// copied from Drive's website, into a folder ID.
func (c *Client) ResolveFolder(ctx context.Context, spec string) (string, error) {
	if m := folderLink.FindStringSubmatch(spec); m != nil {
		return m[1], nil
	}
	id, seen := RootID, "My Drive"
	for part := range strings.SplitSeq(spec, "/") {
		if part == "" {
			continue
		}
		q := fmt.Sprintf("name = %s and mimeType = %s and %s in parents and trashed = false", quote(part), quote(FolderMIME), quote(id))
		found, _, err := c.query(ctx, q, "user", 0)
		if err != nil {
			return "", err
		}
		// In case Drive matched loosely, prefer names that are exactly the same.
		if exact := slices.DeleteFunc(slices.Clone(found), func(f File) bool { return f.Name != part }); len(exact) > 0 {
			found = exact
		}
		switch len(found) {
		case 0:
			return "", fmt.Errorf("there is no folder %q in %s", part, seen)
		case 1:
			id, seen = found[0].ID, seen+"/"+found[0].Name
		default:
			return "", fmt.Errorf("there are %d folders named %q in %s; use the folder's link from drive.google.com instead", len(found), part, seen)
		}
	}
	return id, nil
}

// do sends one API request, retrying temporary failures.
func (c *Client) do(ctx context.Context, method, path string, q url.Values, in, out any) error {
	base := c.BaseURL
	if base == "" {
		base = "https://www.googleapis.com"
	}
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	for attempt := 0; ; attempt++ {
		err := c.once(ctx, method, base+"/drive/v3"+path+"?"+q.Encode(), body, out)
		if err == nil || ctx.Err() != nil || attempt >= maxRetries || !retry(err, method != http.MethodPost) {
			return err
		}
		wait := time.Second << attempt
		if c.Backoff != nil {
			wait = c.Backoff(attempt)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

func (c *Client) once(ctx context.Context, method, url string, body []byte, out any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return shorten(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return readError(resp)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// retry reports whether trying again could work. A request that is not safe to
// repeat is retried only when Drive says it refused to process it.
func retry(err error, repeatable bool) bool {
	var permanent interface{ Permanent() bool }
	if errors.As(err, &permanent) && permanent.Permanent() {
		return false
	}
	var e *Error
	if !errors.As(err, &e) {
		return repeatable // no usable answer
	}
	limited := e.Status == http.StatusTooManyRequests || e.Reason == "rateLimitExceeded" || e.Reason == "userRateLimitExceeded"
	return limited || repeatable && (e.Status == http.StatusRequestTimeout || e.Status >= 500)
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
