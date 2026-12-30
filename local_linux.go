package srvx

import (
	"net"
	"syscall"
)

func peerUID(conn net.Conn) (uint32, error) {
	var uid uint32
	var credentialError error
	err := localFD(conn, func(fd int) {
		credentials, err := syscall.GetsockoptUcred(fd, syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		credentialError = err
		if err == nil {
			uid = credentials.Uid
		}
	})
	if err != nil {
		return 0, err
	}
	return uid, credentialError
}
