package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/aditya-gupta-dev/godrive/cache"
	"github.com/aditya-gupta-dev/godrive/drive"
	"github.com/aditya-gupta-dev/godrive/googleauth"
	"github.com/aditya-gupta-dev/godrive/picker"
)

type screen int

const (
	screenSetup   screen = iota // needs an OAuth client file
	screenConnect               // needs a sign-in
	screenWaiting               // the user is in the web browser
	screenBrowse
)

type placeKind int

const (
	placeTop placeKind = iota // the list of the places below
	placeFolder
	placeShared
	placeDrives
	placeSearch
)

// place is one level of navigation.
type place struct {
	kind    placeKind
	id      string // folder ID
	mine    bool   // it is inside My Drive
	name    string
	query   string
	files   []drive.File
	pos     int
	loaded  bool
	loading int // number of the newest request, so older answers are ignored
	more    bool
	err     error
}

var topPlaces = []*place{
	{kind: placeFolder, id: drive.RootID, name: "My Drive", mine: true},
	{kind: placeShared, name: "Shared with me"},
	{kind: placeDrives, name: "Shared drives"},
}

func newTop() *place {
	p := &place{kind: placeTop, name: "Drive", loaded: true}
	for _, t := range topPlaces {
		p.files = append(p.files, drive.File{Name: t.name, MIME: drive.FolderMIME})
	}
	return p
}

// prompt asks for one line of text.
type prompt struct {
	title  string
	input  textinput.Model
	submit func(string) tea.Cmd
}

type confirm struct {
	question string
	yes      func() tea.Cmd
}

// browser is the full-screen program. Its methods run only on Bubble Tea's event
// loop; slow work happens in commands that report back with a message.
type browser struct {
	app *App
	ctx context.Context
	c   *clients

	width, height int
	screen        screen
	status        string
	tone          lipgloss.Style // of the status
	quitting      bool

	flow       *googleauth.Flow
	stopWait   context.CancelFunc
	account    drive.Account
	stack      []*place
	requests   int
	prompt     *prompt
	confirm    *confirm
	picker     *picker.Picker
	pickerDir  string
	moving     *drive.File
	transfers  []*transfer // the first one is running
	lastFolder string      // where the previous download went
}

func newBrowser(ctx context.Context, a *App) *browser {
	b := &browser{app: a, ctx: ctx, width: 80, height: 24}
	b.pickerDir, _ = os.Getwd()
	b.lastFolder = b.pickerDir
	if home, err := os.UserHomeDir(); err == nil {
		if info, err := os.Stat(filepath.Join(home, "Downloads")); err == nil && info.IsDir() {
			b.lastFolder = filepath.Join(home, "Downloads")
		}
	}
	return b
}

type (
	filesMsg struct {
		place   *place
		request int
		files   []drive.File
		more    bool
		err     error
	}
	accountMsg struct{ account drive.Account }
	actionMsg  struct {
		done string
		err  error
	}
	loginMsg struct {
		flow *googleauth.Flow
		err  error
	}
)

func (b *browser) Init() tea.Cmd { return b.begin() }

// begin opens the first screen that applies.
func (b *browser) begin() tea.Cmd {
	c, err := b.app.connect(b.ctx)
	switch {
	case errors.Is(err, googleauth.ErrNoCredentials):
		b.screen = screenSetup
		return b.ask("File", newestClientFile(), func(path string) tea.Cmd {
			if err := b.app.Store.ImportCredentials(expandHome(path)); err != nil {
				cmd := b.begin()
				b.fail(err)
				return cmd
			}
			b.say("")
			return b.begin()
		})
	case errors.Is(err, googleauth.ErrNotLoggedIn):
		b.screen = screenConnect
		return nil
	case err != nil:
		b.screen = screenConnect
		b.fail(err)
		return nil
	}
	b.c, b.screen = c, screenBrowse
	b.stack = []*place{newTop()}
	first := *topPlaces[0]
	return tea.Batch(b.push(&first), b.loadAccount(false), prune(b.app.Cache))
}

func prune(c *cache.Store) tea.Cmd {
	return func() tea.Msg { c.Prune(keepUnused); return nil }
}

func (b *browser) loadAccount(fresh bool) tea.Cmd {
	c := b.c
	return func() tea.Msg {
		// Purely decorative; a real problem also shows up when listing files.
		a, _ := c.library.account(b.ctx, fresh)
		return accountMsg{a}
	}
}

func newestClientFile() string {
	home, _ := os.UserHomeDir()
	found, _ := filepath.Glob(filepath.Join(home, "Downloads", "client_secret*.json"))
	modified := func(path string) time.Time {
		info, err := os.Stat(path)
		if err != nil {
			return time.Time{}
		}
		return info.ModTime()
	}
	if len(found) == 0 {
		return ""
	}
	return slices.MaxFunc(found, func(a, b string) int { return modified(a).Compare(modified(b)) })
}

