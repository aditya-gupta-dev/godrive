package app

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aditya-gupta-dev/godrive/drive"
	"github.com/aditya-gupta-dev/godrive/drivetest"
)

const (
	callList    = "GET /drive/v3/files"
	callChanges = "GET /drive/v3/changes"
)

var root = source{kind: placeFolder, id: drive.RootID, mine: true}

type shelf struct {
	t *testing.T
	s *drivetest.Server
	l *library
}

func newShelf(t *testing.T) shelf {
	s, a := signedIn(t)
	c, err := a.connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return shelf{t, s, c.library}
}

// expect lists from and checks both the names and the requests it took.
func (sh shelf) expect(from source, names string, calls ...string) {
	sh.t.Helper()
	sh.s.Calls()
	files, err := sh.l.list(context.Background(), from, false)
	if err != nil {
		sh.t.Fatal(err)
	}
	var got []string
	for _, f := range files {
		got = append(got, f.Name)
	}
	if g := strings.Join(got, " "); g != names {
		sh.t.Errorf("listed %q, want %q", g, names)
	}
	if g := strings.Join(sh.s.Calls(), ", "); g != strings.Join(calls, ", ") {
		sh.t.Errorf("requests: %q, want %q", g, strings.Join(calls, ", "))
	}
}

// later makes the last look at the change log seem long ago.
func (sh shelf) later() {
	var state logState
	sh.l.store.Get("log", &state)
	state.Checked = state.Checked.Add(-time.Hour)
	sh.l.store.Put("log", state)
}

func TestOneRequestCoversAllFolders(t *testing.T) {
	sh := newShelf(t)
	a := sh.s.Add(drivetest.File{Name: "A", MIME: folderMIME, Parents: []string{"root"}})
	b := sh.s.Add(drivetest.File{Name: "B", MIME: folderMIME, Parents: []string{"root"}})
	x := sh.s.Add(drivetest.File{Name: "x", Parents: []string{a}})
	inA, inB := source{placeFolder, a, true}, source{placeFolder, b, true}

	sh.expect(root, "A B", "GET /drive/v3/changes/startPageToken", "GET /drive/v3/files/root", callList)
	sh.expect(inA, "x", callList)
	sh.expect(inB, "", callList)
	// Right away: nothing to ask.
	sh.expect(root, "A B")
	sh.expect(inA, "x")
	// Later, one question answers for every folder.
	sh.later()
	sh.expect(root, "A B", callChanges)
	sh.expect(inA, "x")
	sh.expect(inB, "")

	// Another device moves x from A to B: both are listed again, the root is not.
	sh.s.Edit(x, func(f *drivetest.File) { f.Parents = []string{b} })
	sh.later()
	sh.expect(root, "A B", callChanges)
	sh.expect(inA, "", callList)
	sh.expect(inB, "x", callList)

	// A new file at the top, where Drive reports the real ID of "root".
	sh.s.Add(drivetest.File{Name: "new", Parents: []string{"root"}})
	sh.later()
	sh.expect(root, "A B new", callChanges, callList)
	sh.expect(inB, "x")

	sh.s.Edit(x, func(f *drivetest.File) { f.Trashed = true })
	sh.later()
	sh.expect(inB, "", callChanges, callList)
	sh.expect(root, "A B new")
}

func TestOwnChangesShowAtOnce(t *testing.T) {
	sh := newShelf(t)
	ctx := context.Background()
	other := sh.s.Add(drivetest.File{Name: "other", MIME: folderMIME, Parents: []string{"root"}})
	inOther := source{placeFolder, other, true}
	if _, err := sh.l.list(ctx, root, false); err != nil {
		t.Fatal(err)
	}
	sh.expect(inOther, "", callList)
	id, err := sh.l.Mkdir(ctx, "made", drive.RootID)
	if err != nil {
		t.Fatal(err)
	}
	sh.expect(root, "made other", callList)
	sh.expect(inOther, "") // unaffected
	sh.l.Rename(ctx, id, "renamed")
	sh.expect(root, "other renamed", callList)
	sh.l.Move(ctx, id, other)
	sh.expect(root, "other", callList)
	sh.expect(inOther, "renamed", callList)
	sh.l.Trash(ctx, id)
	sh.expect(inOther, "", callList)
	sh.expect(root, "other")
}

