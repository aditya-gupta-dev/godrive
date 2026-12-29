package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/term"

	"github.com/aditya-gupta-dev/godrive/drive"
)

func (a *App) uploadCommand(ctx context.Context, args []string) error {
	to, recursive := "", false
	paths, err := options{text: map[string]*string{"--to": &to}, on: map[string]*bool{"-r": &recursive}}.parse(args)
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return errors.New("usage: godrive upload [-r] <path>... [--to folder]")
	}
	// Catch typos before anything touches the network.
	for _, p := range paths {
		if info, err := os.Stat(p); err != nil {
			return err
		} else if info.IsDir() && !recursive {
			return fmt.Errorf("%s is a folder; add -r to upload it with everything inside", p)
		}
	}
	c, err := a.connect(ctx)
	if err != nil {
		return err
	}
	title, dest := "Uploading "+plural(len(paths), "item", "items"), "My Drive"
	if len(paths) == 1 {
		if abs, err := filepath.Abs(paths[0]); err == nil {
			title = "Uploading " + clean(filepath.Base(abs))
		}
	}
	if to != "" {
		dest = clean(to)
	}
	return show(ctx, newUpload(c, paths, title+" to "+dest, dest, func(ctx context.Context) (string, error) {
		return c.library.resolveFolder(ctx, to)
	}))
}

func (a *App) downloadCommand(ctx context.Context, args []string) error {
	to := "."
	paths, err := options{text: map[string]*string{"--to": &to}}.parse(args)
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return errors.New("usage: godrive download <file>... [--to folder]")
	}
	if info, err := os.Stat(to); err != nil {
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("%s is not a folder", to)
	}
	c, err := a.connect(ctx)
	if err != nil {
		return err
	}
	// Find everything first, so a typo is reported before a long download.
	var files []drive.File
	for _, p := range paths {
		f, _, err := c.library.resolve(ctx, p, false)
		if err != nil {
			return err
		}
		if f.IsFolder() {
			return fmt.Errorf("%s is a folder; only files can be downloaded", p)
		}
		files = append(files, f)
	}
	var failed []error
	for _, f := range files {
		if err := show(ctx, newDownload(c, f, to)); errors.Is(err, context.Canceled) {
			return err
		} else if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", f.Name, err))
		}
	}
	return errors.Join(failed...)
}

func (a *App) listCommand(ctx context.Context, args []string) error {
	var shared, asJSON, refresh bool
	paths, err := options{on: map[string]*bool{"--shared": &shared, "--json": &asJSON, "--refresh": &refresh}}.parse(args)
	if err != nil {
		return err
	}
	if len(paths) > 1 || shared && len(paths) > 0 {
		return errors.New("usage: godrive list [folder | --shared] [--json] [--refresh]")
	}
	c, err := a.connect(ctx)
	if err != nil {
		return err
	}
	from := source{kind: placeShared}
	if !shared {
		f, mine, err := c.library.resolve(ctx, strings.Join(paths, ""), refresh)
		if err != nil {
			return err
		}
		if !f.IsFolder() {
			return printFiles(os.Stdout, []drive.File{f}, asJSON)
		}
		from = source{placeFolder, f.TargetID, mine}
	}
	files, err := c.library.list(ctx, from, refresh)
	if err != nil {
		return err
	}
	return printFiles(os.Stdout, files, asJSON)
}

// printFiles writes one file per line, or a JSON array for other programs.
func printFiles(w io.Writer, files []drive.File, asJSON bool) error {
	if !asJSON {
		var out strings.Builder
		for _, f := range files {
			name, size := oneLine(f)
			fmt.Fprintf(&out, "%10s  %-12s  %s\n", size, when(f.Modified), name)
		}
		_, err := io.WriteString(w, out.String())
		return err
	}
	type item struct {
		ID       string     `json:"id"`
		Name     string     `json:"name"`
		Type     string     `json:"type"`
		Folder   bool       `json:"folder"`
		Size     int64      `json:"size"`
		Modified *time.Time `json:"modified,omitempty"`
	}
	items := make([]item, len(files))
	for i, f := range files {
		// The target's ID, because that is what can be opened and downloaded.
		items[i] = item{ID: f.TargetID, Name: f.Name, Type: f.MIME, Folder: f.IsFolder(), Size: f.Size}
		if !f.Modified.IsZero() {
			items[i].Modified = &files[i].Modified
		}
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(items)
}

// show runs a transfer to its end while displaying it.
func show(ctx context.Context, t *transfer) error {
	var res transferDone
	if term.IsTerminal(os.Stdout.Fd()) && term.IsTerminal(os.Stdin.Fd()) {
		var err error
		if res, err = watchInTerminal(ctx, t); err != nil {
			return err
		}
	} else {
		res = logProgress(ctx, t)
	}
	if res.summary != "" && !errors.Is(res.err, context.Canceled) {
		fmt.Println(res.summary) // after a failure this says what did get through
	}
	return res.err
}

// logProgress is for output that goes to a file or another program.
func logProgress(ctx context.Context, t *transfer) transferDone {
	fmt.Println(t.title)
	done := make(chan transferDone, 1)
	go func() { done <- t.start(ctx) }()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for n := 1; ; n++ {
		select {
		case res := <-done:
			return res
		case now := <-tick.C:
			t.tick(now)
			if n%5 == 0 {
				fmt.Println(t.meter.View(20)) // too narrow for a bar, so text only
			}
		}
	}
}

// transferView shows one transfer in place, without taking over the screen.
type transferView struct {
	t      *transfer
	ctx    context.Context
	cancel context.CancelFunc
	width  int
	res    *transferDone
}

func watchInTerminal(ctx context.Context, t *transfer) (transferDone, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	v := &transferView{t: t, ctx: ctx, cancel: cancel, width: 80}
	_, err := tea.NewProgram(v, tea.WithoutSignalHandler()).Run()
	if err != nil {
		return transferDone{}, err
	}
	if v.res == nil {
		return transferDone{}, context.Canceled
	}
	return *v.res, nil
}

func (v *transferView) Init() tea.Cmd {
	return tea.Batch(func() tea.Msg { return v.t.start(v.ctx) }, tickCmd())
}

type tickMsg time.Time

func tickCmd() tea.Cmd {
	return tea.Tick(refreshRate, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (v *transferView) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		v.width = msg.Width
	case tickMsg:
		v.t.tick(time.Time(msg))
		return v, tickCmd()
	case transferDone:
		v.res = &msg
		return v, tea.Quit
	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" {
			if v.ctx.Err() != nil {
				return v, tea.Quit // asked twice, so don't wait for cleanup
			}
			v.cancel()
		}
	}
	return v, nil
}

func (v *transferView) View() tea.View {
	if v.res != nil {
		return tea.NewView("")
	}
	return tea.NewView(v.t.view(v.width) + "\n" + wrapHelp("ctrl+c cancel", v.width))
}
