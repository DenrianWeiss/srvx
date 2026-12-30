package srvx

import (
	"io"

	"srvx/internal/bulk"

	"golang.org/x/sys/unix"
)

// The sentinel is consumed by relayFrames. Receive ancillary data with
// a separate byte so a preceding ordinary Read cannot discard the fd.
func forwardShared(dst io.Writer, src io.Reader) error {
	fd, err := bulk.ReceiveFD(src, 1)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	data, err := bulk.Map(fd)
	if err != nil {
		return err
	}
	defer unix.Munmap(data)
	for len(data) > 0 {
		n := min(len(data), MaxData)
		if err := writeFrame(dst, data[:n]); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}
