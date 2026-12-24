package googleauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const scope = "https://example.com/files"

// fakeGoogle imitates the token endpoint. Refreshing fails once revoked is set.
type fakeGoogle struct {
	*httptest.Server
	challenge string
	granted   string
	expiresIn int
	revoked   bool
	dropped   string // the token passed to the revocation endpoint
}

func setup(t *testing.T) (*fakeGoogle, *Store) {
	g := &fakeGoogle{granted: scope, expiresIn: 3600}
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.FormValue("grant_type") == "authorization_code" {
			sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
			if r.FormValue("code") != "good" || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
				w.WriteHeader(400)
				return
			}
		} else if g.revoked {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		fmt.Fprintf(w, `{"access_token":"access-%s","refresh_token":"refresh","token_type":"Bearer","expires_in":%d,"scope":%q}`, r.FormValue("grant_type"), g.expiresIn, g.granted)
	})
	mux.HandleFunc("/revoke", func(w http.ResponseWriter, r *http.Request) { g.dropped = r.FormValue("token") })
	mux.HandleFunc("/api", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, r.Header.Get("Authorization")) })
	g.Server = httptest.NewServer(mux)
	t.Cleanup(g.Close)

	s := &Store{Dir: filepath.Join(t.TempDir(), "conf"), TokenDir: filepath.Join(t.TempDir(), "cache"), Scopes: []string{scope}, RevokeURL: g.URL + "/revoke"}
	if _, err := s.StartLogin(); !errors.Is(err, ErrNoCredentials) {
		t.Errorf("without a client file the error is %v", err)
	}
	file := filepath.Join(t.TempDir(), "client.json")
	client := `{"client_id":"id","client_secret":"x","auth_uri":"%[1]s/auth","token_uri":"%[1]s/token","redirect_uris":["http://localhost"]}`
	os.WriteFile(file, fmt.Appendf(nil, `{"web":`+client+`}`, g.URL), 0o600)
	if err := s.ImportCredentials(file); err == nil {
		t.Error("a web client was accepted")
	}
	os.WriteFile(file, fmt.Appendf(nil, `{"installed":`+client+`}`, g.URL), 0o600)
	if err := s.ImportCredentials(file); err != nil {
		t.Fatal(err)
	}
	return g, s
}

// login plays the part of the browser, coming back with the given answer.
func (g *fakeGoogle) login(t *testing.T, s *Store, answer string) error {
	flow, err := s.StartLogin()
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(flow.URL)
	q := u.Query()
	g.challenge = q.Get("code_challenge")
	back := q.Get("redirect_uri")
	// Another web page guessing at the address must not get through.
	if resp, err := http.Get(back + "/?code=evil&state=wrong"); err != nil || resp.StatusCode != 404 {
		t.Errorf("forged answer: %v %v", resp, err)
	}
	if _, err := http.Get(back + "/?" + answer + "&state=" + url.QueryEscape(q.Get("state"))); err != nil {
		t.Fatal(err)
	}
	return flow.Wait(context.Background())
}

func fetch(t *testing.T, g *fakeGoogle, s *Store) (string, error) {
	c, err := s.Client(context.Background())
	if err != nil {
		return "", err
	}
	resp, err := c.Get(g.URL + "/api")
	if err != nil {
		return "", err
	}
	b, _ := io.ReadAll(resp.Body)
	return string(b), nil
}

func TestLoginUseAndLogout(t *testing.T) {
	g, s := setup(t)
	if _, err := fetch(t, g, s); !errors.Is(err, ErrNotLoggedIn) {
		t.Errorf("before login the error is %v", err)
	}
	if err := g.login(t, s, "code=good"); err != nil {
		t.Fatal(err)
	}
	if got, err := fetch(t, g, s); err != nil || got != "Bearer access-authorization_code" {
		t.Errorf("sent %q, %v", got, err)
	}
	for _, f := range []string{filepath.Join(s.TokenDir, "token.json"), filepath.Join(s.Dir, "credentials.json")} {
		if info, err := os.Stat(f); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v, want mode 0600", f, info, err)
		}
	}
	if err := s.Logout(context.Background()); err != nil || g.dropped != "refresh" {
		t.Errorf("logout: %v, revoked %q", err, g.dropped)
	}
	if _, err := s.Client(context.Background()); !errors.Is(err, ErrNotLoggedIn) {
		t.Errorf("after logout the error is %v", err)
	}
}

func TestRefreshIsSavedAndExpiryIsRecognized(t *testing.T) {
	g, s := setup(t)
	g.expiresIn = 1 // counts as expired straight away
	if err := g.login(t, s, "code=good"); err != nil {
		t.Fatal(err)
	}
	if got, err := fetch(t, g, s); err != nil || got != "Bearer access-refresh_token" {
		t.Errorf("sent %q, %v", got, err)
	}
	if data, _ := os.ReadFile(filepath.Join(s.TokenDir, "token.json")); !strings.Contains(string(data), "access-refresh_token") {
		t.Error("the refreshed token was not saved")
	}
	g.revoked = true
	_, err := fetch(t, g, s)
	var p interface{ Permanent() bool }
	if !errors.Is(err, ErrNotLoggedIn) || !errors.As(err, &p) || !p.Permanent() {
		t.Errorf("a revoked sign-in gives %v", err)
	}
}

func TestRefusedLogins(t *testing.T) {
	g, s := setup(t)
	if err := g.login(t, s, "error=access_denied"); err == nil || !strings.Contains(err.Error(), "declined") {
		t.Errorf("declining gives %v", err)
	}
	g.granted = "openid"
	if err := g.login(t, s, "code=good"); err == nil || !strings.Contains(err.Error(), "ticked") {
		t.Errorf("a missing permission gives %v", err)
	}
	if _, err := s.Client(context.Background()); !errors.Is(err, ErrNotLoggedIn) {
		t.Error("a refused login was saved")
	}
}
