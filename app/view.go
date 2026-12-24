package app

import (
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/aditya-gupta-dev/godrive/drive"
	"github.com/aditya-gupta-dev/godrive/meter"
)

// Only the terminal's own 16 colours are used, never fixed ones, so everything
// follows the user's theme and changes along with it.
var (
	red     = lipgloss.Color("1")
	green   = lipgloss.Color("2")
	yellow  = lipgloss.Color("3")
	blue    = lipgloss.Color("4")
	magenta = lipgloss.Color("5")
	cyan    = lipgloss.Color("6")

	plain  = lipgloss.NewStyle()
	faint  = plain.Faint(true)
	accent = plain.Bold(true).Foreground(blue)
	folder = plain.Foreground(blue)
	kind   = plain.Foreground(magenta)
	hotkey = plain.Foreground(cyan)
	good   = plain.Foreground(green)
	warn   = plain.Foreground(yellow)
	bad    = plain.Foreground(red)
	cursor = plain.Bold(true).Reverse(true).Foreground(blue)
)

// inputStyles replaces the text field's default greys.
func inputStyles() textinput.Styles {
	state := textinput.StyleState{Text: plain, Placeholder: faint, Suggestion: faint, Prompt: plain}
	s := textinput.Styles{Focused: state, Blurred: state}
	s.Cursor.Color = blue
	s.Cursor.Blink = true
	return s
}

const (
	browseHelp = "enter open  ← back  / search  u upload  d download  n new folder  r rename  m move  x trash  ctrl+r refresh  q quit"
	pickerHelp = "enter open / upload file  space upload folder  ← back  . hidden files  esc cancel"
)

func (b *browser) View() tea.View {
	v := tea.NewView(b.render())
	v.AltScreen = true
	v.WindowTitle = "godrive"
	return v
}

func (b *browser) render() string {
	if b.screen == screenBrowse {
		footer := b.footer()
		body := max(1, b.height-3-lipgloss.Height(footer))
		var content string
		if b.picker != nil {
			content = b.picker.View(b.width, body)
		} else {
			content = b.list(body)
		}
		return b.header() + "\n\n" + content + "\n" + footer
	}

	var text string
	switch b.screen {
	case screenSetup:
		text = setupSteps + "\n\nThen enter the path of the downloaded file:\n\n> " + b.prompt.input.View() + "\n\n" + wrapHelp("enter continue  esc quit", b.width)
	case screenConnect:
		text = "Connect your Google account to browse and upload to your Drive.\n\nYour browser will open so you can sign in and allow access. If Google says\nthe app isn't verified, that's your own OAuth client: choose Advanced, then\ncontinue.\n\n" +
			wrapHelp("enter connect  q quit", b.width)
	case screenWaiting:
		text = "Finish signing in with your web browser. If it didn't open, use this link:\n\n" + b.flow.URL + "\n\n" + wrapHelp("c copy link  esc cancel", b.width)
	}
	if b.status != "" {
		text += "\n\n" + b.statusLine()
	}
	return lipgloss.NewStyle().Width(max(20, b.width-2)).Padding(1, 2).Render(accent.Render("godrive") + "\n\n" + text)
}

func (b *browser) statusLine() string { return b.tone.Render(b.status) }

func (b *browser) header() string {
	names := make([]string, len(b.stack))
	for i, p := range b.stack {
		names[i] = clean(p.name)
	}
	right := ""
	if a := b.account; a.Email != "" {
		right = a.Email + "  " + meter.Bytes(a.Used)
		if a.Limit > 0 {
			right += " of " + meter.Bytes(a.Limit)
		}
		right += " used"
	}
	room := b.width - lipgloss.Width(right) - 2
	if room < 30 {
		right, room = "", b.width
	}
	// Cut long paths from the left: the end says where you are.
	left := strings.Join(names, " / ")
	if w := lipgloss.Width(left); w > room {
		left = ansi.TruncateLeft(left, w-room+1, "…")
	}
	gap := strings.Repeat(" ", max(0, b.width-lipgloss.Width(left)-lipgloss.Width(right)))
	return accent.Render(left) + gap + faint.Render(right)
}