func expandHome(path string) string {
	path = strings.TrimSpace(path)
	if rest, ok := strings.CutPrefix(path, "~"); ok && (rest == "" || rest[0] == '/') {
		if home, err := os.UserHomeDir(); err == nil {
			return home + rest
		}
	}
	return path
}

func (b *browser) say(s string) { b.status, b.tone = clean(s), plain }

// succeed is say for something that worked out.
func (b *browser) succeed(s string) { b.status, b.tone = clean(s), good }

func (b *browser) fail(err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	if errors.Is(err, googleauth.ErrNotLoggedIn) && b.screen == screenBrowse {
		b.screen, b.prompt, b.confirm, b.picker = screenConnect, nil, nil, nil
	}
	b.status, b.tone = clean(strings.ReplaceAll(err.Error(), "\n", "; ")), bad
}

func (b *browser) here() *place { return b.stack[len(b.stack)-1] }

func (b *browser) selected() *drive.File {
	p := b.here()
	if p.kind == placeTop || len(p.files) == 0 {
		return nil
	}
	return &p.files[p.pos]
}

func (b *browser) push(p *place) tea.Cmd {
	b.stack = append(b.stack, p)
	if p.kind != placeTop && p.kind != placeSearch {
		// Show what is known at once; load corrects it if needed.
		p.files, p.loaded = b.c.library.peek(p.source())
	}
	return b.load(p, false)
}

func (b *browser) back() tea.Cmd {
	if len(b.stack) == 1 {
		return nil
	}
	b.stack = b.stack[:len(b.stack)-1]
	if p := b.here(); p.kind != placeSearch || !p.loaded {
		return b.load(p, false)
	}
	return nil
}

func (p *place) source() source { return source{p.kind, p.id, p.mine} }

// load brings p up to date. fresh skips the cache.
func (b *browser) load(p *place, fresh bool) tea.Cmd {
	if p.kind == placeTop {
		return nil
	}
	b.requests++
	p.loading, p.err = b.requests, nil
	msg, c := filesMsg{place: p, request: b.requests}, b.c
	from, query := p.source(), p.query
	return func() tea.Msg {
		if from.kind == placeSearch {
			msg.files, msg.more, msg.err = c.library.Search(b.ctx, query)
		} else {
			msg.files, msg.err = c.library.list(b.ctx, from, fresh)
		}
		return msg
	}
}

// changed reloads the current place after something in Drive was changed. The
// library knows which other listings that affects, but not about searches.
func (b *browser) changed() tea.Cmd {
	for _, p := range b.stack {
		p.loaded = p.loaded && p.kind != placeSearch
	}
	return tea.Batch(b.load(b.here(), false), b.loadAccount(true))
}

// act runs a change to Drive in the background.
func (b *browser) act(doing, done string, fn func(context.Context, *library) error) tea.Cmd {
	b.say(doing)
	c := b.c.library
	return func() tea.Msg { return actionMsg{done, fn(b.ctx, c)} }
}

func (b *browser) ask(title, value string, submit func(string) tea.Cmd) tea.Cmd {
	in := textinput.New()
	in.Prompt = ""
	in.SetStyles(inputStyles())
	in.SetValue(value)
	in.CursorEnd()
	b.prompt = &prompt{title, in, submit}
	return b.prompt.input.Focus()
}

func (b *browser) enqueue(t *transfer) tea.Cmd {
	b.transfers = append(b.transfers, t)
	if len(b.transfers) > 1 {
		b.say("Added to the queue")
		return nil
	}
	b.say("")
	return tea.Batch(b.startTransfer(), tickCmd())
}

func (b *browser) startTransfer() tea.Cmd {
	t := b.transfers[0]
	ctx, cancel := context.WithCancel(b.ctx)
	t.cancel = cancel
	return func() tea.Msg { return t.start(ctx) }
}

func (b *browser) quit() tea.Cmd {
	if len(b.transfers) == 0 {
		return tea.Quit
	}
	b.confirm = &confirm{"A transfer is still running. Cancel it and quit?", func() tea.Cmd {
		// Quit once it has cleaned up; see transferDone.
		b.quitting = true
		b.transfers = b.transfers[:1]
		b.transfers[0].cancel()
		return nil
	}}
	return nil
}

