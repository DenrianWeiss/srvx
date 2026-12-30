package bulk

import (
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Darwin POSIX shm objects accept one initial ftruncate and cannot be
// shrunk afterwards. Never open a filesystem path supplied by a peer.
func OpenSlot(id string, create bool) *Slot {
	if !validID(id) {
		return nil
	}
	name, _ := unix.BytePtrFromString("/srvx-" + id)
	flags := unix.O_RDWR
	if create {
		flags |= unix.O_CREAT | unix.O_EXCL
	}
	fd, _, errno := syscall.Syscall(unix.SYS_SHM_OPEN, uintptr(unsafe.Pointer(name)), uintptr(flags), 0600)
	runtime.KeepAlive(name)
	if errno != 0 {
		return nil
	}
	defer unix.Close(int(fd))
	unlink := func() {
		syscall.Syscall(unix.SYS_SHM_UNLINK, uintptr(unsafe.Pointer(name)), 0, 0)
		runtime.KeepAlive(name)
	}
	if create && unix.Ftruncate(int(fd), SlotSize) != nil {
		unlink()
		return nil
	}
	view, err := unix.Mmap(int(fd), 0, SlotSize, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		if create {
			unlink()
		}
		return nil
	}
	if !create {
		unlink()
	}
	return &Slot{View: view, Close: func() {
		unix.Munmap(view)
		if create {
			unlink()
		}
	}}
}
