// Package googleauth signs a user in to Google from a desktop or terminal app
// and keeps them signed in between runs.
//
//	store := &googleauth.Store{Dir: "/home/me/.config/myapp", Scopes: []string{"https://www.googleapis.com/auth/drive"}}
//	flow, err := store.StartLogin() // then open flow.URL and call flow.Wait
//	client, err := store.Client(ctx)
package googleauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

var (
	// ErrNoCredentials means the OAuth client file has not been set up yet.
	ErrNoCredentials = errors.New("no Google OAuth client is set up yet")
	// ErrNotLoggedIn means there is no saved sign-in.
	ErrNotLoggedIn = errors.New("not connected to a Google account")
)

// loginError is a failure that only signing in again can fix.
type loginError struct{ err error }

func (e loginError) Error() string        { return "your Google sign-in has expired or was revoked" }
func (e loginError) Unwrap() error        { return e.err }
func (e loginError) Is(target error) bool { return target == ErrNotLoggedIn }

// Permanent tells callers that retry requests not to bother.
func (e loginError) Permanent() bool { return true }

// Store keeps an OAuth client and the user's sign-in in a private folder.
type Store struct {
	Dir       string   // holds credentials.json, and token.json unless TokenDir is set
	TokenDir  string   // optional; holds token.json
	Scopes    []string // the access to ask for
	RevokeURL string   // optional; defaults to Google's
}

func (s *Store) credentials() string { return filepath.Join(s.Dir, "credentials.json") }

func (s *Store) token() string {
	if s.TokenDir != "" {
		return filepath.Join(s.TokenDir, "token.json")
	}
	return filepath.Join(s.Dir, "token.json")
}

// parseConfig accepts only "Desktop app" clients: the other kinds reject the
// localhost redirect that Flow relies on.
func (s *Store) parseConfig(data []byte) (*oauth2.Config, error) {
	var kinds map[string]json.RawMessage
	if err := json.Unmarshal(data, &kinds); err != nil {
		return nil, errors.New("that file is not a Google OAuth client JSON file")
	}
	if _, ok := kinds["installed"]; !ok {
		return nil, errors.New(`that file is not for a "Desktop app" OAuth client; create one of that type and download its JSON`)
	}
	return google.ConfigFromJSON(data, s.Scopes...)
}

func (s *Store) loadConfig() (*oauth2.Config, error) {
	data, err := os.ReadFile(s.credentials())
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoCredentials
	}
	if err != nil {
		return nil, err
	}
	cfg, err := s.parseConfig(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", s.credentials(), err)
	}
	return cfg, nil
}

// ImportCredentials checks an OAuth client file from Google Cloud Console and
// copies it into Dir.
func (s *Store) ImportCredentials(src string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if _, err := s.parseConfig(data); err != nil {
		return err
	}
	return writePrivate(s.credentials(), data)
}

// Client returns an HTTP client signed in as the user. It refreshes the access
// token when needed.
func (s *Store) Client(ctx context.Context) (*http.Client, error) {
	cfg, err := s.loadConfig()
	if err != nil {
		return nil, err
	}
	tok, err := readToken(s.token())
	if err != nil {
		return nil, err
	}
	return oauth2.NewClient(ctx, &savingSource{src: cfg.TokenSource(ctx, tok), last: tok.AccessToken, path: s.token()}), nil
}

func readToken(path string) (*oauth2.Token, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotLoggedIn
	}
	if err != nil {
		return nil, err
	}
	var tok oauth2.Token
	if err := json.Unmarshal(data, &tok); err != nil || tok.RefreshToken == "" {
		return nil, ErrNotLoggedIn
	}
	return &tok, nil
}

// savingSource writes refreshed tokens to disk so the next run can reuse them.
type savingSource struct {
	mu   sync.Mutex
	src  oauth2.TokenSource
	last string
	path string
}

func (s *savingSource) Token() (*oauth2.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tok, err := s.src.Token()
	var re *oauth2.RetrieveError
	if errors.As(err, &re) && re.ErrorCode == "invalid_grant" {
		return nil, loginError{err}
	}
	if err != nil {
		return nil, err
	}
	if tok.AccessToken != s.last {
		s.last = tok.AccessToken
		// Failing to cache only costs an extra refresh next time.
		_ = saveToken(s.path, tok)
	}
	return tok, nil
}