func (b *browser) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		b.width, b.height = msg.Width, msg.Height
	case filesMsg:
		p := msg.place
		if p.loading != msg.request {
			return b, nil
		}
		p.loading, p.err = 0, msg.err
		if msg.err != nil {
			b.fail(msg.err)
			return b, nil
		}
		// Keep the cursor on the same file when a list is refreshed.
		id := ""
		if p.pos < len(p.files) {
			id = p.files[p.pos].ID
		}
		p.files, p.more, p.loaded = msg.files, msg.more, true
		if i := slices.IndexFunc(p.files, func(f drive.File) bool { return f.ID == id }); i >= 0 {
			p.pos = i
		}
		p.pos = max(0, min(p.pos, len(p.files)-1))
	case accountMsg:
		if msg.account.Email != "" {
			b.account = msg.account
		}
	case actionMsg:
		if msg.err != nil {
			b.fail(msg.err)
			return b, nil
		}
		b.succeed(msg.done)
		return b, b.changed()
	case loginMsg:
		if msg.flow != b.flow {
			return b, nil // an attempt that was already abandoned
		}
		b.flow = nil
		if msg.err != nil {
			b.screen = screenConnect
			b.fail(msg.err)
			return b, nil
		}
		b.say("")
		return b, b.begin()
	case tickMsg:
		if len(b.transfers) == 0 {
			return b, nil
		}
		b.transfers[0].tick(time.Time(msg))
		return b, tickCmd()
	case transferDone:
		return b, b.finished(msg)
	case tea.KeyPressMsg:
		return b, b.key(msg)
	default:
		if b.prompt != nil { // cursor blinking and pasted text
			var cmd tea.Cmd
			b.prompt.input, cmd = b.prompt.input.Update(msg)
			return b, cmd
		}
	}
	return b, nil
}

func (b *browser) finished(msg transferDone) tea.Cmd {
	msg.t.cancel()
	b.transfers = b.transfers[1:]
	if b.quitting {
		return tea.Quit
	}
	var cmds []tea.Cmd
	switch {
	case errors.Is(msg.err, context.Canceled):
		b.say("Cancelled")
	case msg.err != nil:
		b.fail(msg.err)
	default:
		b.succeed(msg.summary)
	}
	if msg.t.folder != "" && b.screen == screenBrowse {
		if p := b.here(); p.id == msg.t.folder {
			cmds = append(cmds, b.load(p, false))
		}
		cmds = append(cmds, b.loadAccount(true))
	}
	if len(b.transfers) > 0 {
		cmds = append(cmds, b.startTransfer())
	}
	return tea.Batch(cmds...)
}

func (b *browser) key(msg tea.KeyPressMsg) tea.Cmd {
	key := msg.String()
	if key == "ctrl+c" {
		if b.quitting || b.confirm != nil {
			return tea.Quit
		}
		return b.quit()
	}
	switch {
	case b.confirm != nil:
		yes := b.confirm.yes
		b.confirm = nil
		if key == "y" || key == "Y" {
			return yes()
		}
		return nil
	case b.prompt != nil:
		return b.promptKey(msg)
	case b.picker != nil:
		return b.pickerKey(key)
	}
	switch b.screen {
	case screenConnect:
		switch key {
		case "enter":
			return b.login()
		case "q", "esc":
			return b.quit()
		}
	case screenWaiting:
		switch key {
		case "c":
			b.succeed("Link copied")
			return tea.SetClipboard(b.flow.URL)
		case "esc":
			b.stopWait()
			b.flow, b.screen = nil, screenConnect
			b.say("")
		}
	case screenBrowse:
		return b.browseKey(key)
	}
	return nil
}

func (b *browser) promptKey(msg tea.KeyPressMsg) tea.Cmd {
	switch msg.String() {
	case "esc":
		if b.screen == screenSetup {
			return tea.Quit
		}
		b.prompt = nil
		return nil
	case "enter":
		p := b.prompt
		if value := strings.TrimSpace(p.input.Value()); value != "" {
			b.prompt = nil
			return p.submit(value)
		}
		return nil
	}
	var cmd tea.Cmd
	b.prompt.input, cmd = b.prompt.input.Update(msg)
	return cmd
}

func (b *browser) pickerKey(key string) tea.Cmd {
	if key == "esc" || key == "q" {
		b.pickerDir, b.picker = b.picker.Dir, nil
		return nil
	}
	path := b.picker.Key(key)
	if path == "" {
		return nil
	}
	b.pickerDir, b.picker = b.picker.Dir, nil
	p := b.here()
	t := newUpload(b.c, []string{path}, true, "Uploading "+clean(filepath.Base(path)), clean(p.name),
		func(context.Context) (string, error) { return p.id, nil })
	t.folder = p.id
	return b.enqueue(t)
}

func (b *browser) login() tea.Cmd {
	flow, err := b.app.Store.StartLogin()
	if err != nil {
		b.fail(err)
		return nil
	}
	ctx, cancel := context.WithCancel(b.ctx)
	b.flow, b.stopWait, b.screen = flow, cancel, screenWaiting
	b.say("")
	if err := openBrowser(flow.URL); err != nil {
		b.fail(errors.New("could not open a browser; open the link yourself"))
	}
	return func() tea.Msg {
		defer cancel()
		return loginMsg{flow, b.app.finishLogin(ctx, flow)}
	}
}

