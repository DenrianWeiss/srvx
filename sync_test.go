package srvx

import (
	"context"
	"fmt"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

type trafficCounter struct {
	net.Conn
	bytes *atomic.Int64
}

func (c trafficCounter) Write(data []byte) (int, error) {
	n, err := c.Conn.Write(data)
	c.bytes.Add(int64(n))
	return n, err
}

func TestTenDeviceSync(t *testing.T) {
	nodes := make([]*Node, 10)
	lookup := map[string]*Node{}
	var traffic atomic.Int64
	dial := func(_ context.Context, addr string) (net.Conn, error) {
		target := lookup[addr]
		if target == nil {
			return nil, fmt.Errorf("unexpected address %q", addr)
		}
		client, server := net.Pipe()
		go target.servePeer(trafficCounter{server, &traffic})
		return trafficCounter{client, &traffic}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for i := range nodes {
		addr := fmt.Sprintf("127.0.0.1:%d", 21100+i)
		node, err := New(Config{DataDir: t.TempDir() + "/state", Name: "same", Advertise: addr, Dial: dial})
		if err != nil {
			t.Fatal(err)
		}
		defer node.Close()
		nodes[i], lookup[addr] = node, node
		if i == 0 {
			if _, err := node.createNetwork(); err != nil {
				t.Fatal(err)
			}
		} else {
			invitation, err := nodes[i-1].makeInvite()
			if err != nil {
				t.Fatal(err)
			}
			if err := node.joinNetwork(ctx, invitation); err != nil {
				t.Fatal(err)
			}
		}
	}
	// New members may all be introduced through different existing devices.
	// Synchronize backwards along the chain, then exercise normal fan-out.
	for i := len(nodes) - 1; i > 0; i-- {
		peer := nodes[i-1]
		if err := nodes[i].syncTo(ctx, peer.address, peer.id); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range nodes {
		if len(n.listMembers()) != len(nodes) {
			t.Fatalf("missing member on %s", n.address)
		}
	}
	measure := func() int64 {
		traffic.Store(0)
		nodes[0].syncOnce(ctx)
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		return traffic.Load()
	}
	full, steady := measure(), measure()
	t.Logf("one node syncing nine TLS peers: first %d bytes, unchanged %d bytes", full, steady)
	if steady == 0 || steady >= full {
		t.Fatal("unchanged peers should skip acknowledged history")
	}
	nodes[0].mu.Lock()
	count := len(nodes[0].peerViews)
	nodes[0].mu.Unlock()
	if count != 9 {
		t.Fatalf("got %d acknowledged peers, want 9", count)
	}
	if err := nodes[0].removeMember(nodes[9].id); err != nil {
		t.Fatal(err)
	}
	nodes[0].syncOnce(ctx)
	for _, n := range nodes[:9] {
		if len(n.listMembers()) != 9 {
			t.Fatal("membership change missed after earlier acknowledgement")
		}
	}
}
