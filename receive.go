package srvx

import (
	"encoding/binary"
	"fmt"
	"io"

	"srvx/internal/bulk"
)

// While an inline frame follows an outstanding wake, don't append newer
// bytes to that batch. Wait for the reader's atomic claim before resuming
// shared writes. Inline writes provide normal socket backpressure.
func forwardReceive(dst io.Writer, src io.Reader, rx *bulk.Slot) error {
	if rx == nil {
		return forwardFrames(dst, src)
	}
	var header, notification [4]byte
	binary.BigEndian.PutUint32(notification[:], bulk.Wake)
	var fallback []byte
	fenced := false
	for {
		if _, err := io.ReadFull(src, header[:]); err != nil {
			return err
		}
		n := binary.BigEndian.Uint32(header[:])
		if n > MaxData {
			return fmt.Errorf("frame exceeds %d bytes", MaxData)
		}
		if !fenced || rx.Pending() == 0 {
			stored, wake, err := rx.Receive(src, header[:], int(n))
			if err != nil {
				return err
			}
			if stored {
				fenced = false
				if wake {
					if err := writeAll(dst, notification[:]); err != nil {
						return err
					}
				}
				continue
			}
		}
		fenced = true
		if fallback == nil {
			fallback = make([]byte, 4+MaxData)
		}
		copy(fallback, header[:])
		if _, err := io.ReadFull(src, fallback[4:4+n]); err != nil {
			return err
		}
		if err := writeAll(dst, fallback[:4+n]); err != nil {
			return err
		}
	}
}
