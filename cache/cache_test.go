package cache

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestStore(t *testing.T) {
	s := &Store{Dir: filepath.Join(t.TempDir(), "c")}
	var got []string
	if _, ok := s.Get("a/1", &got); ok {
		t.Error("found a value in an empty store")
	}
	for _, k := range []string{"a/1", "a/../2", "b"} {
		if err := s.Put(k, []string{k}); err != nil {
			t.Fatal(err)
		}
	}
	saved, ok := s.Get("a/../2", &got)
	if !ok || got[0] != "a/../2" || time.Since(saved) > time.Minute {
		t.Errorf("got %v %v %v", got, saved, ok)
	}
	files, _ := os.ReadDir(s.Dir)
	for _, f := range files {
		if info, _ := f.Info(); info.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v", f.Name(), info.Mode())
		}
	}
	var keys []string
	s.Each("a/", func(k string, decode func(any) bool) {
		if !decode(&got) || got[0] != k {
			t.Errorf("%s holds %v", k, got)
		}
		keys = append(keys, k)
	})
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"a/../2", "a/1"}) || len(files) != 3 {
		t.Errorf("keys %v in %d files", keys, len(files))
	}

	os.WriteFile(s.path("b"), []byte(`{"Key":"b","Val`), 0o600)
	if _, ok := s.Get("b", &got); ok {
		t.Error("a damaged value was returned")
	}
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(s.path("a/1"), old, old)
	s.Prune(24 * time.Hour)
	if _, ok := s.Get("a/1", &got); ok {
		t.Error("an old value survived Prune")
	}
	s.Delete("a/../2")
	if _, ok := s.Get("a/../2", &got); ok {
		t.Error("a deleted value is still there")
	}
	if err := s.Clear(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.Dir); !os.IsNotExist(err) {
		t.Error("Clear left the folder behind")
	}
}
