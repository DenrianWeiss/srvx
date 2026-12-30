package bulk

import (
	"encoding/binary"
	"fmt"
	"io"
	"sync/atomic"
	"unsafe"
)

// Wake is a local daemon-to-client marker. A pending batch counts complete
// framed bytes, including headers, and is claimed by exactly one reader.
const Wake = 0x80000000

func (s *Slot) pending() *uint32 { return (*uint32)(unsafe.Pointer(&s.View[8])) }
func (s *Slot) Pending() uint32  { return atomic.LoadUint32(s.pending()) }
func (s *Slot) Claim() uint32    { return atomic.SwapUint32(s.pending(), 0) }

// Split a bounded region at the physical end of the ring.
func (s *Slot) parts(offset, n int) ([]byte, []byte) {
	start := (int(s.cursor%Max) + offset) % Max
	first := min(n, Max-start)
	return s.Data()[start : start+first : start+first], s.Data()[: n-first : n-first]
}

// Receive reads a validated peer payload directly into the mapping. The
// consumer cannot see a frame until both parts have been completely read.
func (s *Slot) Receive(src io.Reader, header []byte, n int) (stored, wake bool, err error) {
	if n < 0 || n > Frame {
		return false, false, fmt.Errorf("invalid receive length")
	}
	used := s.cursor - atomic.LoadUint32(s.tail())
	if used > Max {
		return false, false, fmt.Errorf("invalid receive cursor")
	}
	size := uint32(n + 4)
	if size > Max-used {
		return false, false, nil
	}
	a, b := s.parts(4, n)
	if _, err = io.ReadFull(src, a); err != nil {
		return
	}
	if len(b) > 0 {
		if _, err = io.ReadFull(src, b); err != nil {
			return
		}
	}
	a, b = s.parts(0, 4)
	copy(b, header[copy(a, header):])
	s.Commit(int(size))
	return true, atomic.AddUint32(s.pending(), size) == size, nil
}

// NextFrame removes a header from a previously claimed batch.
func (s *Slot) NextFrame(left uint32) (uint32, error) {
	available := atomic.LoadUint32(s.flag()) - s.cursor
	if left < 4 || left > available || available > Max {
		return 0, fmt.Errorf("invalid receive batch")
	}
	a, b := s.parts(0, 4)
	var h [4]byte
	copy(h[copy(h[:], a):], b)
	n := binary.BigEndian.Uint32(h[:])
	if n > Frame || n > left-4 {
		return 0, fmt.Errorf("invalid receive frame")
	}
	s.Consume(4)
	return n, nil
}

// ReadSpan borrows at most n bytes from a validated frame until Consume.
func (s *Slot) ReadSpan(n int) []byte {
	a, _ := s.parts(0, n)
	return a
}
