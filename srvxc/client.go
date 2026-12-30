// Package srvxc is the Go binding for the local srvxd v1 IPC protocol.
// Clients serialize control calls. Keep the client open while using its streams.
package srvxc

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"sync"
	"time"

	"srvx/internal/bulk"
	"srvx/internal/msgwire"
)

type Client struct {
	conn          net.Conn
	endpoint, app string
	id            uint32
}
type fields = map[string]any

var ErrTimeout = errors.New("srvx: accept timeout")

func Dial(endpoint, app string) (*Client, error) {
	conn, e := dial(endpoint)
	if e != nil {
		return nil, e
	}
	c := &Client{conn: conn, endpoint: endpoint, app: app}
	if _, e = c.call("hello", fields{"app": app, "version": 1}); e != nil {
		conn.Close()
		return nil, e
	}
	return c, nil
}
func (c *Client) Close() error { return c.conn.Close() }
func (c *Client) call(method string, args fields) (fields, error) {
	c.id++
	c.conn.SetDeadline(time.Now().Add(12 * time.Second))
	defer c.conn.SetDeadline(time.Time{})
	b := msgwire.Append(nil, []any{0, c.id, method, []any{args}})
	if len(b) > 1<<20 {
		return nil, errors.New("oversized srvx request")
	}
	if _, e := c.conn.Write(b); e != nil {
		return nil, e
	}
	raw, e := msgwire.Read(c.conn, 1<<20)
	if e != nil {
		return nil, e
	}
	a, ok := raw.([]any)
	if !ok || len(a) != 4 || a[0] != uint64(1) || a[1] != uint64(c.id) {
		return nil, errors.New("invalid srvx response")
	}
	if a[2] != nil {
		f, _ := a[2].(fields)
		if f["code"] == "TIMEOUT" {
			return nil, ErrTimeout
		}
		return nil, fmt.Errorf("srvx %s: %v: %v", method, f["code"], f["message"])
	}
	m, _ := a[3].(fields)
	return m, nil
}
func (c *Client) Register(kind, instance string) (uint32, error) {
	m, e := c.call("service.register", fields{"type": kind, "instance": instance, "number": 0})
	if e != nil {
		return 0, e
	}
	n, _ := m["number"].(uint64)
	if n == 0 || n > 1<<32-1 {
		return 0, errors.New("invalid service number")
	}
	return uint32(n), nil
}
func (c *Client) Allow(kind string, n uint32, peer string, allowed bool) error {
	_, e := c.call("service.allow", fields{"type": kind, "number": n, "device": peer, "allowed": allowed})
	return e
}
func (c *Client) Open(kind string, n uint32, peer string) (*Stream, error) {
	return c.OpenTransport(kind, n, peer, "")
}

// OpenTransport selects TCP+TLS or QUIC for one stream, or the daemon default ("").
// Check the response too: an older daemon may ignore unknown request fields.
func (c *Client) OpenTransport(kind string, n uint32, peer, transport string) (*Stream, error) {
	args := fields{"type": kind, "number": n, "device": peer, "mode": "stream"}
	if transport != "" {
		if transport != "tcp" && transport != "quic" {
			return nil, errors.New("unsupported srvx transport")
		}
		args["transport"] = transport
	}
	s, e := c.stream("service.open", args)
	if e == nil && transport != "" && s.Transport != transport {
		s.Close()
		return nil, errors.New("srvxd did not honor requested transport")
	}
	return s, e
}
func (c *Client) Accept(kind string, n uint32) (*Stream, error) {
	return c.stream("service.accept", fields{"type": kind, "number": n, "timeout_ms": 3000})
}
func (c *Client) stream(method string, args fields) (*Stream, error) {
	m, e := c.call(method, args)
	if e != nil {
		return nil, e
	}
	peer, _ := m["peer"].(string)
	transport, _ := m["transport"].(string)
	token, _ := m["token"].(string)
	if m["mode"] != "stream" || peer == "" || token == "" || (method == "service.open" && peer != args["device"]) {
		return nil, errors.New("unexpected srvx session")
	}
	d, e := Dial(c.endpoint, c.app)
	if e != nil {
		return nil, e
	}
	mapped := runtime.GOOS == "darwin" || runtime.GOOS == "windows"
	opts, e := d.call("data.attach", fields{"token": token, "bulk": true, "memfd": runtime.GOOS == "linux", "slot_v1": mapped, "ring_v1": true, "rx_v1": true})
	if e != nil {
		d.Close()
		return nil, e
	}
	large := opts["max_bulk"] == uint64(bulk.Max)
	s := &Stream{Conn: d.conn, Peer: peer, Transport: transport, large: large, memfd: large && runtime.GOOS == "linux" && opts["memfd"] == true}
	id, ring := opts["ring_v1"].(string)
	if !ring {
		id, _ = opts["slot_v1"].(string)
	}
	if id != "" && large {
		d.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		s.slot, e = bulk.AttachSlot(id, d.conn)
		d.conn.SetReadDeadline(time.Time{})
		if e != nil {
			d.Close()
			return nil, e
		}
		if s.slot != nil {
			s.slot.Ring = ring
			s.ring = ring
		}
		s.mapped = s.slot != nil
	}
	if id, ok := opts["rx_v1"].(string); ok && large {
		s.SetDeadline(time.Now().Add(10 * time.Second))
		s.rx, e = bulk.AttachSlot(id, d.conn)
		if e == nil {
			var ack [1]byte
			if s.rx != nil {
				s.rx.Ring = true
				s.hasRX = true
				ack[0] = 1
			}
			if n, err := s.Conn.Write(ack[:]); err != nil {
				e = err
			} else if n != 1 {
				e = io.ErrShortWrite
			}
		}
		s.SetDeadline(time.Time{})
		if e != nil {
			s.Close()
			return nil, e
		}
	}
	return s, nil
}

