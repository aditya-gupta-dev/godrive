package drive

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var link = regexp.MustCompile(`^https?://(?:drive|docs)\.google\.com/.*(?:/folders/|/d/|[?&]id=)([\w-]+)`)

// Resolve finds a file or folder by its My Drive path, such as "Photos/2024", or
// by a link copied from Drive's website. An empty path is My Drive itself.
func (c *Client) Resolve(ctx context.Context, spec string) (File, error) {
	return c.ResolveWith(ctx, spec, func(ctx context.Context, name string, folder File) ([]File, error) {
		return c.Find(ctx, name, folder.TargetID)
	})
}

// ResolveWith is Resolve with another way to look up a name in a folder, such as
// a cache.
func (c *Client) ResolveWith(ctx context.Context, spec string, find func(ctx context.Context, name string, folder File) ([]File, error)) (File, error) {
	if m := link.FindStringSubmatch(spec); m != nil {
		return c.Get(ctx, m[1])
	}
	at, seen := File{ID: RootID, TargetID: RootID, Name: "My Drive", MIME: FolderMIME}, "My Drive"
	parts := slices.DeleteFunc(strings.Split(spec, "/"), func(s string) bool { return s == "" })
	for i, part := range parts {
		found, err := find(ctx, part, at)
		if err != nil {
			return File{}, err
		}
		what := "file or folder"
		if i < len(parts)-1 { // only a folder can have something inside
			what = "folder"
			found = keep(found, File.IsFolder)
		}
		// Drive may ignore case, so prefer names that are exactly the same.
		if exact := keep(found, func(f File) bool { return f.Name == part }); len(exact) > 0 {
			found = exact
		}
		switch len(found) {
		case 0:
			return File{}, fmt.Errorf("there is no %s %q in %s", what, part, seen)
		case 1:
			at, seen = found[0], seen+"/"+found[0].Name
		default:
			return File{}, fmt.Errorf("%d items in %s are named %q; use the link from drive.google.com instead", len(found), seen, part)
		}
	}
	return at, nil
}

func keep(files []File, ok func(File) bool) []File {
	return slices.DeleteFunc(slices.Clone(files), func(f File) bool { return !ok(f) })
}