func (b *browser) browseKey(key string) tea.Cmd {
	p := b.here()
	last := len(p.files) - 1
	page := max(1, b.rows()-1)
	switch key {
	case "up", "k":
		p.pos--
	case "down", "j":
		p.pos++
	case "pgup", "ctrl+u":
		p.pos -= page
	case "pgdown", "ctrl+d":
		p.pos += page
	case "home", "g":
		p.pos = 0
	case "end", "G":
		p.pos = last
	default:
		return b.command(key)
	}
	p.pos = max(0, min(p.pos, last))
	return nil
}

func (b *browser) command(key string) tea.Cmd {
	p, f := b.here(), b.selected()
	b.say("")
	switch key {
	case "q":
		return b.quit()
	case "esc":
		if b.moving != nil {
			b.moving = nil
		} else if p.kind == placeSearch {
			return b.back()
		}
	case "left", "h", "backspace":
		return b.back()
	case "enter", "right", "l":
		if p.kind == placeTop {
			next := *topPlaces[p.pos]
			return b.push(&next)
		}
		if f != nil && f.IsFolder() {
			return b.push(&place{kind: placeFolder, id: f.TargetID, name: f.Name, mine: p.mine && !f.Shortcut})
		}
		if f != nil && key == "enter" {
			return b.askDownload(*f)
		}
	case "ctrl+r":
		return b.load(p, true)
	case "/":
		return b.ask("Search all of Drive", "", func(text string) tea.Cmd {
			if b.here().kind == placeSearch {
				b.stack = b.stack[:len(b.stack)-1]
			}
			return b.push(&place{kind: placeSearch, name: fmt.Sprintf("Search %q", text), query: text})
		})
	case "c":
		if len(b.transfers) > 0 {
			t := b.transfers[0]
			b.confirm = &confirm{"Cancel this transfer?", func() tea.Cmd { t.cancel(); return nil }}
		}
	case "u", "n", "p":
		if p.kind != placeFolder {
			b.fail(errors.New("open a folder first"))
			return nil
		}
		return b.intoFolder(key, p)
	case "d", "r", "m", "x":
		switch {
		case f == nil:
		case p.kind == placeDrives:
			b.fail(errors.New("shared drives can't be changed from here"))
		default:
			return b.withFile(key, *f)
		}
	}
	return nil
}

// intoFolder handles the keys that add something to the open folder.
func (b *browser) intoFolder(key string, p *place) tea.Cmd {
	switch key {
	case "u":
		b.picker = picker.New(b.pickerDir)
	case "n":
		return b.ask("New folder", "", func(name string) tea.Cmd {
			return b.act("Creating folder...", "Created "+name, func(ctx context.Context, c *library) error {
				_, err := c.Mkdir(ctx, name, p.id)
				return err
			})
		})
	case "p":
		if b.moving == nil {
			b.fail(errors.New("nothing to move; press m on a file first"))
			return nil
		}
		f := *b.moving
		b.moving = nil
		return b.act("Moving...", "Moved "+f.Name+" to "+p.name, func(ctx context.Context, c *library) error {
			return c.Move(ctx, f.ID, p.id)
		})
	}
	return nil
}

// withFile handles the keys that act on the selected file.
func (b *browser) withFile(key string, f drive.File) tea.Cmd {
	switch key {
	case "d":
		if f.IsFolder() {
			b.fail(errors.New("only files can be downloaded, not folders"))
			return nil
		}
		return b.askDownload(f)
	case "r":
		return b.ask("Rename", f.Name, func(name string) tea.Cmd {
			return b.act("Renaming...", "Renamed to "+name, func(ctx context.Context, c *library) error {
				return c.Rename(ctx, f.ID, name)
			})
		})
	case "m":
		b.moving = &f
	case "x":
		b.confirm = &confirm{"Move " + clean(f.Name) + " to the trash?", func() tea.Cmd {
			return b.act("Moving to trash...", "Moved "+f.Name+" to the trash", func(ctx context.Context, c *library) error {
				return c.Trash(ctx, f.ID)
			})
		}}
	}
	return nil
}

func (b *browser) askDownload(f drive.File) tea.Cmd {
	return b.ask("Save to folder", b.lastFolder, func(dir string) tea.Cmd {
		dir = expandHome(dir)
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			b.fail(fmt.Errorf("there is no folder %s", dir))
			return nil
		}
		b.lastFolder = dir
		return b.enqueue(newDownload(b.c, f, dir))
	})
}
