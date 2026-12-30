package main

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

var errAlreadyRunning = errors.New("srvxd is already running for this user; to run another instance use --allow-multiple with a separate --data-dir and IPC endpoint")

func acquireInstance(dir string, multiple bool) (*os.File, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	open := func(name string) (*os.File, error) {
		return os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_RDWR, 0600)
	}
	gate, err := open("startup.lock")
	if err != nil {
		return nil, err
	}
	defer gate.Close()
	if err := windows.LockFileEx(windows.Handle(gate.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, &windows.Overlapped{}); err != nil {
		return nil, err
	}
	live, err := open("instances.lock")
	if err != nil {
		return nil, err
	}
	handle := windows.Handle(live.Fd())
	// Serialize the transition from an exclusive probe to a shared lifetime lock.
	if !multiple {
		err = windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			err = errAlreadyRunning
		}
		if err == nil {
			err = windows.UnlockFileEx(handle, 0, 1, 0, &windows.Overlapped{})
		}
	}
	if err == nil {
		err = windows.LockFileEx(handle, windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
	}
	if err != nil {
		live.Close()
		return nil, err
	}
	return live, nil
}
