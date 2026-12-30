package srvxc

import (
	"crypto/rand"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
)

// Compare the two-slice write path with one short, contiguous IPC frame.
// The peer reads exactly one frame before acknowledging each operation.
func BenchmarkControlPipe(b *testing.B) {
	for _, mode := range []string{"split", "coalesced"} {
		b.Run(mode, func(b *testing.B) {
			name := "\\\\.\\pipe\\srvxc-bench-" + rand.Text()
			l, err := winio.ListenPipe(name, &winio.PipeConfig{InputBufferSize: 65536, OutputBufferSize: 65536})
			if err != nil {
				b.Fatal(err)
			}
			defer l.Close()
			done := make(chan error, 1)
			go func() {
				c, e := l.Accept()
				if e != nil {
					done <- e
					return
				}
				defer c.Close()
				var frame [68]byte
				for i := 0; i < b.N; i++ {
					if _, e = io.ReadFull(c, frame[:]); e != nil {
						break
					}
					if binary.BigEndian.Uint32(frame[:]) != 64 {
						e = io.ErrUnexpectedEOF
						break
					}
					if _, e = c.Write(frame[:1]); e != nil {
						break
					}
				}
				done <- e
			}()
			timeout := 5 * time.Second
			c, e := winio.DialPipe(name, &timeout)
			if e != nil {
				b.Fatal(e)
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(30 * time.Second))
			s := &Stream{Conn: c}
			buf := make([]byte, 64)
			var header [4]byte
			var parts [2][]byte
			var vec net.Buffers
			var ack [1]byte
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if mode == "split" {
					binary.BigEndian.PutUint32(header[:], 64)
					parts[0], parts[1] = header[:], buf
					vec = parts[:]
					_, e = vec.WriteTo(c)
				} else {
					_, e = s.Write(buf)
				}
				if e != nil {
					b.Fatal(e)
				}
				if _, e = io.ReadFull(c, ack[:]); e != nil {
					b.Fatal(e)
				}
			}
			b.StopTimer()
			if e = <-done; e != nil {
				b.Fatal(e)
			}
		})
	}
}
