//go:build darwin || linux

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

var errAlreadyRunning = errors.New("srvxd is already running for this user; to run another instance use --allow-multiple with a separate --data-dir and IPC endpoint")

// Use a stable path independent of HOME, XDG_CONFIG_HOME, TMPDIR and --data-dir.
// All instances hold a shared lock, even those started with --allow-multiple.
// A separate startup lock serializes the exclusive check and downgrade, since
// flock conversion is not atomic on every supported OS. Never unlink lock files.
func acquireInstance(dir string, multiple bool) (*os.File, error) {
	if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, fmt.Errorf("unsafe srvxd runtime directory %q: require private directory owned by this user", dir)
	}
	open := func(name string) (*os.File, error) {
		return os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	}
	gate, err := open("startup.lock")
	if err != nil {
		return nil, err
	}
	defer gate.Close()
	if err = syscall.Flock(int(gate.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	live, err := open("instances.lock")
	if err != nil {
		return nil, err
	}
	if !multiple {
		if err = syscall.Flock(int(live.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			live.Close()
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return nil, errAlreadyRunning
			}
			return nil, err
		}
	}
	if err = syscall.Flock(int(live.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		live.Close()
		return nil, err
	}
	return live, nil
}
