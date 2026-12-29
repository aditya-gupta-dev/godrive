package upload

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

type item struct {
	path   string
	name   string
	parent int // index of the containing folder in Plan.items, or -1
	dir    bool
	size   int64
}

// Plan is a list of local files and folders to upload.
type Plan struct {
	items   []item
	Files   int
	Bytes   int64
	Skipped int // links and special files found inside folders
	LeftOut int // subfolders that ScanTop did not go into
}

// Scan works out what uploading paths involves. Folders include their contents.
func Scan(paths ...string) (*Plan, error) { return scan(paths, true) }

// ScanTop is like Scan, but leaves out the subfolders of folders.
func ScanTop(paths ...string) (*Plan, error) { return scan(paths, false) }

func scan(paths []string, recursive bool) (*Plan, error) {
	p := &Plan{}
	for _, path := range paths {
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(abs)
		if err != nil {
			return nil, err
		}
		switch {
		case info.IsDir():
			if err := p.addTree(abs, recursive); err != nil {
				return nil, err
			}
		case info.Mode().IsRegular():
			p.addFile(abs, filepath.Base(abs), -1, info.Size())
		default:
			return nil, fmt.Errorf("%s is not a regular file or folder", path)
		}
	}
	return p, nil
}

func (p *Plan) addFile(path, name string, parent int, size int64) {
	p.items = append(p.items, item{path: path, name: name, parent: parent, size: size})
	p.Files++
	p.Bytes += size
}

func (p *Plan) addTree(abs string, recursive bool) error {
	// WalkDir does not follow links, so resolve the starting folder first.
	root, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return err
	}
	index := map[string]int{}
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		parent, name := -1, filepath.Base(abs)
		if path != root {
			parent, name = index[filepath.Dir(path)], d.Name()
		}
		switch {
		case d.IsDir() && path != root && !recursive:
			p.LeftOut++
			return fs.SkipDir
		case d.IsDir():
			index[path] = len(p.items)
			p.items = append(p.items, item{path: path, name: name, parent: parent, dir: true})
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				return err
			}
			p.addFile(path, name, parent, info.Size())
		default:
			p.Skipped++
		}
		return nil
	})
}
