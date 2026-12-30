package srvx

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// importPrevious runs under the destination lock. Publish only a complete
// file, leaving the old workspace intact for recovery.
func importPrevious(dir, old string) error {
	for _, name := range []string{stateFile, "state.json"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	for _, name := range []string{stateFile, "state.json"} {
		path := filepath.Join(old, name)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		parent, err := os.Lstat(old)
		if err != nil {
			return err
		}
		if !parent.IsDir() || !privatePath(old, parent) || !info.Mode().IsRegular() || !privatePath(path, info) || info.Size() == 0 {
			return fmt.Errorf("expected private directory and nonempty private state file %q", path)
		}
		lock, err := lockState(filepath.Join(old, "lock"))
		if err != nil {
			return err
		}
		defer unlockState(lock)
		src, err := os.Open(path)
		if err != nil {
			return err
		}
		defer src.Close()
		tmp, err := os.CreateTemp(dir, ".import-*")
		if err != nil {
			return err
		}
		defer os.Remove(tmp.Name())
		if _, err = io.Copy(tmp, src); err == nil {
			err = tmp.Sync()
		}
		closeErr := tmp.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		return os.Link(tmp.Name(), filepath.Join(dir, name))
	}
	return nil
}
