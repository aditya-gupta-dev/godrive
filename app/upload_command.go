package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/term"
)

func parseUpload(args []string) (paths []string, to string, err error) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		value, joined := strings.CutPrefix(arg, "--to=")
		switch {
		case arg == "--":
			paths = append(paths, args[i+1:]...)
			i = len(args)
		case joined:
			to = value
		case arg == "--to":
			if i++; i == len(args) {
				return nil, "", errors.New("--to needs a folder")
			}
			to = args[i]
		case strings.HasPrefix(arg, "-"):
			return nil, "", fmt.Errorf("unknown option %s (for a file with that name, use ./%s)", arg, arg)
		default:
			paths = append(paths, arg)
		}
	}
	if len(paths) == 0 {
		return nil, "", errors.New("usage: godrive upload <path>... [--to folder]")
	}
	return paths, to, nil
}

func (a *App) uploadCommand(ctx context.Context, args []string) error {
	paths, to, err := parseUpload(args)
	if err != nil {
		return err
	}
	// Catch typos before anything touches the network.
	for _, p := range paths {
		if _, err := os.Stat(p); err != nil {
			return err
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
	t := newUpload(c, paths, title+" to "+dest, dest, func(ctx context.Context) (string, error) {
		return c.drive.ResolveFolder(ctx, to)
	})

	var res transferDone
	if term.IsTerminal(os.Stdout.Fd()) && term.IsTerminal(os.Stdin.Fd()) {
		res, err = watchInTerminal(ctx, t)
	} else {
		res = logProgress(ctx, t)
	}
	if err != nil {
		return err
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

// uploadView shows one transfer in place, without taking over the screen.
type uploadView struct {
	t      *transfer
	ctx    context.Context
	cancel context.CancelFunc
	width  int
	res    *transferDone
}

func watchInTerminal(ctx context.Context, t *transfer) (transferDone, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	v := &uploadView{t: t, ctx: ctx, cancel: cancel, width: 80}
	_, err := tea.NewProgram(v, tea.WithoutSignalHandler()).Run()
	if err != nil {
		return transferDone{}, err
	}
	if v.res == nil {
		return transferDone{}, context.Canceled
	}
	return *v.res, nil
}

func (v *uploadView) Init() tea.Cmd {
	return tea.Batch(func() tea.Msg { return v.t.start(v.ctx) }, tickCmd())
}

type tickMsg time.Time

func tickCmd() tea.Cmd {
	return tea.Tick(refreshRate, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (v *uploadView) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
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

func (v *uploadView) View() tea.View {
	if v.res != nil {
		return tea.NewView("")
	}
	return tea.NewView(v.t.view(v.width) + "\n" + wrapHelp("ctrl+c cancel", v.width))
}
