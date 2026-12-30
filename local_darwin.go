package srvx

import (
	"fmt"
	"net"
	"runtime"
	"syscall"
	"unsafe"
)

func peerUID(conn net.Conn) (uint32, error) {
	// macOS LOCAL_PEERCRED returns a versioned xucred with the peer's real UID.
	var credential struct {
		version uint32
		uid     uint32
		groups  int16
		ids     [16]uint32
	}
	var credentialError error
	err := localFD(conn, func(fd int) {
		size := uint32(unsafe.Sizeof(credential))
		const solLocal = 0
		const localPeercred = 1
		_, _, errno := syscall.Syscall6(syscall.SYS_GETSOCKOPT, uintptr(fd), solLocal, localPeercred, uintptr(unsafe.Pointer(&credential)), uintptr(unsafe.Pointer(&size)), 0)
		runtime.KeepAlive(&credential)
		if errno != 0 {
			credentialError = errno
			return
		}
		if credential.version != 0 || size < 8 {
			credentialError = fmt.Errorf("unexpected Unix peer credential format")
		}
	})
	if err != nil {
		return 0, err
	}
	return credential.uid, credentialError
}
