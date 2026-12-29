// Package bg joins a background agent (pkg/seat) to parley: the channels that
// it follows, and its files on this machine.
package bg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/quantumwake/parley/pkg/seat"
)

// File is one JSON file of an agent. Write has it on the disk when it comes
// back, and a stop in the middle leaves the old one whole.
type File string

// Read fills v. A file that is not there leaves v as it is.
func (f File) Read(v any) error {
	b, err := os.ReadFile(string(f))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return err
	}

	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("bg: %s: %w", string(f), err)
	}

	return nil
}

// Write replaces the file.
func (f File) Write(v any) (err error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}

	dir := filepath.Dir(string(f))
	tmp, err := os.CreateTemp(dir, ".new-*") // only this user can read it
	if err != nil {
		return err
	}

	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	_, err = tmp.Write(b)
	if err = errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}

	if err = os.Rename(tmp.Name(), string(f)); err != nil {
		return err
	}

	d, err := os.Open(dir)
	if err != nil {
		return err
	}

	return errors.Join(d.Sync(), d.Close())
}

// Record keeps the record of an agent in a file.
type Record struct{ File File }

// Load implements seat.Store.
func (r Record) Load(context.Context) (rec seat.Record, err error) {
	err = r.File.Read(&rec)
	return rec, err
}

// Save implements seat.Store.
func (r Record) Save(_ context.Context, rec seat.Record) error { return r.File.Write(rec) }
