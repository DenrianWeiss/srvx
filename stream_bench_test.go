//go:build darwin || windows || linux

package srvx

import (
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"srvx/internal/bulk"
	"srvx/internal/msgwire"
	"srvx/srvxc"
	"testing"
	"time"
)

// Emulate just the four RPC replies to pin the local protocol version.
// Use the actual client, local transport, mappings and relay for every byte.
func benchStream(b *testing.B, mode string, run func(net.Conn, *bulk.Slot) error) *srvxc.Stream {
	b.Helper()
	path, e := defaultEndpoint(b.TempDir())
	if e != nil {
		b.Fatal(e)
	}
	id, _ := randomID(12)
	if runtime.GOOS == "darwin" {
		path = "/tmp/" + id
		b.Cleanup(func() { os.Remove(path + ".lock") })
	}
	l, e := listenIPC(path)
	if e != nil {
		b.Fatal(e)
	}
	b.Cleanup(func() { l.Close() })
	var slot *bulk.Slot
	opts := object{"max_bulk": bulk.Max}
	if mode != "plain" {
		if runtime.GOOS == "linux" {
			id = "fd"
		}
		slot = bulk.OpenSlot(id, true)
		if slot == nil {
			b.Fatal("missing mapping")
		}
		slot.Ring = mode != "slot"
		opts[mode+"_v1"] = id
	}
	done := make(chan error, 1)
	go func() {
		if slot != nil {
			defer slot.Close()
		}
		for _, reply := range []object{{"mode": "stream", "peer": "bench", "token": "test"}, opts} {
			c, e := l.Accept()
			if e != nil {
				done <- e
				return
			}
			defer c.Close()
			for _, result := range []object{{}, reply} {
				v, e := msgwire.Read(c, maxControl)
				if e != nil {
					done <- e
					return
				}
				if e = writeAll(c, msgwire.Append(nil, []any{1, v.([]any)[1], nil, result})); e != nil {
					done <- e
					return
				}
			}
			if reply["max_bulk"] != nil {
				if slot != nil && slot.SendFD != nil {
					if err := slot.SendFD(c); err != nil {
						done <- err
						return
					}
				}
				if mode == "rx" {
					var ack [1]byte
					if _, e := io.ReadFull(c, ack[:]); e != nil || ack[0] != 1 {
						done <- fmt.Errorf("no receive mapping")
						return
					}
				}
				done <- run(c, slot)
				return
			}
		}
	}()
	c, e := srvxc.Dial(path, "bench")
	if e != nil {
		b.Fatal(e)
	}
	b.Cleanup(func() { c.Close() })
	s, e := c.Accept("bench", 1)
	if e != nil {
		b.Fatal(e)
	}
	b.Cleanup(func() { s.Close(); <-done })
	if mode == "rx" && !s.SupportsReceiveRing() || mode != "rx" && mode != "plain" && !s.SupportsShared() {
		b.Fatal("mapping unavailable")
	}
	return s
}

const batchSize = 8 << 20

type benchSink struct {
	left, wire int
	done       chan struct{}
}

func (s *benchSink) Write(p []byte) (int, error) {
	s.left -= len(p)
	if s.left == 0 {
		s.left = s.wire
		s.done <- struct{}{}
	}
	return len(p), nil
}

func BenchmarkLocalStream(b *testing.B) {
	for _, path := range []string{"IPC", "TLS"} {
		for _, size := range []int{4096, 65536, bulk.Max} {
			for _, mode := range []string{"plain", "slot", "ring"} {
				if runtime.GOOS == "linux" && mode == "slot" {
					continue
				}
				b.Run(fmt.Sprintf("%s/%d/%s", path, size, mode), func(b *testing.B) {
					wire := batchSize + 4*(batchSize/min(size, MaxData))
					sink := &benchSink{wire, wire, make(chan struct{}, 1)}
					var dst io.Writer = sink
					if path == "TLS" {
						a, z := net.Pipe()
						b.Cleanup(func() { a.Close(); z.Close() })
						x, e := New(Config{DataDir: b.TempDir() + "/x"})
						if e != nil {
							b.Fatal(e)
						}
						b.Cleanup(func() { x.Close() })
						y, e := New(Config{DataDir: b.TempDir() + "/y"})
						if e != nil {
							b.Fatal(e)
						}
						b.Cleanup(func() { y.Close() })
						dst = tls.Client(a, x.clientTLS(tcpALPN, y.id))
						remote := tls.Server(z, y.serverTLS(tcpALPN))
						go func() {
							for {
								if _, e := io.CopyN(io.Discard, remote, int64(wire)); e != nil {
									return
								}
								sink.done <- struct{}{}
							}
						}()
					}
					s := benchStream(b, mode, func(c net.Conn, slot *bulk.Slot) error { return relayFrames(dst, c, bulk.Max, false, slot) })
					data := make([]byte, size)
					for i := range data {
						data[i] = byte(i)
					}
					write := s.Write
					if mode != "plain" {
						write = s.WriteShared
					}
					b.SetBytes(batchSize)
					b.ReportAllocs()
					for b.Loop() {
						for i := 0; i < batchSize; i += size {
							if n, e := write(data); e != nil || n != size {
								b.Fatal(n, e)
							}
						}
						select {
						case <-sink.done:
						case <-time.After(5 * time.Second):
							b.Fatal("relay timeout")
						}
					}
				})
			}
		}
	}
}

type countedIPC struct {
	io.Writer
	calls int
}

func (c *countedIPC) Write(p []byte) (int, error) { c.calls++; return c.Writer.Write(p) }

// Receive from a preframed memory source through the real local connection.
// Wait for both the relay and the consumer every batch, including fallback.
func BenchmarkReceive(b *testing.B) {
	for _, size := range []int{4096, 65536} {
		for _, mode := range []string{"plain", "copy", "borrow"} {
			b.Run(fmt.Sprintf("%d/%s", size, mode), func(b *testing.B) {
				var frames bytes.Buffer
				data := make([]byte, size)
				for i := range data {
					data[i] = byte(i)
				}
				for i := 0; i < batchSize; i += size {
					writeFrame(&frames, data)
				}
				requests := make(chan struct{})
				calls := make(chan int, 1)
				version := "rx"
				if mode == "plain" {
					version = "plain"
				}
				s := benchStream(b, version, func(c net.Conn, slot *bulk.Slot) error {
					for range requests {
						counter := &countedIPC{Writer: c}
						if err := forwardReceive(counter, bytes.NewReader(frames.Bytes()), slot); err != io.EOF {
							return err
						}
						calls <- counter.calls
					}
					return nil
				})
				defer close(requests)
				s.SetReadDeadline(time.Now().Add(time.Minute))
				total := 0
				b.SetBytes(batchSize)
				b.ReportAllocs()
				for b.Loop() {
					requests <- struct{}{}
					var err error
					if mode == "copy" {
						_, err = io.CopyN(io.Discard, s, batchSize)
					} else {
						_, err = s.ReceiveN(io.Discard, batchSize)
					}
					if err != nil {
						b.Fatal(err)
					}
					total += <-calls
				}
				b.ReportMetric(float64(total)/float64(b.N), "writes/batch")
			})
		}
	}
}
