package app

import (
	"context"
	"fmt"
	"sync"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/aditya-gupta-dev/godrive/download"
	"github.com/aditya-gupta-dev/godrive/drive"
	"github.com/aditya-gupta-dev/godrive/meter"
	"github.com/aditya-gupta-dev/godrive/upload"
)

const refreshRate = 100 * time.Millisecond

// transfer is an upload or download shown on screen. The work runs in its own
// goroutine and only shares the fields under mu with the UI.
type transfer struct {
	title  string
	run    func(ctx context.Context, t *transfer) (summary string, err error)
	folder string // ID of the Drive folder that changes, if any
	meter  *meter.Meter
	cancel context.CancelFunc

	mu          sync.Mutex
	done, total int64
	detail      string
	retrying    bool
}

type transferDone struct {
	t       *transfer
	summary string
	err     error
}

// start does the work and reports the result. It blocks.
func (t *transfer) start(ctx context.Context) transferDone {
	summary, err := t.run(ctx, t)
	return transferDone{t, summary, err}
}

// tick samples progress for the speed display.
func (t *transfer) tick(now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.meter.Update(now, t.done, t.total)
}

// view draws two lines: what is happening, and how far along it is.
func (t *transfer) view(width int) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	line := t.title
	if t.detail != "" {
		line += "  " + faint.Render(t.detail)
	}
	bar := t.meter.View(width)
	switch {
	case t.retrying:
		bar = warn.Render("Connection lost, retrying...")
	case t.total > 0 && t.done >= t.total:
		bar = faint.Render("Waiting for Google Drive to finish...")
	}
	return ansi.Truncate(line, width, "…") + "\n" + lipgloss.NewStyle().MaxWidth(width).Render(bar)
}

// newUpload sends paths to a folder, which resolve looks up when the time comes.
// Subfolders are only included if recursive is set.
func newUpload(c *clients, paths []string, recursive bool, title, folderName string, resolve func(context.Context) (string, error)) *transfer {
	return &transfer{title: title, meter: meter.New(), run: func(ctx context.Context, t *transfer) (string, error) {
		scan := upload.ScanTop
		if recursive {
			scan = upload.Scan
		}
		plan, err := scan(paths...)
		if err != nil {
			return "", err
		}
		folder, err := resolve(ctx)
		if err != nil {
			return "", err
		}
		sent := 0
		defer c.library.changed("", folder)
		err = c.upload.Run(ctx, plan, folder, func(p upload.Progress) {
			t.mu.Lock()
			defer t.mu.Unlock()
			sent = p.FilesDone
			t.done, t.total, t.retrying = p.Sent, p.Total, p.Retrying
			if p.Files > 1 {
				t.detail = fmt.Sprintf("file %d of %d: %s", min(p.FilesDone+1, p.Files), p.Files, clean(p.Name))
			}
		})
		t.mu.Lock()
		defer t.mu.Unlock()
		summary := fmt.Sprintf("Uploaded %s to %s", plural(sent, "file", "files"), folderName)
		if plan.Skipped > 0 {
			summary += fmt.Sprintf(" (skipped %s)", plural(plan.Skipped, "link or special file", "links and special files"))
		}
		if plan.LeftOut > 0 {
			summary += fmt.Sprintf(" (left out %s; -r includes everything)", plural(plan.LeftOut, "subfolder", "subfolders"))
		}
		return summary, err
	}}
}

func newDownload(c *clients, f drive.File, dir string) *transfer {
	return &transfer{title: "Downloading " + clean(f.Name), meter: meter.New(), run: func(ctx context.Context, t *transfer) (string, error) {
		path, err := c.download.Run(ctx, download.File{ID: f.TargetID, Name: f.Name, MIME: f.MIME}, dir, func(p download.Progress) {
			t.mu.Lock()
			defer t.mu.Unlock()
			t.done, t.total = p.Received, p.Total
		})
		return "Saved " + path, err
	}}
}
