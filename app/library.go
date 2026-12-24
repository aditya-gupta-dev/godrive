package app

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aditya-gupta-dev/godrive/cache"
	"github.com/aditya-gupta-dev/godrive/drive"
)

// library is Drive with a memory. It saves every folder listing to disk and asks
// Drive again only when needed:
//
//   - Drive keeps a log of changes. One small request to it covers all saved
//     folders of My Drive, and only folders with changes are listed again.
//   - The log is not complete for things other people own, so their listings
//     simply expire after a short time.
//   - Changes made through the library forget the folders they affect.
type library struct {
	*drive.Client
	store *cache.Store

	mu sync.Mutex
	// edition counts the times listings were forgotten. A listing requested
	// before and received after may be out of date, so it is not saved.
	edition int
}

const (
	checkEvery   = 10 * time.Second // how long an answer from the change log is trusted
	trustMine    = 15 * time.Minute // a safety net, in case the log misses something
	trustOthers  = time.Minute
	trustAccount = 10 * time.Minute
	keepUnused   = 30 * 24 * time.Hour
	maxLogPages  = 5 // beyond this, starting over is quicker
)

// logState is how far the change log has been read.
type logState struct {
	Token   string
	Root    string // the real ID of My Drive, which the log uses
	Checked time.Time
}

// source is something that can be listed.
type source struct {
	kind placeKind
	id   string // of a folder
	mine bool   // it is inside My Drive, so the change log covers it
}

const folderKey = "list/folder/"

func (s source) key() string {
	switch s.kind {
	case placeShared:
		return "list/shared"
	case placeDrives:
		return "list/drives"
	}
	return folderKey + s.id
}

// peek returns the saved listing, however old, without asking Drive.
func (l *library) peek(s source) (files []drive.File, ok bool) {
	_, ok = l.store.Get(s.key(), &files)
	return files, ok
}

// list returns an up-to-date listing. fresh skips the cache.
func (l *library) list(ctx context.Context, s source, fresh bool) ([]drive.File, error) {
	if !fresh {
		if files, ok, err := l.current(ctx, s); ok || err != nil {
			return files, err
		}
	}
	state, edition, err := l.begin(ctx)
	if err != nil {
		return nil, err
	}
	var files []drive.File
	switch s.kind {
	case placeShared:
		files, err = l.Client.SharedWithMe(ctx)
	case placeDrives:
		files, err = l.Client.SharedDrives(ctx)
	default:
		files, err = l.Client.List(ctx, s.id)
	}
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var now logState
	l.store.Get("log", &now)
	if edition == l.edition && now.Token == state.Token {
		_ = l.store.Put(s.key(), files) // failing only costs a request next time
	}
	return files, nil
}

// current returns the saved listing if it is known to be up to date.
func (l *library) current(ctx context.Context, s source) (files []drive.File, ok bool, err error) {
	saved, ok := l.store.Get(s.key(), &files)
	if !ok {
		return nil, false, nil
	}
	trust := trustOthers
	if s.mine {
		trust = trustMine
		if err := l.readLog(ctx); err != nil {
			return nil, false, err
		}
		files = nil
		if saved, ok = l.store.Get(s.key(), &files); !ok { // the log mentioned it
			return nil, false, nil
		}
	}
	return files, recent(saved, trust), nil
}

func recent(t time.Time, limit time.Duration) bool {
	age := time.Since(t)
	return age >= 0 && age < limit // negative when the clock was changed
}

// begin prepares for saving a listing: the log position has to be older than the
// listing, or changes in between would go unnoticed.
func (l *library) begin(ctx context.Context) (logState, int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var state logState
	if _, ok := l.store.Get("log", &state); ok {
		return state, l.edition, nil
	}
	state, err := l.startOver(ctx)
	return state, l.edition, err
}

// startOver forgets everything and begins at the end of the log. l.mu is held.
func (l *library) startOver(ctx context.Context) (logState, error) {
	l.edition++
	_ = l.store.Clear()
	token, err := l.Client.ChangeToken(ctx)
	if err != nil {
		return logState{}, err
	}
	root, err := l.Client.Get(ctx, drive.RootID)
	if err != nil {
		return logState{}, err
	}
	state := logState{Token: token, Root: root.ID, Checked: time.Now()}
	_ = l.store.Put("log", state)
	return state, nil
}