// Stream presents the reliable channel as a byte stream without exposing empty frames as EOF.
type Stream struct {
	stats streamCounters
	net.Conn
	rx                   *bulk.Slot
	hasRX, rxFrame       bool
	batch                uint32
	headerBytes          int
	slotMu               sync.Mutex
	closed               bool
	ring                 bool
	notice               [8]byte
	shortFrame           [1028]byte
	slot                 *bulk.Slot
	Peer, Transport      string
	large, mapped, memfd bool
	readMu, writeMu      sync.Mutex
	header, sendHeader   [4]byte
	sendVec              [2][]byte
	parts                net.Buffers
	remaining            uint32
	reader               io.Reader
}

// SupportsReceiveRing reports whether the local relay can deliver shared batches.
func (s *Stream) SupportsReceiveRing() bool { return s.hasRX }

// readMu serializes readers. Detach the mapping while borrowed so Close
// can interrupt socket I/O without invalidating a slice passed to a writer.
func (s *Stream) beginRead() (*bulk.Slot, error) {
	s.readMu.Lock()
	s.slotMu.Lock()
	defer s.slotMu.Unlock()
	if s.closed {
		s.readMu.Unlock()
		return nil, net.ErrClosed
	}
	rx := s.rx
	s.rx = nil
	if s.reader == nil {
		s.reader = s.Conn
		if runtime.GOOS == "windows" {
			s.reader = bufio.NewReaderSize(s.Conn, bulk.Frame+4)
		}
	}
	return rx, nil
}

func (s *Stream) endRead(rx *bulk.Slot) {
	if rx != nil {
		s.slotMu.Lock()
		if s.closed {
			rx.Close()
		} else {
			s.rx = rx
		}
		s.slotMu.Unlock()
	}
	s.readMu.Unlock()
}

func (s *Stream) nextFrame(rx *bulk.Slot) error {
	for s.remaining == 0 {
		if s.batch != 0 {
			n, err := rx.NextFrame(s.batch)
			if err != nil {
				return err
			}
			s.batch -= 4 + n
			s.rxFrame = true
			s.remaining = n
			continue
		}
		count, err := io.ReadFull(s.reader, s.header[s.headerBytes:])
		s.headerBytes += count
		if err != nil {
			return err
		}
		s.headerBytes = 0
		n := binary.BigEndian.Uint32(s.header[:])
		if rx != nil && n == bulk.Wake {
			s.batch = rx.Claim()
			if s.batch < 4 || s.batch > bulk.Max {
				return errors.New("invalid srvx wake")
			}
			continue
		}
		if n > bulk.Frame {
			return errors.New("oversized srvx frame")
		}
		s.rxFrame = false
		s.remaining = n
	}
	return nil
}