func TestOthersFilesExpire(t *testing.T) {
	sh := newShelf(t)
	shared := source{kind: placeShared}
	sh.s.Add(drivetest.File{Name: "theirs", Shared: true})
	if _, err := sh.l.list(context.Background(), shared, false); err != nil {
		t.Fatal(err)
	}
	sh.expect(shared, "theirs")
	if recent(time.Now().Add(-2*time.Minute), trustOthers) || recent(time.Now().Add(time.Hour), trustOthers) {
		t.Error("an old or impossible time counts as recent")
	}
	if files, err := sh.l.list(context.Background(), shared, true); err != nil || len(files) != 1 {
		t.Errorf("fresh listing: %v %v", files, err)
	}
	if calls := sh.s.Calls(); len(calls) != 1 || calls[0] != callList {
		t.Errorf("a fresh listing took %v", calls)
	}
}

func TestRejectedLogPositionStartsOver(t *testing.T) {
	sh := newShelf(t)
	sh.s.Add(drivetest.File{Name: "a", Parents: []string{"root"}})
	if _, err := sh.l.list(context.Background(), root, false); err != nil {
		t.Fatal(err)
	}
	var state logState
	sh.l.store.Get("log", &state)
	sh.l.store.Put("log", logState{Token: "99999", Root: state.Root})
	sh.expect(root, "a", callChanges, "GET /drive/v3/changes/startPageToken", "GET /drive/v3/files/root", callList)
	sh.expect(root, "a")
}

// A listing that was already on its way when a change was made is out of date.
func TestOutdatedAnswerIsNotSaved(t *testing.T) {
	sh := newShelf(t)
	ctx := context.Background()
	if _, err := sh.l.list(ctx, root, false); err != nil {
		t.Fatal(err)
	}
	hold := &pause{RoundTripper: sh.l.HTTP.Transport, reached: make(chan bool), resume: make(chan bool)}
	hc := *sh.l.HTTP
	hc.Transport = hold
	normal := sh.l.Client
	slow := *normal
	slow.HTTP = &hc
	sh.l.Client = &slow
	done := make(chan bool)
	go func() { sh.l.list(ctx, root, true); done <- true }()
	<-hold.reached
	if _, err := normal.Mkdir(ctx, "made", drive.RootID); err != nil {
		t.Fatal(err)
	}
	sh.l.changed("", drive.RootID)
	hold.resume <- true
	<-done
	sh.l.Client = normal
	sh.expect(root, "made", callList)
}

func TestPathsUseSavedListings(t *testing.T) {
	sh := newShelf(t)
	a := sh.s.Add(drivetest.File{Name: "A", MIME: folderMIME, Parents: []string{"root"}})
	x := sh.s.Add(drivetest.File{Name: "x", Parents: []string{a}})
	ctx := context.Background()
	check := func(calls int) {
		t.Helper()
		sh.s.Calls()
		f, mine, err := sh.l.resolve(ctx, "A/x", false)
		if err != nil || f.ID != x || !mine {
			t.Errorf("got %+v %v %v", f, mine, err)
		}
		if got := sh.s.Calls(); len(got) != calls {
			t.Errorf("took %v, want %d requests", got, calls)
		}
	}
	check(2) // one per name
	sh.l.list(ctx, root, false)
	sh.l.list(ctx, source{placeFolder, a, true}, false)
	check(0)
	if _, _, err := sh.l.resolve(ctx, "A/nope", false); err == nil {
		t.Error("found a file that does not exist")
	}
	if _, err := sh.l.resolveFolder(ctx, "A/x"); err == nil {
		t.Error("a file was accepted as a folder")
	}
}

// A second run shows the saved listing before Drive has answered.
func TestSavedListingShowsInstantly(t *testing.T) {
	s, a := signedIn(t)
	s.Add(drivetest.File{Name: "report", Parents: []string{"root"}})
	start(t, a).see("report")
	d := start(t, a)
	if !strings.Contains(d.b.render(), "report") {
		t.Error("the saved listing was not shown right away")
	}
}

// pause holds back the first answer until told to go on.
type pause struct {
	http.RoundTripper
	reached, resume chan bool
	once            sync.Once
}

func (p *pause) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := p.RoundTripper.RoundTrip(r)
	p.once.Do(func() { p.reached <- true; <-p.resume })
	return resp, err
}
