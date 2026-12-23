package meter

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
)

func TestMeter(t *testing.T) {
	m := New()
	now := time.Now()
	for i := range 101 {
		m.Update(now.Add(time.Duration(i)*100*time.Millisecond), int64(i)<<20, 400<<20)
	}
	if s := m.Speed() / (1 << 20); s < 9.9 || s > 10.1 {
		t.Errorf("speed is %.1f MB/s, want 10", s)
	}
	for _, w := range []int{100, 60, 20, 1} {
		v := m.View(w)
		if lipgloss.Width(v) > w || strings.Contains(v, "\n") {
			t.Errorf("view does not fit %d cells: %q", w, v)
		}
	}
	if v := m.View(100); !strings.Contains(v, "25%  100.0 MB of 400.0 MB  10.0 MB/s  30s left") {
		t.Errorf("view is %q", v)
	}
	if fixed := regexp.MustCompile(`\x1b\[[0-9;:]*[34]8[;:][25][;:]`).FindString(m.View(100)); fixed != "" {
		t.Errorf("the bar uses the fixed colour %q instead of the terminal's theme", fixed)
	}
	m.Update(now.Add(11*time.Second), 0, 400<<20) // a retry from the start
	if m.Speed() != 0 {
		t.Errorf("speed after going back is %v", m.Speed())
	}
}

func TestBytes(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KB", 1<<20 - 1: "1.0 MB", 5 << 40: "5.0 TB"} {
		if got := Bytes(n); got != want {
			t.Errorf("Bytes(%d) = %q, want %q", n, got, want)
		}
	}
}
