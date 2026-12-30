package srvxc

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"srvx/internal/bulk"

	"golang.org/x/sys/unix"
)

// SendShared sends a whole sealed Linux memfd (1 byte to 1 MiB).
// It requires F_SEAL_WRITE, F_SEAL_SHRINK and F_SEAL_GROW. The caller
// retains ownership. Older daemons receive ordinary stream frames.
func (s *Stream) SendShared(file *os.File) error {
	raw, err := file.SyscallConn()
	if err != nil {
		return err
	}
	var fd int
	var dupErr error
	if err = raw.Control(func(f uintptr) { fd, dupErr = unix.FcntlInt(f, unix.F_DUPFD_CLOEXEC, 0) }); err != nil {
		return err
	}
	if dupErr != nil {
		return dupErr
	}
	defer unix.Close(fd)
	data, err := bulk.Map(fd)
	if err != nil {
		return err
	}
	defer unix.Munmap(data)
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	c, ok := s.Conn.(*net.UnixConn)
	if !s.memfd || !ok {
		_, err = s.write(data)
		return err
	}
	// Check the connected endpoint before transferring a descriptor.
	socket, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var cred *unix.Ucred
	var peerErr error
	if err = socket.Control(func(f uintptr) { cred, peerErr = unix.GetsockoptUcred(int(f), unix.SOL_SOCKET, unix.SO_PEERCRED) }); err != nil {
		return err
	}
	if peerErr != nil {
		return peerErr
	}
	if cred.Uid != uint32(os.Geteuid()) {
		return errors.New("unexpected srvxd account")
	}
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], bulk.Shared)
	if n, err := c.Write(header[:]); err != nil {
		return err
	} else if n != 4 {
		return io.ErrShortWrite
	}
	rights := unix.UnixRights(fd)
	n, k, err := c.WriteMsgUnix([]byte{1}, rights, nil)
	if err != nil {
		return err
	}
	if n != 1 || k != len(rights) {
		return io.ErrShortWrite
	}
	return nil
}
