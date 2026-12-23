// Package picker is a small terminal widget for choosing a local file or folder.
// Pass key names, as reported by Bubble Tea, to Key and draw View.
package picker

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type entry struct {
	name string
	dir  bool
}

// Picker shows the contents of one local folder at a time.
type Picker struct {
	Dir     string
	Hidden  bool // show names starting with a dot
	Err     error
	entries []entry
	pos     int
}

func New(dir string) *Picker {
	p := &Picker{Dir: dir}
	p.read("")
	return p
}

// read loads Dir and puts the cursor on the entry called selected.
func (p *Picker) read(selected string) {
	p.entries, p.pos = nil, 0
	list, err := os.ReadDir(p.Dir)
	p.Err = err
	for _, e := range list {
		if !p.Hidden && strings.HasPrefix(e.Name(), ".") {
			continue
		}
		dir := e.IsDir()
		if e.Type()&os.ModeSymlink != 0 {
			info, err := os.Stat(filepath.Join(p.Dir, e.Name()))
			dir = err == nil && info.IsDir()
		}
		p.entries = append(p.entries, entry{e.Name(), dir})
	}
	slices.SortStableFunc(p.entries, func(a, b entry) int {
		if a.dir != b.dir {
			if a.dir {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.name), strings.ToLower(b.name))
	})
	p.pos = max(0, slices.IndexFunc(p.entries, func(e entry) bool { return e.name == selected }))
}

// Key handles a key press. It returns the chosen path, or "" if nothing has been
// chosen yet. Enter opens folders and chooses files; space chooses either.
func (p *Picker) Key(key string) string {
	last := len(p.entries) - 1
	switch key {
	case "up", "k":
		p.pos--
	case "down", "j":
		p.pos++
	case "pgup":
		p.pos -= 10
	case "pgdown":
		p.pos += 10
	case "home", "g":
		p.pos = 0
	case "end", "G":
		p.pos = last
	case "left", "h", "backspace":
		from := filepath.Base(p.Dir)
		p.Dir = filepath.Dir(p.Dir)
		p.read(from)
		return ""
	case ".":
		p.Hidden = !p.Hidden
		p.read("")
		return ""
	case "enter", "right", "l", "space":
		if last < 0 {
			return ""
		}
		e := p.entries[p.pos]
		path := filepath.Join(p.Dir, e.name)
		if key == "space" || key == "enter" && !e.dir {
			return path
		}
		if e.dir {
			p.Dir = path
			p.read("")
		}
		return ""
	}
	p.pos = max(0, min(p.pos, last))
	return ""
}

// View draws exactly height lines, each at most width cells wide.
func (p *Picker) View(width, height int) string {
	lines := make([]string, 0, height)
	add := func(style lipgloss.Style, text string) {
		if len(lines) < height {
			lines = append(lines, style.Render(ansi.Truncate(text, width, "…")))
		}
	}
	plain := lipgloss.NewStyle()
	add(plain.Bold(true), clean(p.Dir))
	rows := max(1, height-1)
	switch {
	case p.Err != nil:
		add(plain.Foreground(lipgloss.Color("1")), p.Err.Error())
	case len(p.entries) == 0:
		add(plain.Faint(true), "  Nothing here")
	}
	// Keep the cursor on screen, centred where possible.
	first := max(0, min(p.pos-rows/2, len(p.entries)-rows))
	for i := first; i < min(len(p.entries), first+rows); i++ {
		e, style, prefix := p.entries[i], plain, "  "
		name := clean(e.name)
		if e.dir {
			name += "/"
			style = style.Foreground(lipgloss.Color("4"))
		}
		if i == p.pos {
			style, prefix = plain.Bold(true).Reverse(true).Foreground(lipgloss.Color("4")), "> "
		}
		if i == p.pos { // a full-width bar
			name = ansi.Truncate(name, max(0, width-2), "…")
			name += strings.Repeat(" ", max(0, width-2-lipgloss.Width(name)))
		}
		add(style, prefix+name)
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

// clean stops control characters in file names from reaching the terminal.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r >= 0x7f && r < 0xa0 {
			return '�'
		}
		return r
	}, s)
}
