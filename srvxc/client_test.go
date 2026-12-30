package srvxc

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"srvx/internal/bulk"
	"testing"
	"time"
)

func TestStreamFraming(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	a.SetDeadline(time.Now().Add(3 * time.Second))
	b.SetDeadline(time.Now().Add(3 * time.Second))
	src, dst := &Stream{Conn: a}, &Stream{Conn: b}
	payload := bytes.Repeat([]byte("frame test"), 19000)
	done := make(chan error, 1)
	go func() {
		if _, e := a.Write([]byte{0, 0, 0, 0}); e != nil {
			done <- e
			return
		}
		_, e := src.Write(payload)
		done <- e
	}()
	out := make([]byte, len(payload))
	prefix := bytes.NewBuffer(out[:0])
	if n, e := dst.ReceiveN(prefix, 10); e != nil || n != 10 {
		t.Fatal(e)
	}
	if _, e := io.ReadFull(dst, out[10:]); e != nil {
		t.Fatal(e)
	}
	if e := <-done; e != nil || !bytes.Equal(out, payload) {
		t.Fatal(e)
	}
}

func TestOpenTransportRejectsUnknown(t *testing.T) {
	var c Client
	if _, err := c.OpenTransport("demo", 1, "peer", "unknown"); err == nil {
		t.Fatal("invalid transport accepted")
	}
}

func TestBulkTransfer(t *testing.T) {
	for _, large := range []bool{false, true} {
		a, b := net.Pipe()
		defer a.Close()
		defer b.Close()
		a.SetDeadline(time.Now().Add(5 * time.Second))
		b.SetDeadline(time.Now().Add(5 * time.Second))
		s := &Stream{Conn: a, large: large}
		data := bytes.Repeat([]byte("abcdefghijk"), 200000)
		done := make(chan error, 1)
		go func() {
			if _, err := s.Write(data); err != nil {
				done <- err
				return
			}
			_, err := s.SendN(bytes.NewReader(data), int64(len(data)))
			done <- err
		}()
		for range 2 {
			for pos := 0; pos < len(data); {
				var n uint32
				if err := binary.Read(b, binary.BigEndian, &n); err != nil {
					t.Fatal(err)
				}
				want := min(len(data)-pos, s.frameLimit())
				if int(n) != want {
					t.Fatal(n, want)
				}
				buf := make([]byte, n)
				if _, err := io.ReadFull(b, buf); err != nil || !bytes.Equal(buf, data[pos:pos+want]) {
					t.Fatal(pos, err)
				}
				pos += want
			}
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if _, err := s.SendN(bytes.NewReader(data[:4]), 5); err != io.ErrUnexpectedEOF {
			t.Fatal(err)
		}
	}
}

type discardConn struct{ net.Conn }

func (discardConn) Write(p []byte) (int, error) { return len(p), nil }

func BenchmarkStreamWrite(b *testing.B) {
	data := make([]byte, 1<<20)
	s := &Stream{Conn: discardConn{}, large: true}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := s.Write(data); err != nil {
			b.Fatal(err)
		}
	}
}