// readLog forgets the listings that changed since the last time.
func (l *library) readLog(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	var state logState
	if _, ok := l.store.Get("log", &state); !ok {
		_, err := l.startOver(ctx)
		return err
	}
	if recent(state.Checked, checkEvery) {
		return nil
	}
	started := time.Now()
	var all []drive.Change
	for page := 1; ; page++ {
		changes, next, more, err := l.Client.Changes(ctx, state.Token)
		var refused *drive.Error
		if errors.As(err, &refused) && slices.Contains([]int{http.StatusBadRequest, http.StatusNotFound, http.StatusGone}, refused.Status) || page > maxLogPages {
			_, err := l.startOver(ctx) // the saved position is no longer valid, or far behind
			return err
		}
		if err != nil {
			return err
		}
		all = append(all, changes...)
		state.Token = next
		if !more {
			break
		}
	}
	l.forget(state.Root, all...)
	state.Checked = started
	_ = l.store.Put("log", state)
	return nil
}

// forget drops every saved listing that shows a changed file or should now. l.mu
// is held.
func (l *library) forget(root string, changes ...drive.Change) {
	if len(changes) == 0 {
		return
	}
	l.edition++
	drop := func(folder string) {
		if folder == root {
			folder = drive.RootID // the name listings are saved under
		}
		l.store.Delete(folderKey + folder)
	}
	changed := map[string]bool{}
	for _, c := range changes {
		changed[c.FileID] = true
		for _, p := range c.Parents {
			drop(p)
		}
		if c.Gone {
			drop(c.FileID)
		}
	}
	l.store.Each("list/", func(key string, decode func(any) bool) {
		var files []drive.File
		if !decode(&files) || slices.ContainsFunc(files, func(f drive.File) bool { return changed[f.ID] }) {
			l.store.Delete(key)
		}
	})
}

// changed forgets listings after a change made by this program: to a file, to
// the contents of folders, or both.
func (l *library) changed(fileID string, folders ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var state logState
	l.store.Get("log", &state)
	l.forget(state.Root, drive.Change{FileID: fileID, Parents: folders})
}

// The methods below replace those of drive.Client. They forget listings even
// after an error, since a request can fail after Drive has acted on it.

func (l *library) Mkdir(ctx context.Context, name, parentID string) (string, error) {
	defer l.changed("", parentID)
	return l.Client.Mkdir(ctx, name, parentID)
}

func (l *library) Rename(ctx context.Context, id, name string) error {
	defer l.changed(id)
	return l.Client.Rename(ctx, id, name)
}

func (l *library) Trash(ctx context.Context, id string) error {
	defer l.changed(id)
	return l.Client.Trash(ctx, id)
}

func (l *library) Move(ctx context.Context, id, destID string) error {
	defer l.changed(id, destID)
	return l.Client.Move(ctx, id, destID)
}

// account returns who is signed in and how much space is used.
func (l *library) account(ctx context.Context, fresh bool) (drive.Account, error) {
	var a drive.Account
	if saved, ok := l.store.Get("account", &a); ok && !fresh && recent(saved, trustAccount) {
		return a, nil
	}
	a, err := l.Client.Account(ctx)
	if err == nil {
		_ = l.store.Put("account", a)
	}
	return a, err
}

// resolve finds a file by path or link, using saved listings where possible. mine
// is whether it is inside My Drive.
func (l *library) resolve(ctx context.Context, spec string, fresh bool) (f drive.File, mine bool, err error) {
	mine = !strings.Contains(spec, "://") // a link can lead anywhere
	f, err = l.Client.ResolveWith(ctx, spec, func(ctx context.Context, name string, folder drive.File) ([]drive.File, error) {
		mine = mine && !folder.Shortcut
		if !fresh {
			files, ok, err := l.current(ctx, source{placeFolder, folder.TargetID, mine})
			if err != nil {
				return nil, err
			}
			if ok {
				return slices.DeleteFunc(files, func(f drive.File) bool { return !strings.EqualFold(f.Name, name) }), nil
			}
		}
		return l.Client.Find(ctx, name, folder.TargetID)
	})
	return f, mine && !f.Shortcut, err
}

// resolveFolder returns the ID of the folder at a path or link.
func (l *library) resolveFolder(ctx context.Context, spec string) (string, error) {
	f, _, err := l.resolve(ctx, spec, false)
	if err == nil && !f.IsFolder() {
		return "", errors.New(clean(f.Name) + " is a file, not a folder")
	}
	return f.TargetID, err
}
