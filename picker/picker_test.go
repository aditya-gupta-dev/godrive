package picker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPicker(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "sub", "empty"), 0o755)
	os.WriteFile(filepath.Join(dir, "a.txt"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, ".secret"), nil, 0o644)
	p := New(dir)
	if v := p.View(40, 6); strings.Contains(v, ".secret") || strings.Count(v, "\n") != 5 {
		t.Errorf("view is %q", v)
	}
	if got := p.Key("space"); got != filepath.Join(dir, "sub") {
		t.Errorf("space on a folder chose %q", got)
	}
	if got := p.Key("enter"); got != "" || p.Dir != filepath.Join(dir, "sub") {
		t.Errorf("enter on a folder chose %q in %s", got, p.Dir)
	}
	p.Key("enter")
	for _, k := range []string{"enter", "down", "end", "up", "space"} { // nothing to select here
		if got := p.Key(k); got != "" {
			t.Errorf("%s chose %q in an empty folder", k, got)
		}
	}
	p.Key("backspace")
	p.Key("backspace")
	p.Key("down")
	if got := p.Key("enter"); got != filepath.Join(dir, "a.txt") {
		t.Errorf("enter on a file chose %q", got)
	}
}
