// Package app joins the independent packages of this repository into the godrive
// program. It is the only package that knows about the others.
package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/term"

	"github.com/aditya-gupta-dev/godrive/cache"
	"github.com/aditya-gupta-dev/godrive/download"
	"github.com/aditya-gupta-dev/godrive/drive"
	"github.com/aditya-gupta-dev/godrive/googleauth"
	"github.com/aditya-gupta-dev/godrive/upload"
)

const usage = `godrive - Google Drive in your terminal

  godrive                                 browse your Drive
  godrive list [folder]                   list a folder, or My Drive
      --shared                              list what others shared with you
      --json                                print JSON, for scripts
      --refresh                             ask Drive again, ignoring the cache
  godrive upload <path>... [--to folder]  upload files to Drive, by default to My Drive
      -r                                    upload folders too, with everything inside
  godrive download <file>... [--to dir]   download files, by default to here
  godrive login [client.json]             connect your Google account
  godrive logout                          disconnect and forget the account
  godrive version                         print the version

Files and folders in Drive are written as a path in My Drive, like
"Photos/2024/cat.jpg", or as a link copied from drive.google.com.
`

const setupSteps = `godrive needs its own free Google "OAuth client". You only do this once:

 1. Create a project:      https://console.cloud.google.com/projectcreate
 2. Enable the Drive API:  https://console.cloud.google.com/apis/library/drive.googleapis.com
 3. Click "Get started":   https://console.cloud.google.com/auth/overview
    Any app name works; choose "External" as the audience.
 4. Click "Publish app":   https://console.cloud.google.com/auth/audience
    Otherwise Google signs you out every 7 days.
 5. Create a client:       https://console.cloud.google.com/auth/clients
    Choose the type "Desktop app", then download its JSON file.`

// App is the whole program.
type App struct {
	Store   *googleauth.Store
	Cache   *cache.Store
	BaseURL string // empty for the real Google Drive
}

func New() (*App, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return nil, err
	}
	cacheBase, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	config, cached := filepath.Join(base, "godrive"), filepath.Join(cacheBase, "godrive")
	moveToken(config, cached)
	return &App{
		Store: &googleauth.Store{Dir: config, TokenDir: cached, Scopes: []string{"https://www.googleapis.com/auth/drive"}},
		// The number goes up when the format of saved listings changes.
		Cache: &cache.Store{Dir: filepath.Join(cached, "listings-1")},
	}, nil
}

// moveToken brings along the sign-in from versions that kept it with the
// settings. If that fails, the user only has to sign in again.
func moveToken(from, to string) {
	from, to = filepath.Join(from, "token.json"), filepath.Join(to, "token.json")
	if _, err := os.Stat(from); err != nil {
		return
	}
	if _, err := os.Stat(to); err == nil {
		_ = os.Remove(from) // left over from before a newer sign-in
		return
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err == nil {
		_ = os.Rename(from, to)
	}
}

// clients is everything that needs a signed-in user.
type clients struct {
	library  *library
	upload   *upload.Client
	download *download.Client
}

func (a *App) connect(ctx context.Context) (*clients, error) {
	hc, err := a.Store.Client(ctx)
	if err != nil {
		return nil, err
	}
	return &clients{
		library:  &library{Client: &drive.Client{HTTP: hc, BaseURL: a.BaseURL}, store: a.Cache},
		upload:   &upload.Client{HTTP: hc, BaseURL: a.BaseURL},
		download: &download.Client{HTTP: hc, BaseURL: a.BaseURL},
	}, nil
}

// Main runs a command and returns the exit code.
func (a *App) Main(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := a.run(ctx, args)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errHelp):
		fmt.Print(usage)
		return 0
	case errors.Is(err, context.Canceled):
		fmt.Fprintln(os.Stderr, "Cancelled.")
		return 130
	case errors.Is(err, googleauth.ErrNoCredentials), errors.Is(err, googleauth.ErrNotLoggedIn):
		fmt.Fprintf(os.Stderr, "godrive: %v\nRun: godrive login\n", err)
	default:
		fmt.Fprintln(os.Stderr, "godrive:", clean(err.Error()))
	}
	return 1
}

func (a *App) run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		if !term.IsTerminal(os.Stdout.Fd()) || !term.IsTerminal(os.Stdin.Fd()) {
			return errors.New("browsing needs a terminal; see: godrive help")
		}
		_, err := tea.NewProgram(newBrowser(ctx, a), tea.WithContext(ctx)).Run()
		return err
	}
	command, args := args[0], args[1:]
	switch command {
	case "upload":
		return a.uploadCommand(ctx, args)
	case "download":
		return a.downloadCommand(ctx, args)
	case "list", "ls":
		return a.listCommand(ctx, args)
	case "login":
		return a.login(ctx, args)
	case "logout":
		err := a.Store.Logout(ctx)
		if err := a.Cache.Clear(); err != nil {
			return err
		}
		if err != nil {
			return err
		}
		fmt.Println("Disconnected.")
		return nil
	case "version", "-v", "--version":
		fmt.Println(version())
		return nil
	case "help", "-h", "--help":
		return errHelp
	}
	return fmt.Errorf("unknown command %q; see: godrive help", command)
}

func (a *App) login(ctx context.Context, args []string) error {
	if len(args) > 1 {
		return errors.New("usage: godrive login [client.json]")
	}
	if len(args) == 1 {
		if err := a.Store.ImportCredentials(args[0]); err != nil {
			return err
		}
	}
	flow, err := a.Store.StartLogin()
	if errors.Is(err, googleauth.ErrNoCredentials) {
		fmt.Printf("%s\n\nThen run: godrive login path/to/the-file.json\n", setupSteps)
		return nil
	}
	if err != nil {
		return err
	}
	fmt.Printf("Opening your browser. If nothing happens, open this link:\n\n%s\n\nWaiting for you to allow access...\n", flow.URL)
	_ = openBrowser(flow.URL) // the link above is the fallback
	if err := a.finishLogin(ctx, flow); err != nil {
		return err
	}
	c, err := a.connect(ctx)
	if err != nil {
		return err
	}
	account, err := c.library.account(ctx, true)
	if err != nil {
		return err
	}
	fmt.Printf("Connected as %s.\n", account.Email)
	return nil
}

// finishLogin waits for the user, who may have picked a different account than
// the one the cache is about.
func (a *App) finishLogin(ctx context.Context, flow *googleauth.Flow) error {
	if err := flow.Wait(ctx); err != nil {
		return err
	}
	return a.Cache.Clear()
}

func openBrowser(url string) error {
	name, args := "xdg-open", []string{url}
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "windows":
		name, args = "rundll32", []string{"url.dll,FileProtocolHandler", url}
	}
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

// clean stops control characters, which anyone sharing a file can put in its
// name, from reaching the terminal. Line breaks survive only in our own text.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r < 0x20, r >= 0x7f && r < 0xa0, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
			return '�'
		}
		return r
	}, s)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
