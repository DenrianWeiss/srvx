//go:build darwin || linux

package srvx

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

func lockState(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("state directory is already locked: %w", err)
	}
	return f, nil
}
func unlockState(f *os.File) { f.Close() }

func listenIPC(path string) (net.Listener, error) {
	// Serialize stale-socket recovery even when two workspaces mistakenly
	// select the same endpoint. Keep this file separate from the data lock.
	guard, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	defer guard.Close()
	if err := syscall.Flock(int(guard.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, fmt.Errorf("IPC endpoint %q is busy: %w", path, err)
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return nil, fmt.Errorf("refusing to replace existing IPC path %q", path)
		}
		conn, err := net.DialTimeout("unix", path, 250*time.Millisecond)
		if err == nil {
			conn.Close()
			return nil, fmt.Errorf("IPC endpoint %q is already in use", path)
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, err
		}
		current, err := os.Lstat(path)
		if err != nil || !os.SameFile(info, current) {
			return nil, fmt.Errorf("IPC endpoint %q changed during startup", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

func localFD(conn net.Conn, f func(int)) error {
	unix, ok := conn.(*net.UnixConn)
	if !ok {
		return fmt.Errorf("expected Unix connection")
	}
	sys, err := unix.SyscallConn()
	if err != nil {
		return err
	}
	return sys.Control(func(fd uintptr) { f(int(fd)) })
}

func defaultEndpoint(dir string) (string, error)  { return filepath.Join(dir, "srvx.sock"), nil }
func privatePath(_ string, info os.FileInfo) bool { return info.Mode().Perm()&0077 == 0 }