func TestSharedFallback(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	a.SetDeadline(time.Now().Add(3 * time.Second))
	b.SetDeadline(time.Now().Add(3 * time.Second))
	src, dst := &Stream{Conn: a}, &Stream{Conn: b}
	data := bytes.Repeat([]byte("fallback"), 20000)
	done := make(chan error, 1)
	go func() { _, err := src.WriteShared(data); done <- err }()
	out := make([]byte, len(data))
	if _, err := io.ReadFull(dst, out); err != nil || !bytes.Equal(out, data) {
		t.Fatal("legacy fallback", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type fillReader func([]byte) (int, error)

func (f fillReader) Read(p []byte) (int, error) { return f(p) }

func TestDirectRingFill(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	a.SetDeadline(time.Now().Add(3 * time.Second))
	b.SetDeadline(time.Now().Add(3 * time.Second))
	view := make([]byte, bulk.SlotSize)
	released := false
	slot := &bulk.Slot{Ring: true, View: view, Close: func() { released = true }}
	s := &Stream{Conn: a, ring: true, slot: slot}
	defer s.Close()
	input := fillReader(func(p []byte) (int, error) {
		if &p[0] != &view[bulk.Offset] || len(p) != cap(p) {
			t.Error("producer did not receive bounded shared slice")
		}
		return copy(p, "hello"), nil
	})
	done := make(chan error, 1)
	go func() { _, err := s.SendSharedN(input, 5); done <- err }()
	var header [4]byte
	if _, err := io.ReadFull(b, header[:]); err != nil || binary.BigEndian.Uint32(header[:]) != bulk.RingFrame|5 {
		t.Fatal(header, err)
	}
	if err := <-done; err != nil || !bytes.Equal(view[bulk.Offset:bulk.Offset+5], []byte("hello")) {
		t.Fatal(err)
	}
	if s.Stats().TXRing != 5 {
		t.Fatal(s.Stats())
	}
	// Close during a callback must not unmap the borrowed slice until return.
	_, err := s.SendSharedN(fillReader(func(p []byte) (int, error) {
		s.Close()
		if released {
			t.Fatal("early unmap")
		}
		p[0] = 1
		return 1, nil
	}), 1)
	if err == nil || !released {
		t.Fatal("expected interrupted send and deferred unmap", err)
	}
}

type receiveWriter func([]byte) (int, error)

func (w receiveWriter) Write(p []byte) (int, error) { return w(p) }

func TestReceiveBorrowAndClose(t *testing.T) {
	view := make([]byte, bulk.SlotSize)
	producer := &bulk.Slot{Ring: true, View: view}
	released := false
	rx := &bulk.Slot{Ring: true, View: view, Close: func() { released = true }}
	a, b := net.Pipe()
	defer b.Close()
	s := &Stream{Conn: a, rx: rx, hasRX: true}
	defer s.Close()
	a.SetDeadline(time.Now().Add(3 * time.Second))
	for _, data := range []string{"", "hello"} {
		if _, _, err := producer.Receive(bytes.NewBufferString(data), []byte{0, 0, 0, byte(len(data))}, len(data)); err != nil {
			t.Fatal(err)
		}
	}
	go b.Write(binary.BigEndian.AppendUint32(nil, bulk.Wake))
	var first [1]byte
	if _, err := s.Read(first[:]); err != nil || first[0] != 'h' {
		t.Fatal(err)
	}
	n, err := s.ReceiveN(receiveWriter(func(p []byte) (int, error) {
		if &p[0] != &view[bulk.Offset+9] || len(p) != cap(p) || string(p) != "ello" {
			t.Fatal("not a bounded borrowed span")
		}
		s.Close()
		if released {
			t.Fatal("mapping released inside writer")
		}
		return len(p), nil
	}), 4)
	if s.Stats().RXRing != 5 {
		t.Fatal(s.Stats())
	}
	if err != nil || n != 4 || !released {
		t.Fatal(n, err, released)
	}
}

func TestBusyRingCounters(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	a.SetDeadline(time.Now().Add(5 * time.Second))
	b.SetDeadline(time.Now().Add(5 * time.Second))
	slot := &bulk.Slot{Ring: true, View: make([]byte, bulk.SlotSize), Close: func() {}}
	slot.Commit(bulk.Max)
	src := &Stream{Conn: a, ring: true, slot: slot}
	dst := &Stream{Conn: b}
	defer src.Close()
	done := make(chan error, 1)
	go func() {
		if _, err := src.WriteShared([]byte("busy")); err != nil {
			done <- err
			return
		}
		_, err := src.Write([]byte("ok"))
		done <- err
	}()
	var buf [6]byte
	if _, err := io.ReadFull(dst, buf[:]); err != nil || string(buf[:]) != "busyok" {
		t.Fatal(err, buf)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if s := src.Stats(); s.TXPlain != 6 || s.TXFallback != 4 || s.TXRing != 0 {
		t.Fatal(s)
	}
	if s := dst.Stats(); s.RXPlain != 6 || s.RXRing != 0 {
		t.Fatal(s)
	}
}
