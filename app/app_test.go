package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/aditya-gupta-dev/godrive/cache"
	"github.com/aditya-gupta-dev/godrive/drive"
	"github.com/aditya-gupta-dev/godrive/drivetest"
	"github.com/aditya-gupta-dev/godrive/googleauth"
)

const folderMIME = "application/vnd.google-apps.folder"

// signedIn returns an app that is already connected to a fake Drive.
func signedIn(t *testing.T) (*drivetest.Server, *App) {
	s := drivetest.New()
	t.Cleanup(s.Close)
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	os.WriteFile(filepath.Join(dir, "credentials.json"), []byte(`{"installed":{"client_id":"x","redirect_uris":["http://localhost"]}}`), 0o600)
	os.WriteFile(filepath.Join(dir, "token.json"), fmt.Appendf(nil, `{"access_token":"a","refresh_token":"r","expiry":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339)), 0o600)
	return s, &App{Store: &googleauth.Store{Dir: dir}, Cache: &cache.Store{Dir: filepath.Join(t.TempDir(), "cache")}, BaseURL: s.URL}
}

// driver runs a browser the way Bubble Tea does, minus the terminal.
type driver struct {
	t    *testing.T
	b    *browser
	msgs chan tea.Msg
	quit bool
}

func start(t *testing.T, a *App) *driver {
	d := &driver{t: t, b: newBrowser(context.Background(), a), msgs: make(chan tea.Msg, 1000)}
	d.b.width, d.b.height = 100, 20
	d.exec(d.b.Init())
	return d
}

func (d *driver) exec(cmd tea.Cmd) {
	if cmd != nil {
		go func() { d.msgs <- cmd() }()
	}
}

func (d *driver) handle(msg tea.Msg) {
	switch msg := msg.(type) {
	case nil:
	case tea.BatchMsg:
		for _, c := range msg {
			d.exec(c)
		}
	case tea.QuitMsg:
		d.quit = true
	default:
		_, cmd := d.b.Update(msg)
		d.exec(cmd)
	}
}

func (d *driver) wait(what string, ok func() bool) {
	d.t.Helper()
	timeout := time.After(10 * time.Second)
	for !ok() {
		select {
		case msg := <-d.msgs:
			d.handle(msg)
		case <-timeout:
			d.t.Fatalf("never saw %s; the screen is:\n%s", what, ansi.Strip(d.b.render()))
		}
	}
}

func (d *driver) see(text string) {
	d.t.Helper()
	d.wait(text, func() bool { return strings.Contains(ansi.Strip(d.b.render()), text) })
}

// press sends named keys; text types it out.
func (d *driver) press(keys ...string) {
	special := map[string]rune{"enter": tea.KeyEnter, "esc": tea.KeyEscape, "down": tea.KeyDown, "backspace": tea.KeyBackspace, "end": tea.KeyEnd}
	for _, k := range keys {
		if code, ok := special[k]; ok {
			d.handle(tea.KeyPressMsg{Code: code})
			continue
		}
		d.text(k)
	}
}

func (d *driver) text(s string) {
	for _, r := range s {
		d.handle(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func (d *driver) clear() { d.b.prompt.input.SetValue("") }

func TestBrowseAndManage(t *testing.T) {
	s, a := signedIn(t)
	docs := s.Add(drivetest.File{Name: "Documents", MIME: folderMIME, Parents: []string{"root"}})
	s.Add(drivetest.File{Name: "inner.txt", Parents: []string{docs}, Content: []byte("inside")})
	s.Add(drivetest.File{Name: "evil\x1b[2J.txt", Parents: []string{"root"}, Content: []byte("x")})
	d := start(t, a)
	d.see("Documents/")
	d.see("you@example.com")
	if strings.Contains(d.b.render(), "\x1b[2J") {
		t.Error("a file name reached the terminal unescaped")
	}

	d.press("enter")
	d.see("inner.txt")
	d.press("r")
	d.clear()
	d.text("renamed.txt")
	d.press("enter")
	d.see("Renamed to renamed.txt")
	d.press("n")
	d.text("New")
	d.press("enter")
	d.see("New/")

	// Move renamed.txt up to My Drive.
	d.press("end", "m")
	d.see("Moving renamed.txt")
	d.press("backspace")
	d.see("evil")
	d.press("p")
	d.see("Moved renamed.txt to My Drive")
	if f, _ := s.Find("renamed.txt"); !reflect.DeepEqual(f.Parents, []string{drivetest.RootID}) {
		t.Errorf("parents after moving: %v", f.Parents)
	}

	d.press("/")
	d.text("RENAMED")
	d.press("enter")
	d.see(`Search "RENAMED"`)
	d.see("renamed.txt")
	d.press("x", "n") // changed our mind
	if f, _ := s.Find("renamed.txt"); f.Trashed {
		t.Error("trashed without confirmation")
	}
	d.press("x", "y")
	d.see("Nothing here")
	if f, _ := s.Find("renamed.txt"); !f.Trashed {
		t.Error("not trashed")
	}
	d.press("esc")
	d.see("Documents/")
	d.press("backspace")
	d.see("Shared with me/")
	d.press("u")
	d.see("open a folder first")
	d.press("q")
	d.wait("quit", func() bool { return d.quit })
}

func TestTransfers(t *testing.T) {
	s, a := signedIn(t)
	s.Add(drivetest.File{Name: "report.txt", Parents: []string{"root"}, Content: []byte("numbers")})
	local := t.TempDir()
	os.WriteFile(filepath.Join(local, "up.bin"), make([]byte, 300<<10), 0o644)
	d := start(t, a)
	d.b.pickerDir, d.b.lastFolder = local, local
	d.see("report.txt")
	d.press("enter")
	d.see("Save to folder")
	d.press("enter")
	d.see("Saved " + local)
	if got, _ := os.ReadFile(filepath.Join(local, "report.txt")); string(got) != "numbers" {
		t.Errorf("downloaded %q", got)
	}

	s.ByteRate = 400 << 10
	d.press("u")
	d.see("up.bin")
	d.press("end", "enter")
	d.see("Uploading up.bin")
	d.see("Uploaded 1 file to My Drive")
	if f, _ := s.Find("up.bin"); f.Size != 0 && len(f.Content) != 300<<10 {
		t.Errorf("stored %d bytes", len(f.Content))
	}
	d.see("300.0 KB") // the list was refreshed

	// Quitting mid-transfer asks first, then cancels.
	s.ByteRate = 20 << 10
	d.press("u", "end", "enter")
	d.see("Uploading up.bin")
	d.press("q")
	d.see("Cancel it and quit?")
	d.press("y")
	d.wait("quit", func() bool { return d.quit })
}

func TestExpiredSignInLeadsBackToConnect(t *testing.T) {
	_, a := signedIn(t)
	d := start(t, a)
	d.see("My Drive")
	d.b.fail(googleauth.ErrNotLoggedIn)
	d.see("Connect your Google account")
}

func TestFirstRunShowsSetup(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d := start(t, &App{Store: &googleauth.Store{Dir: t.TempDir()}})
	d.see("Create a project")
	d.text("/nope.json")
	d.press("enter")
	d.see("no such file")
}

// Fixed colours would clash with the user's terminal theme.
func TestOnlyThemeColours(t *testing.T) {
	s, a := signedIn(t)
	s.Add(drivetest.File{Name: "Plan", MIME: "application/vnd.google-apps.document", Parents: []string{"root"}})
	s.Add(drivetest.File{Name: "Sub", MIME: folderMIME, Parents: []string{"root"}})
	local := t.TempDir()
	os.WriteFile(filepath.Join(local, "up.bin"), make([]byte, 300<<10), 0o644)
	s.ByteRate = 100 << 10
	d := start(t, a)
	d.b.pickerDir = local
	d.see("Plan")
	fixed := regexp.MustCompile(`\x1b\[[0-9;:]*[34]8[;:][25][;:]`) // 256-colour or RGB
	check := func(where string) {
		t.Helper()
		if m := fixed.FindString(d.b.render()); m != "" {
			t.Errorf("%s uses the fixed colour %q", where, m)
		}
	}
	check("list")
	d.press("r")
	check("prompt")
	d.press("esc", "x")
	check("confirmation")
	d.press("n", "m")
	check("moving")
	d.press("esc", "u")
	check("picker")
	d.press("enter")
	d.see("Uploading up.bin")
	check("transfer")
	d.see("Uploaded 1 file")
	check("success")
	d.b.fail(googleauth.ErrNotLoggedIn)
	check("sign-in")
}

// Every screen must fit, or the terminal scrolls and the display breaks.
func TestFitsSmallTerminals(t *testing.T) {
	s, a := signedIn(t)
	for i := range 50 {
		s.Add(drivetest.File{Name: strings.Repeat("長い名前", 20) + fmt.Sprint(i), Parents: []string{"root"}})
	}
	d := start(t, a)
	d.see("長い")
	for _, size := range [][2]int{{120, 40}, {80, 24}, {50, 16}, {30, 14}} {
		d.b.width, d.b.height = size[0], size[1]
		for _, key := range []string{"", "end", "r", "esc", "u", "esc", "x", "n"} {
			if key != "" {
				d.press(key)
			}
			lines := strings.Split(d.b.render(), "\n")
			if len(lines) > size[1] {
				t.Errorf("%v after %q: %d lines", size, key, len(lines))
			}
			for _, l := range lines {
				if ansi.StringWidth(l) > size[0] {
					t.Errorf("%v after %q: too wide: %q", size, key, ansi.Strip(l))
				}
			}
		}
	}
}

func TestUploadCommand(t *testing.T) {
	s, a := signedIn(t)
	photos := s.Add(drivetest.File{Name: "Photos", MIME: folderMIME, Parents: []string{"root"}})
	file := filepath.Join(t.TempDir(), "cat.jpg")
	os.WriteFile(file, []byte("meow"), 0o644)
	if err := a.run(context.Background(), []string{"upload", file, "--to", "Photos"}); err != nil {
		t.Fatal(err)
	}
	if f, _ := s.Find("cat.jpg"); string(f.Content) != "meow" || f.Parents[0] != photos || f.MIME != "image/jpeg" {
		t.Errorf("stored %+v", f)
	}
	if err := a.run(context.Background(), []string{"upload", file, "--to", "Nope"}); err == nil {
		t.Error("no error for a missing folder")
	}
}

func TestUploadRecursiveFlag(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "trip")
	os.MkdirAll(filepath.Join(dir, "day1"), 0o755)
	top, deep := filepath.Join(dir, "plan.txt"), filepath.Join(dir, "day1", "cat.jpg")
	os.WriteFile(top, []byte("plan"), 0o644)
	os.WriteFile(deep, []byte("meow"), 0o644)
	for _, tt := range []struct {
		args []string
		want []string
	}{
		{[]string{dir}, []string{"trip", "plan.txt"}},
		{[]string{"-r", dir}, []string{"trip", "plan.txt", "day1", "cat.jpg"}},
		{[]string{top}, []string{"plan.txt"}},
		{[]string{"-r", top}, []string{"plan.txt"}},
	} {
		s, a := signedIn(t)
		if err := a.run(context.Background(), append([]string{"upload"}, tt.args...)); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, name := range []string{"trip", "plan.txt", "day1", "cat.jpg"} {
			if _, ok := s.Find(name); ok {
				got = append(got, name)
			}
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("upload %v stored %v, want %v", tt.args, got, tt.want)
		}
	}
}

func TestParseOptions(t *testing.T) {
	for _, tt := range []struct {
		args string
		rest []string
		to   string
		json bool
		ok   bool
	}{
		{"a b --to X", []string{"a", "b"}, "X", false, true},
		{"--to=X --json a", []string{"a"}, "X", true, true},
		{"-- --to", []string{"--to"}, "", false, true},
		{"a --to", nil, "", false, false},
		{"a --tp X", nil, "", false, false},
		{"--json=1", nil, "", false, false},
		{"a --help", nil, "", false, false},
		{"", nil, "", false, true},
	} {
		to, asJSON := "", false
		rest, err := options{map[string]*string{"--to": &to}, map[string]*bool{"--json": &asJSON}}.parse(strings.Fields(tt.args))
		if (err == nil) != tt.ok || !reflect.DeepEqual(rest, tt.rest) || to != tt.to || asJSON != tt.json {
			t.Errorf("%q: %v %q %v %v", tt.args, rest, to, asJSON, err)
		}
	}
}

func TestDownloadCommand(t *testing.T) {
	s, a := signedIn(t)
	photos := s.Add(drivetest.File{Name: "Photos", MIME: folderMIME, Parents: []string{"root"}})
	s.Add(drivetest.File{Name: "cat.jpg", Parents: []string{photos}, Content: []byte("meow")})
	dir := t.TempDir()
	if err := a.run(context.Background(), []string{"download", "Photos/cat.jpg", "--to", dir}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "cat.jpg")); string(got) != "meow" {
		t.Errorf("downloaded %q", got)
	}
	for _, bad := range []string{"Photos", "Photos/dog.jpg", "cat.jpg"} {
		if err := a.run(context.Background(), []string{"download", bad, "--to", dir}); err == nil {
			t.Errorf("no error for %s", bad)
		}
	}
}

func TestPrintFiles(t *testing.T) {
	files := []drive.File{{TargetID: "1", Name: "a\nb\x1b", MIME: folderMIME}, {TargetID: "2", Name: "c", Size: 2048}}
	var out strings.Builder
	printFiles(&out, files, false)
	if want := "                          a b�/\n    2.0 KB                c\n"; out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
	out.Reset()
	printFiles(&out, files, true)
	var got []map[string]any
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil || got[0]["name"] != "a\nb\x1b" || got[0]["folder"] != true || got[1]["size"] != 2048.0 {
		t.Errorf("%v: %s", err, out.String())
	}
	out.Reset()
	if printFiles(&out, nil, true); out.String() != "[]\n" {
		t.Errorf("no files give %q", out.String())
	}
}

func TestTokenMovesToTheCache(t *testing.T) {
	config, cached := t.TempDir(), filepath.Join(t.TempDir(), "godrive")
	old, now := filepath.Join(config, "token.json"), filepath.Join(cached, "token.json")
	os.WriteFile(old, []byte("first"), 0o600)
	moveToken(config, cached)
	if data, _ := os.ReadFile(now); string(data) != "first" {
		t.Errorf("moved %q", data)
	}
	os.WriteFile(old, []byte("stale"), 0o600)
	moveToken(config, cached)
	if data, _ := os.ReadFile(now); string(data) != "first" {
		t.Errorf("a newer sign-in was replaced with %q", data)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("a sign-in was left in the settings folder")
	}
	if info, _ := os.Stat(now); info.Mode().Perm() != 0o600 {
		t.Errorf("mode is %v", info.Mode())
	}
}
