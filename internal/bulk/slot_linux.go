package bulk

import (
	"errors"
	"io"
	"net"

	"golang.org/x/sys/unix"
)

// Only the daemon creates the mutable ring. Freeze size and seal policy
// before giving the client its descriptor.
const ringSeals = unix.F_SEAL_GROW | unix.F_SEAL_SHRINK | unix.F_SEAL_SEAL

func OpenSlot(id string, create bool) *Slot {
	if !create || id != "fd" {
		return nil
	}
	fd, err := unix.MemfdCreate("srvx-ring", unix.MFD_ALLOW_SEALING|unix.MFD_CLOEXEC)
	if err != nil {
		return nil
	}
	if unix.Ftruncate(fd, SlotSize) != nil {
		unix.Close(fd)
		return nil
	}
	if _, err = unix.FcntlInt(uintptr(fd), unix.F_ADD_SEALS, ringSeals); err != nil {
		unix.Close(fd)
		return nil
	}
	view, err := unix.Mmap(fd, 0, SlotSize, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		unix.Close(fd)
		return nil
	}
	return &Slot{View: view, Ring: true, Close: func() { unix.Munmap(view); unix.Close(fd) }, SendFD: func(conn net.Conn) error {
		c, ok := conn.(*net.UnixConn)
		if !ok {
			return errors.New("expected Unix socket")
		}
		rights := unix.UnixRights(fd)
		n, k, e := c.WriteMsgUnix([]byte{2}, rights, nil)
		if e != nil {
			return e
		}
		if n != 1 || k != len(rights) {
			return io.ErrShortWrite
		}
		return nil
	}}
}

func AttachSlot(id string, conn net.Conn) (*Slot, error) {
	if id != "fd" {
		return nil, errors.New("invalid ring descriptor type")
	}
	fd, err := ReceiveFD(conn, 2)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	seals, err := unix.FcntlInt(uintptr(fd), unix.F_GET_SEALS, 0)
	var st unix.Stat_t
	if err != nil || seals&ringSeals != ringSeals || unix.Fstat(fd, &st) != nil || st.Size != SlotSize || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 0 {
		return nil, errors.New("invalid ring file")
	}
	view, e := unix.Mmap(fd, 0, SlotSize, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if e != nil {
		return nil, nil
	} // The descriptor was consumed. Plain frames remain safe.
	return &Slot{Ring: true, View: view, Close: func() { unix.Munmap(view) }}, nil
}

func ReceiveFD(src io.Reader, expected byte) (int, error) {
	c, ok := src.(*net.UnixConn)
	if !ok {
		return -1, errors.New("expected local Unix socket")
	}
	var tag [1]byte
	oob := make([]byte, unix.CmsgSpace(4))
	n, k, flags, _, err := c.ReadMsgUnix(tag[:], oob)
	if err != nil {
		return -1, err
	}
	msgs, err := unix.ParseSocketControlMessage(oob[:k])
	if err != nil {
		return -1, err
	}
	var fds []int
	for i := range msgs {
		rights, e := unix.ParseUnixRights(&msgs[i])
		if e != nil {
			continue
		}
		fds = append(fds, rights...)
	}
	if n != 1 || tag[0] != expected || flags&unix.MSG_CTRUNC != 0 || len(msgs) != 1 || len(fds) != 1 {
		for _, fd := range fds {
			unix.Close(fd)
		}
		return -1, errors.New("invalid shared descriptor")
	}
	return fds[0], nil
}