func (b *browser) footer() string {
	var lines []string
	if len(b.transfers) > 0 {
		lines = append(lines, "", b.transfers[0].view(b.width))
	}
	lines = append(lines, "")
	fit := func(s string) string { return ansi.Truncate(s, b.width, "…") }
	switch {
	case b.quitting:
		return strings.Join(append(lines, "Cancelling..."), "\n")
	case b.confirm != nil:
		return strings.Join(append(lines, fit(warn.Render(b.confirm.question+" y/n"))), "\n")
	case b.prompt != nil:
		in := &b.prompt.input
		in.SetWidth(max(10, b.width-lipgloss.Width(b.prompt.title)-4))
		in.SetCursor(in.Position()) // makes it scroll to fit the new width
		return strings.Join(append(lines, accent.Render(b.prompt.title+": ")+b.prompt.input.View(), wrapHelp("enter ok  esc cancel", b.width)), "\n")
	}
	switch {
	case b.status != "":
		lines = append(lines, fit(b.statusLine()))
	case b.moving != nil:
		lines = append(lines, fit(warn.Render("Moving "+clean(b.moving.Name)+": open the destination and press p, or esc to cancel")))
	}
	help := browseHelp
	if b.picker != nil {
		help = pickerHelp
	} else if len(b.transfers) > 0 {
		help = "c cancel transfer  " + help
		if n := len(b.transfers) - 1; n > 0 {
			help = fmt.Sprintf("%d queued  ", n) + help
		}
	}
	return strings.Join(append(lines, wrapHelp(help, b.width)), "\n")
}

// wrapHelp highlights the key in each "key action" pair and breaks lines only
// between pairs.
func wrapHelp(help string, width int) string {
	var lines []string
	line := ""
	for pair := range strings.SplitSeq(help, "  ") {
		key, action, _ := strings.Cut(pair, " ")
		pair = hotkey.Render(key) + faint.Render(" "+action)
		if line != "" && lipgloss.Width(line+"  "+pair) > width {
			lines = append(lines, line)
			line = ""
		}
		if line != "" {
			line += "  "
		}
		line += pair
	}
	return strings.Join(append(lines, line), "\n")
}

// rows is how many files fit on screen.
func (b *browser) rows() int { return max(1, b.height-3-lipgloss.Height(b.footer())) }

func (b *browser) list(height int) string {
	p := b.here()
	lines := make([]string, 0, height)
	switch {
	case p.err != nil && len(p.files) == 0:
		lines = append(lines, faint.Render("  Could not load this. Press ctrl+r to try again."))
	case p.loading != 0 && !p.loaded && len(p.files) == 0:
		lines = append(lines, faint.Render("  Loading..."))
	case len(p.files) == 0:
		lines = append(lines, faint.Render("  Nothing here"))
	}
	rows := height
	if p.more {
		rows = max(1, rows-1)
	}
	// Keep the cursor on screen, centred where possible.
	first := max(0, min(p.pos-rows/2, len(p.files)-rows))
	for i := first; i < min(len(p.files), first+rows); i++ {
		lines = append(lines, row(p.files[i], b.width, i == p.pos, p.kind == placeTop))
	}
	if p.more && len(lines) < height {
		lines = append(lines, faint.Render(fmt.Sprintf("  Showing the first %d matches", drive.SearchLimit)))
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

// oneLine describes a file in a form safe to print.
func oneLine(f drive.File) (name, size string) {
	name = clean(strings.ReplaceAll(f.Name, "\n", " "))
	size = f.Kind()
	if f.IsFolder() {
		name += "/"
	} else if size == "" {
		size = meter.Bytes(f.Size)
	}
	if f.Shortcut {
		name += " ↗"
	}
	return name, size
}

func row(f drive.File, width int, selected, nameOnly bool) string {
	name, size := oneLine(f)
	style := plain
	if f.IsFolder() {
		style = folder
	}
	date, last := "", ""
	if !nameOnly && width >= 45 {
		last = fmt.Sprintf("  %10s", size)
		if width >= 65 {
			date = fmt.Sprintf("  %-12s", when(f.Modified))
		}
	}
	marker := "  "
	if selected {
		marker = "> "
	}
	room := max(1, width-lipgloss.Width(date+last)-3)
	name = ansi.Truncate(name, room, "…")
	name += strings.Repeat(" ", max(0, room-lipgloss.Width(name)))
	if selected {
		return cursor.Render(marker + name + date + last + " ")
	}
	lastStyle := faint
	if f.Kind() != "" {
		lastStyle = kind
	}
	return style.Render(marker+name) + faint.Render(date) + lastStyle.Render(last)
}

func when(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	t = t.Local()
	if now := time.Now(); t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return "Today " + t.Format("15:04")
	}
	return t.Format("2 Jan 2006")
}