func (s *Stream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	rx, err := s.beginRead()
	if err != nil {
		return 0, err
	}
	defer s.endRead(rx)
	if err = s.nextFrame(rx); err != nil {
		return 0, err
	}
	p = p[:min(len(p), int(s.remaining))]
	var n int
	if s.rxFrame {
		n = copy(p, rx.ReadSpan(len(p)))
		rx.Consume(uint32(n))
	} else {
		n, err = s.reader.Read(p)
	}
	s.countRead(n)
	s.remaining -= uint32(n)
	return n, err
}

// SupportsShared reports whether this local stream negotiated shared memory.
func (s *Stream) SupportsShared() bool { return s.memfd || s.mapped }

// SupportsRing reports whether the local relay negotiated a shared ring.
func (s *Stream) SupportsRing() bool { return s.ring }

func (s *Stream) frameLimit() int {
	if s.large {
		return bulk.Max
	}
	return bulk.Frame
}

func (s *Stream) Write(p []byte) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.write(p)
}

func (s *Stream) write(p []byte) (int, error) {
	// Named pipes have no writev. Coalesce small control messages under
	// writeMu to avoid two pipe writes and two wakeups per round trip.
	if runtime.GOOS == "windows" && len(p) > 0 && len(p) <= len(s.shortFrame)-4 {
		buf := s.shortFrame[:4+len(p)]
		binary.BigEndian.PutUint32(buf, uint32(len(p)))
		copy(buf[4:], p)
		n, err := s.Conn.Write(buf)
		if err == nil && n != len(buf) {
			err = io.ErrShortWrite
		}
		sent := max(0, n-4)
		s.stats.txPlain.Add(uint64(sent))
		return sent, err
	}

	// WriteTo consumes parts. Clear both references even after a short
	// write so an idle stream never retains the caller's backing array.
	defer func() { s.parts = nil; clear(s.sendVec[:]) }()
	total := 0
	for len(p) > 0 {
		n := min(len(p), s.frameLimit())
		binary.BigEndian.PutUint32(s.sendHeader[:], uint32(n))
		// Unix sockets use writev. Other connections write the two slices in
		// order under writeMu, without building a contiguous payload copy.
		s.sendVec[0], s.sendVec[1] = s.sendHeader[:], p[:n]
		s.parts = s.sendVec[:]
		written, err := s.parts.WriteTo(s.Conn)
		s.stats.txPlain.Add(uint64(max(0, int(written)-4)))
		total += max(0, int(written)-4)
		if err != nil {
			return total, err
		}
		if written != int64(n+4) {
			return total, io.ErrShortWrite
		}
		p = p[n:]
	}
	return total, nil
}

