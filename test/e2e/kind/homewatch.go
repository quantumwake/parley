package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// realDirs are the real HOME's parley and statefs directories. The
// harness lists them (names, sizes, mtimes) and never opens a file in
// them.
var realDirs = []string{".statefs-ai", ".statefs", ".parley"}

// entry is one listed path.
type entry struct {
	size  int64
	mtime time.Time
	dir   bool
}

// listing is a recursive listing of the real dirs, keyed by path.
type listing map[string]entry

// listReal walks each real dir with Lstat-only information (WalkDir's
// DirEntry.Info), so no file is opened. Every entry is listed; a directory
// that cannot be walked is an error, never a silently shorter listing.
func listReal(home string) (listing, error) {
	l := listing{}
	for _, d := range realDirs {
		root := filepath.Join(home, d)
		err := filepath.WalkDir(root, func(p string, de fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil // absent, or removed while walking by a live session
				}

				return err
			}

			info, err := de.Info()
			if errors.Is(err, fs.ErrNotExist) {
				return nil // removed while walking: a live session's temp file
			}

			if err != nil {
				return err
			}

			l[p] = entry{size: info.Size(), mtime: info.ModTime(), dir: de.IsDir()}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("listing %s: %w", root, err)
		}
	}

	return l, nil
}

// homeDiff is what changed between two listings.
type homeDiff struct {
	added, removed, changed []string
}

func diffListings(before, after listing) homeDiff {
	var d homeDiff
	for p, a := range after {
		b, ok := before[p]
		switch {
		case !ok:
			d.added = append(d.added, p)
		case !a.dir && (a.size != b.size || !a.mtime.Equal(b.mtime)):
			d.changed = append(d.changed, p)
		}
	}

	for p := range before {
		if _, ok := after[p]; !ok {
			d.removed = append(d.removed, p)
		}
	}

	sort.Strings(d.added)
	sort.Strings(d.removed)
	sort.Strings(d.changed)
	return d
}

// ours lists the paths in d that carry one of marks: the run tag, or a
// path this run's parley would create (an identity named after an actor).
func (d homeDiff) ours(marks []string) []string {
	var out []string
	for _, group := range [][]string{d.added, d.changed} {
		for _, p := range group {
			for _, m := range marks {
				if strings.Contains(filepath.Base(p), m) || strings.Contains(p, string(os.PathSeparator)+m+string(os.PathSeparator)) {
					out = append(out, p)
					break
				}
			}
		}
	}

	return out
}

func (d homeDiff) summary() string {
	return fmt.Sprintf("%d added, %d changed, %d removed", len(d.added), len(d.changed), len(d.removed))
}

// writtenUnder lists every file under root, relative to it: what parley
// wrote into the throwaway HOME despite the recipe's explicit paths.
func writtenUnder(root string) []string {
	var out []string
	_ = filepath.WalkDir(root, func(p string, de fs.DirEntry, err error) error {
		if err != nil || de.IsDir() {
			return nil
		}

		rel, _ := filepath.Rel(root, p)
		out = append(out, rel)
		return nil
	})

	sort.Strings(out)
	return out
}
