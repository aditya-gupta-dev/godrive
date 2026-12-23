// Package meter draws a progress bar with amount, speed and time left.
//
//	m := meter.New()
//	m.Update(time.Now(), done, total) // several times a second
//	fmt.Println(m.View(80))
package meter

import (
	"fmt"
	"time"

	"charm.land/bubbles/v2/progress"
	"charm.land/lipgloss/v2"
)

// window is how far back speed is averaged: long enough to be steady, short
// enough to notice changes.
const window = 5 * time.Second

type sample struct {
	at   time.Time
	done int64
}

// Meter follows one transfer.
type Meter struct {
	bar     progress.Model
	samples []sample
	done    int64
	total   int64
}

func New() *Meter {
	// Colour 4 and the default colour both come from the terminal's theme.
	bar := progress.New(progress.WithColors(lipgloss.Color("4")), progress.WithFillCharacters('█', '░'), progress.WithoutPercentage())
	bar.EmptyColor = lipgloss.NoColor{}
	return &Meter{bar: bar}
}

// Update records how much is done. A total of 0 means the size is unknown.
func (m *Meter) Update(now time.Time, done, total int64) {
	if done < m.done {
		m.samples = nil // a retry went back, so old samples would skew the speed
	}
	m.done, m.total = done, total
	m.samples = append(m.samples, sample{now, done})
	for len(m.samples) > 2 && now.Sub(m.samples[1].at) >= window {
		m.samples = m.samples[1:]
	}
}

// Speed is the recent rate in bytes per second.
func (m *Meter) Speed() float64 {
	if len(m.samples) < 2 {
		return 0
	}
	first, last := m.samples[0], m.samples[len(m.samples)-1]
	elapsed := last.at.Sub(first.at).Seconds()
	if elapsed < 0.3 {
		return 0
	}
	return float64(last.done-first.done) / elapsed
}

// View renders the meter on one line of at most width cells.
func (m *Meter) View(width int) string {
	speed := m.Speed()
	if m.total <= 0 {
		return lipgloss.NewStyle().MaxWidth(width).Render(Bytes(m.done) + rate(speed))
	}
	text := fmt.Sprintf(" %3d%%  %s of %s%s", m.done*100/m.total, Bytes(m.done), Bytes(m.total), rate(speed))
	if left := m.total - m.done; left > 0 && speed > 0 {
		text += "  " + duration(time.Duration(float64(left)/speed*float64(time.Second))) + " left"
	}
	// Reserve a steady amount of room so the bar does not wobble.
	if w := width - max(lipgloss.Width(text), 52); w >= 10 {
		m.bar.SetWidth(min(w, 50))
		return m.bar.ViewAs(float64(m.done)/float64(m.total)) + text
	}
	return lipgloss.NewStyle().MaxWidth(width).Render(text[1:])
}

func rate(speed float64) string {
	if speed <= 0 {
		return ""
	}
	return "  " + Bytes(int64(speed)) + "/s"
}

func duration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", max(1, int(d.Seconds())))
	case d < time.Hour:
		return fmt.Sprintf("%dm %02ds", int(d.Minutes()), int(d.Seconds())%60)
	case d < 100*time.Hour:
		return fmt.Sprintf("%dh %02dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return "days"
}

// Bytes formats a size the way Drive does, with 1 KB being 1024 bytes.
func Bytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	v, unit := float64(n)/1024, 0
	for v >= 1023.95 && unit < 4 {
		v /= 1024
		unit++
	}
	return fmt.Sprintf("%.1f %cB", v, "KMGTP"[unit])
}
