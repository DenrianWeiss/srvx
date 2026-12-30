package bulk

import (
	"encoding/hex"
	"net"
	"sync/atomic"
	"unsafe"
)

const (
	SlotFrame = 0xfffffffe
	Offset    = 64
	SlotSize  = Offset + Max
)

// Slot belongs to one stream. Metadata is a ready flag or a pair of byte counters.
// Length and ordering always come from the authenticated local connection.
type Slot struct {
	Ring   bool
	cursor uint32
	View   []byte
	Close  func()
	SendFD func(net.Conn) error
}

func validID(id string) bool {
	if len(id) != 24 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func (s *Slot) flag() *uint32 { return (*uint32)(unsafe.Pointer(&s.View[0])) }
func (s *Slot) Ready() bool   { return atomic.LoadUint32(s.flag()) == 1 }
func (s *Slot) Idle() bool    { return atomic.LoadUint32(s.flag()) == 0 }
func (s *Slot) Publish()      { atomic.StoreUint32(s.flag(), 1) }
func (s *Slot) Release()      { atomic.StoreUint32(s.flag(), 0) }
func (s *Slot) Data() []byte  { return s.View[Offset:] }

// Ring cursors count bytes modulo 2^32. Only the local cursor chooses a
// slice offset. The peer's published cursor can never enlarge that slice.
// The high bit distinguishes a ring notification from an inline length.
const RingFrame = 1 << 31

func (s *Slot) tail() *uint32 { return (*uint32)(unsafe.Pointer(&s.View[32])) }

// Reserve returns up to n contiguous bytes. The single writer must publish
// before reserving again. A full ring never blocks an ordinary frame.
func (s *Slot) Reserve(n int) []byte {
	if !s.Ring {
		if !s.Idle() {
			return nil
		}
		return s.Data()[:min(n, Max):min(n, Max)]
	}
	used := s.cursor - atomic.LoadUint32(s.tail())
	if used >= Max {
		return nil
	}
	start := int(s.cursor % Max)
	end := start + min(n, Max-start, Max-int(used))
	return s.Data()[start:end:end]
}

func (s *Slot) Commit(n int) {
	if !s.Ring {
		s.Publish()
		return
	}
	s.cursor += uint32(n)
	atomic.StoreUint32(s.flag(), s.cursor)
}

func (s *Slot) Peek(n uint32) []byte {
	if n == 0 || n > Max {
		return nil
	}
	if !s.Ring {
		if !s.Ready() {
			return nil
		}
		return s.Data()[:n]
	}
	available := atomic.LoadUint32(s.flag()) - s.cursor
	start := s.cursor % Max
	if available > Max || available < n || start+n > Max {
		return nil
	}
	return s.Data()[start : start+n]
}

func (s *Slot) Consume(n uint32) {
	if !s.Ring {
		s.Release()
		return
	}
	s.cursor += n
	atomic.StoreUint32(s.tail(), s.cursor)
}

// Keep several chunks in flight instead of filling the whole ring at once.
func (s *Slot) Chunk() int {
	if s.Ring {
		return 2 * Frame
	}
	return Max
}