// SendN copies exactly size bytes without buffering the whole object.
// The caller communicates size separately. Close the stream after an error.
func (s *Stream) SendN(src io.Reader, size int64) (int64, error) {
	if size < 0 {
		return 0, errors.New("negative transfer size")
	}
	if size == 0 {
		return 0, nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	buf := make([]byte, 4+int(min(size, int64(s.frameLimit()))))
	var sent int64
	for sent < size {
		n := int(min(size-sent, int64(len(buf)-4)))
		if _, err := io.ReadFull(src, buf[4:4+n]); err != nil {
			return sent, err
		}
		binary.BigEndian.PutUint32(buf, uint32(n))
		written, err := s.Conn.Write(buf[:4+n])
		s.stats.txPlain.Add(uint64(max(0, written-4)))
		sent += int64(max(0, written-4))
		if err != nil {
			return sent, err
		}
		if written != 4+n {
			return sent, io.ErrShortWrite
		}
	}
	return sent, nil
}

// ReceiveN copies exactly size bytes, leaving subsequent bytes on the stream.
func (s *Stream) ReceiveN(dst io.Writer, size int64) (int64, error) {
	if size < 0 {
		return 0, errors.New("negative transfer size")
	}
	if !s.hasRX || size == 0 {
		return io.CopyN(dst, s, size)
	}
	rx, err := s.beginRead()
	if err != nil {
		return 0, err
	}
	defer s.endRead(rx)
	var scratch []byte
	var total int64
	for total < size {
		if err = s.nextFrame(rx); err != nil {
			return total, err
		}
		want := int(min(int64(s.remaining), size-total))
		var data []byte
		if s.rxFrame {
			data = rx.ReadSpan(want)
		} else {
			if scratch == nil {
				scratch = make([]byte, min(size, bulk.Frame))
			}
			data = scratch[:want]
			n, e := io.ReadFull(s.reader, data)
			s.remaining -= uint32(n)
			data = data[:n]
			err = e
		}
		if len(data) != 0 {
			n, e := dst.Write(data)
			if n < 0 || n > len(data) {
				return total, io.ErrShortWrite
			}
			s.countRead(n)
			if s.rxFrame {
				rx.Consume(uint32(n))
				s.remaining -= uint32(n)
			}
			total += int64(n)
			if e != nil {
				return total, e
			}
			if n != len(data) {
				return total, io.ErrShortWrite
			}
		}
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// Close interrupts pending I/O before releasing the local mapping.
func (s *Stream) Close() error {
	err := s.Conn.Close()
	s.slotMu.Lock()
	defer s.slotMu.Unlock()
	s.closed = true
	if s.rx != nil {
		s.rx.Close()
		s.rx = nil
	}
	if s.slot != nil {
		s.slot.Close()
		s.slot = nil
	}
	return err
}

// borrowSlot pins the mapping across a producer callback without holding
// a mutex across user code. Close can still interrupt network I/O.
func (s *Stream) borrowSlot() *bulk.Slot {
	s.slotMu.Lock()
	defer s.slotMu.Unlock()
	slot := s.slot
	s.slot = nil
	return slot
}
func (s *Stream) returnSlot(slot *bulk.Slot) {
	s.slotMu.Lock()
	defer s.slotMu.Unlock()
	if s.closed {
		slot.Close()
	} else {
		s.slot = slot
	}
}

// WriteShared submits buffered data through a ring or a legacy slot.
func (s *Stream) WriteShared(p []byte) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	slot := s.borrowSlot()
	if slot == nil {
		return s.write(p)
	}
	defer s.returnSlot(slot)
	total := 0
	for len(p) > 0 {
		size := min(len(p), slot.Chunk())
		dst := slot.Reserve(size)
		if len(dst) == 0 {
			wrote, err := s.write(p[:size])
			s.stats.txFallback.Add(uint64(wrote))
			total += wrote
			if err != nil {
				return total, err
			}
			p = p[wrote:]
			continue
		}
		n := copy(dst, p)
		slot.Commit(n)
		if err := s.notify(slot.Ring, n); err != nil {
			return total, err
		}
		total += n
		p = p[n:]
	}
	return total, nil
}

// SendSharedN lets src.Read fill the mapping directly. As with io.Reader,
// src must not retain the slice. A busy ring uses a bounded fallback frame.
func (s *Stream) SendSharedN(src io.Reader, size int64) (int64, error) {
	if !s.ring || size <= 0 {
		return s.SendN(src, size)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	slot := s.borrowSlot()
	if slot == nil {
		return 0, net.ErrClosed
	}
	defer s.returnSlot(slot)
	var scratch []byte
	var sent int64
	for sent < size {
		n := int(min(size-sent, int64(slot.Chunk())))
		dst := slot.Reserve(n)
		if len(dst) == 0 {
			if scratch == nil {
				scratch = make([]byte, n)
			}
			if _, err := io.ReadFull(src, scratch[:n]); err != nil {
				return sent, err
			}
			wrote, err := s.write(scratch[:n])
			s.stats.txFallback.Add(uint64(wrote))
			sent += int64(wrote)
			if err != nil {
				return sent, err
			}
			continue
		}
		if _, err := io.ReadFull(src, dst); err != nil {
			return sent, err
		}
		slot.Commit(len(dst))
		if err := s.notify(true, len(dst)); err != nil {
			return sent, err
		}
		sent += int64(len(dst))
	}
	return sent, nil
}

func (s *Stream) notify(ring bool, n int) error {
	notice := s.notice[:]
	if ring {
		notice = notice[:4]
		binary.BigEndian.PutUint32(notice, bulk.RingFrame|uint32(n))
	} else {
		binary.BigEndian.PutUint32(notice, bulk.SlotFrame)
		binary.BigEndian.PutUint32(notice[4:], uint32(n))
	}
	written, err := s.Conn.Write(notice)
	if err != nil {
		return err
	}
	if written != len(notice) {
		return io.ErrShortWrite
	}
	if ring {
		s.stats.txRing.Add(uint64(n))
	}
	return nil
}
