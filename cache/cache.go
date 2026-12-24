// Package cache keeps JSON values on disk between runs of a program. It uses
// only the standard library.
//
//	store := &cache.Store{Dir: "/home/me/.cache/myapp"}
//	store.Put("greeting", "hello")
//	var s string
//	saved, ok := store.Get("greeting", &s)
//
// Several programs may share a Dir: every value is replaced in one step, so
// readers never see half of one.
package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Store is a folder of cached values. Only the current user can read them.
type Store struct {
	Dir string // must be used for nothing else, as Clear deletes it
}

type entry struct {
	Key   string
	Saved time.Time
	Value json.RawMessage
}

// path hashes the key, since keys may hold characters file names cannot.
func (s *Store) path(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(s.Dir, hex.EncodeToString(sum[:])+".json")
}

func read(path string) (entry, bool) {
	var e entry
	data, err := os.ReadFile(path)
	return e, err == nil && json.Unmarshal(data, &e) == nil
}

// Get loads the value saved under key into v and returns when it was saved. ok is
// false when there is none, or when it is damaged.
func (s *Store) Get(key string, v any) (saved time.Time, ok bool) {
	e, ok := read(s.path(key))
	if !ok || e.Key != key || json.Unmarshal(e.Value, v) != nil {
		return time.Time{}, false
	}
	return e.Saved, true
}

// Put saves v under key.
func (s *Store) Put(key string, v any) error {
	value, err := json.Marshal(v)
	if err != nil {
		return err
	}
	data, err := json.Marshal(entry{key, time.Now(), value})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.Dir, ".tmp-*") // created with mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path(key))
}

// Delete forgets the value saved under key, if any.
func (s *Store) Delete(key string) { _ = os.Remove(s.path(key)) }

// Clear forgets everything.
func (s *Store) Clear() error {
	// Moving the folder away first clears it in one step, even while other
	// values are being saved.
	old := fmt.Sprintf("%s.old-%d", s.Dir, time.Now().UnixNano())
	if err := os.Rename(s.Dir, old); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return os.RemoveAll(old)
}

// Each calls fn for every value whose key starts with prefix. decode loads the
// value, like Get does.
func (s *Store) Each(prefix string, fn func(key string, decode func(v any) bool)) {
	files, _ := filepath.Glob(filepath.Join(s.Dir, "*.json"))
	for _, path := range files {
		if e, ok := read(path); ok && strings.HasPrefix(e.Key, prefix) {
			fn(e.Key, func(v any) bool { return json.Unmarshal(e.Value, v) == nil })
		}
	}
}

// Prune forgets values saved longer ago than age.
func (s *Store) Prune(age time.Duration) {
	files, _ := os.ReadDir(s.Dir)
	for _, f := range files {
		if info, err := f.Info(); err == nil && time.Since(info.ModTime()) > age {
			_ = os.Remove(filepath.Join(s.Dir, f.Name()))
		}
	}
}
