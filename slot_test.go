//go:build darwin || windows || linux

package srvx

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"runtime"
	"srvx/internal/bulk"
	"srvx/srvxc"
	"testing"
	"time"
)

func TestMappedStream(t *testing.T) {
	for _, lang := range []string{"go", "c"} {
		t.Run(lang, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			dir := t.TempDir()
			n, err := New(Config{DataDir: dir + "/state", Advertise: "127.0.0.1:19902"})
			if err != nil {
				t.Fatal(err)
			}
			defer n.Close()
			if _, err = n.createNetwork(); err != nil {
				t.Fatal(err)
			}
			path, err := defaultEndpoint(dir)
			if err != nil {
				t.Fatal(err)
			}
			if runtime.GOOS == "darwin" {
				id, _ := randomID(8)
				path = "/tmp/srvx-" + id + ".sock"
				defer os.Remove(path + ".lock")
			}
			listener, err := listenIPC(path)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			go func() {
				for {
					conn, e := listener.Accept()
					if e != nil {
						return
					}
					uid, e := peerUID(conn)
					if e != nil {
						conn.Close()
						return
					}
					go n.serveIPC(conn, uid)
				}
			}()
			data := make([]byte, bulk.Max+17)
			for i := range data {
				data[i] = byte(i)
			}
			done := make(chan error, 1)
			if lang == "c" {
				exe := os.Getenv("SRVX_TEST_SLOT_CLIENT")
				if exe == "" {
					t.Skip("set SRVX_TEST_SLOT_CLIENT to compiled testdata/slot.c")
				}
				cmd := exec.CommandContext(ctx, exe, path)
				cmd.Stderr = os.Stderr
				go func() { done <- cmd.Run() }()
			} else {
				c, e := srvxc.Dial(path, "slot-test")
				if e != nil {
					t.Fatal(e)
				}
				defer c.Close()
				number, e := c.Register("echo", "shared")
				if e != nil {
					t.Fatal(e)
				}
				go func() {
					s, e := c.Accept("echo", number)
					if e != nil {
						done <- e
						return
					}
					defer s.Close()
					if !s.SupportsShared() || !s.SupportsRing() || !s.SupportsReceiveRing() {
						done <- errors.New("missing shared slot")
						return
					}
					if _, e = s.WriteShared(data); e == nil {
						_, e = s.SendSharedN(bytes.NewReader(data), int64(len(data)))
					}
					for range 3 {
						if e != nil {
							break
						}
						var out bytes.Buffer
						_, e = s.ReceiveN(&out, int64(len(data)))
						if e == nil && !bytes.Equal(out.Bytes(), data) {
							e = errors.New("receive mismatch")
						}
					}
					if e == nil {
						var ack [1]byte
						_, e = s.Read(ack[:])
					}
					done <- e
				}()
			}
			a, b := net.Pipe()
			defer b.Close()
			b.SetDeadline(time.Now().Add(8 * time.Second))
			for {
				n.mu.Lock()
				svc := n.services[serviceKey{"echo", 1}]
				if svc != nil {
					session, e := n.makeSessionLocked(svc.owner, "peer", "stream", &peerConn{peerStream: a, raw: a}, false)
					n.mu.Unlock()
					if e != nil {
						t.Fatal(e)
					}
					close(session.ready)
					svc.inbox <- session
					break
				}
				n.mu.Unlock()
				select {
				case e := <-done:
					t.Fatal(e)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-time.After(time.Millisecond):
				}
			}
			for range 2 {
				for remaining := data; len(remaining) > 0; {
					frame, e := readFrame(b, MaxData)
					if e != nil || len(frame) == 0 || !bytes.HasPrefix(remaining, frame) {
						t.Fatal("shared frame mismatch", e)
					}
					remaining = remaining[len(frame):]
				}
			}
			for range 3 {
				for rest := data; len(rest) > 0; {
					size := min(len(rest), MaxData-7)
					if e := writeFrame(b, rest[:size]); e != nil {
						t.Fatal(e)
					}
					rest = rest[size:]
				}
			}
			if e := writeFrame(b, []byte{1}); e != nil {
				t.Fatal(e)
			}
			select {
			case e := <-done:
				if e != nil {
					t.Fatal(e)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}