func saveToken(path string, tok *oauth2.Token) error {
	data, err := json.Marshal(tok)
	if err != nil {
		return err
	}
	return writePrivate(path, data)
}

// writePrivate atomically writes a file only the current user can read.
func writePrivate(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*") // created with mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Flow is one sign-in attempt: send the user to URL, then call Wait.
type Flow struct {
	URL string

	cfg      *oauth2.Config
	verifier string
	scopes   []string
	path     string
	server   *http.Server
	result   chan callback
}

type callback struct {
	code string
	err  error
}

// StartLogin starts listening on localhost for Google's redirect.
func (s *Store) StartLogin() (*Flow, error) {
	cfg, err := s.loadConfig()
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	cfg.RedirectURL = "http://" + ln.Addr().String()
	state := oauth2.GenerateVerifier() // any unguessable string will do
	f := &Flow{
		cfg:      cfg,
		verifier: oauth2.GenerateVerifier(),
		scopes:   s.Scopes,
		path:     s.token(),
		result:   make(chan callback, 1),
	}
	// "consent" makes Google return a refresh token on every sign-in.
	f.URL = cfg.AuthCodeURL(state, oauth2.AccessTypeOffline,
		oauth2.S256ChallengeOption(f.verifier), oauth2.SetAuthURLParam("prompt", "consent"))
	f.server = &http.Server{Handler: f.handler(state), ReadHeaderTimeout: 10 * time.Second}
	go f.server.Serve(ln)
	return f, nil
}

func (f *Flow) handler(state string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/" || q.Get("state") != state {
			http.NotFound(w, r)
			return
		}
		res := callback{code: q.Get("code")}
		message := "Google sent you back. Return to the terminal to finish."
		if res.code == "" {
			res.err = errors.New("Google did not grant access")
			if q.Get("error") == "access_denied" {
				res.err = errors.New("access was declined on the Google page")
			}
			message = "Access was not granted. Return to the terminal to try again."
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!DOCTYPE html><title>Sign-in</title><body style="font:18px system-ui;margin:20vh auto;max-width:30em;text-align:center"><p>%s</p>`, message)
		select {
		case f.result <- res:
		default: // already answered, e.g. the page was reloaded
		}
	})
}

// Wait blocks until the user finishes in the browser, then saves the sign-in.
func (f *Flow) Wait(ctx context.Context) error {
	defer func() {
		// Shutdown lets the "return to the terminal" page finish sending.
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = f.server.Shutdown(sctx)
	}()
	var res callback
	select {
	case <-ctx.Done():
		return ctx.Err()
	case res = <-f.result:
	}
	if res.err != nil {
		return res.err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	tok, err := f.cfg.Exchange(ctx, res.code, oauth2.VerifierOption(f.verifier))
	if err != nil {
		return fmt.Errorf("finishing sign-in: %w", err)
	}
	// Google lets people untick individual permissions on the consent page.
	if granted, ok := tok.Extra("scope").(string); ok {
		for _, want := range f.scopes {
			if !slices.Contains(strings.Fields(granted), want) {
				return errors.New("not all permissions were ticked on the Google page; try again and allow them")
			}
		}
	}
	if tok.RefreshToken == "" {
		return errors.New("Google did not return a long-lived sign-in; try again")
	}
	return saveToken(f.path, tok)
}

// Logout deletes the saved sign-in and asks Google to revoke it. The local copy
// is gone even when a revocation error is returned.
func (s *Store) Logout(ctx context.Context) error {
	tok, readErr := readToken(s.token())
	if err := os.Remove(s.token()); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrNotLoggedIn
		}
		return err
	}
	if readErr != nil {
		return nil // nothing usable to revoke
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	revokeURL := s.RevokeURL
	if revokeURL == "" {
		revokeURL = "https://oauth2.googleapis.com/revoke"
	}
	form := strings.NewReader(url.Values{"token": {tok.RefreshToken}}.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, revokeURL, form)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("signed out here, but could not reach Google to revoke access: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("signed out here, but Google did not confirm the revocation (%s)", resp.Status)
	}
	return nil
}

// OpenBrowser tries to open url in the default browser.
func OpenBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}
