package srvx

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// The UDP endpoint presents a different device from the TCP endpoint at
// the same address. A failed identity check must never trigger a TCP retry.
func TestLoopbackAuthNoFallback(t *testing.T) {
	tcp, err := net.Listen("tcp4", "127.0.0.1:0")
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		t.Skipf("loopback listener unavailable: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	node := func() *Node {
		t.Helper()
		n, err := New(Config{DataDir: filepath.Join(t.TempDir(), "node")})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { n.Close() })
		return n
	}
	client, expected, other := node(), node(), node()
	addr := tcp.Addr().String()
	udp, err := other.listenQUIC(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	go other.acceptQUIC(udp)
	var count atomic.Int32
	go func() {
		for {
			c, err := tcp.Accept()
			if err != nil {
				return
			}
			count.Add(1)
			go expected.servePeer(c)
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	conn, id, err := client.connectPeer(ctx, addr, other.id)
	if err != nil {
		t.Fatal(err)
	}
	if conn.quic == nil || id != other.id {
		t.Fatal("expected the live QUIC path")
	}
	client.closePeer(conn)
	conn, _, err = client.connectPeer(ctx, addr, expected.id)
	if conn != nil {
		client.closePeer(conn)
	}
	if !isFault(err, "AUTH_FAILED") || count.Load() != 0 {
		t.Fatalf("identity mismatch returned %v and caused %d TCP connections", err, count.Load())
	}
	// With QUIC explicitly disabled, the expected TCP identity works.
	conn, id, err = client.dialTCP(ctx, addr, expected.id)
	if err != nil {
		t.Fatal(err)
	}
	client.closePeer(conn)
	if id != expected.id || count.Load() != 1 {
		t.Fatal("TCP control check failed")
	}
}
