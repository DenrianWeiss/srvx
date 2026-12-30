//go:build darwin || linux

package srvx

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// Each client runs its own Node in a different OS process. Pre-connected
// socket pairs replace only listen/dial, leaving the TLS handshakes intact.
func TestThreeProcesses(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if name := os.Getenv("SRVX_TEST_CHILD_NAME"); name != "" {
		runJoiningProcess(t, ctx, name)
		return
	}
	b, err := New(Config{Name: "B", DataDir: t.TempDir() + "/state", Advertise: "127.0.0.1:19902"})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, err := b.createNetwork(); err != nil {
		t.Fatal(err)
	}
	owner := &ipcClient{clientOwner: clientOwner{app: "echo"}, done: make(chan struct{})}
	if _, err := b.register(owner, "echo", "test", 1); err != nil {
		t.Fatal(err)
	}
	if err := b.allow(owner, "echo", 1, "*", true); err != nil {
		t.Fatal(err)
	}
	exe := buildCClient(t, "-Iinclude", "-pthread", "-Dconnect=use_test_socket", "testdata/channel.c", "client/srvxc.c")
	children := map[string]*exec.Cmd{}
	var syncConnections []net.Conn
	for _, name := range []string{"A", "C"} {
		in, err := b.makeInvite()
		if err != nil {
			t.Fatal(err)
		}
		input, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestThreeProcesses$")
		cmd.Env = append(os.Environ(), "SRVX_TEST_CHILD_NAME="+name, "SRVX_TEST_CHANNEL="+exe)
		cmd.Stdin = bytes.NewReader(input)
		cmd.Stderr, cmd.Stdout = os.Stderr, os.Stderr
		// Join, sync, list services and open a session each use one connection.
		for i := 0; i < 4; i++ {
			fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
			if err != nil {
				t.Fatal(err)
			}
			f := os.NewFile(uintptr(fds[0]), "B")
			cmd.ExtraFiles = append(cmd.ExtraFiles, os.NewFile(uintptr(fds[1]), name))
			server, err := net.FileConn(f)
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()
			if i == 1 {
				syncConnections = append(syncConnections, server)
			} else {
				go b.servePeer(server)
			}
		}
		err = cmd.Start()
		for _, f := range cmd.ExtraFiles {
			f.Close()
		}
		if err != nil {
			t.Fatal(err)
		}
		children[name] = cmd
	}

	// Hold both sync requests until both admissions are committed.
	for len(b.listMembers()) != 3 {
		select {
		case <-ctx.Done():
			t.Fatal("join timed out")
		case <-time.After(5 * time.Millisecond):
		}
	}
	for _, conn := range syncConnections {
		go b.servePeer(conn)
	}
	sessions := make(map[string]*dataSession)
	for i := 0; i < 2; i++ {
		s, err := b.acceptService(ctx, owner, "echo", 1)
		if err != nil {
			t.Fatal(err)
		}
		defer b.finishSession(s)
		select {
		case <-s.ready:
		case <-ctx.Done():
			t.Fatal("open timed out")
		}
		s.conn.SetDeadline(time.Now().Add(5 * time.Second))
		b.mu.Lock()
		name := b.members.active[s.peer].Name
		b.mu.Unlock()
		sessions[name] = s
	}
	for _, name := range []string{"A", "C"} {
		s := sessions[name]
		if s == nil {
			t.Fatalf("missing %s", name)
		}
		data, err := readFrame(s.conn, MaxData)
		if err != nil || !bytes.Equal(data, []byte{name[0], 0, 255}) {
			t.Fatalf("from %s: %x %v", name, data, err)
		}
		if err := writeFrame(s.conn, data); err != nil {
			t.Fatal(err)
		}
		if name == "C" {
			var block []byte
			for len(block) < (1<<20)+37 {
				frame, err := readFrame(s.conn, MaxData)
				if err != nil || len(frame) == 0 {
					t.Fatal(len(frame), err)
				}
				block = append(block, frame...)
			}
			if len(block) != (1<<20)+37 {
				t.Fatal(len(block))
			}
			if err := writeFrame(s.conn, nil); err != nil {
				t.Fatal(err)
			}
			for len(block) > 0 {
				size := min(len(block), MaxData)
				if err := writeFrame(s.conn, block[:size]); err != nil {
					t.Fatal(err)
				}
				block = block[size:]
			}
		}
		// A must have completely exited before B responds on C's live session.
		if err := children[name].Wait(); err != nil {
			t.Fatal(err)
		}
	}
}

func runJoiningProcess(t *testing.T, ctx context.Context, name string) {
	var in invite
	if err := json.NewDecoder(os.Stdin).Decode(&in); err != nil {
		t.Fatal(err)
	}
	fd := uintptr(3)
	dial := func(_ context.Context, addr string) (net.Conn, error) {
		if addr != in.Address || fd > 6 {
			return nil, fmt.Errorf("unexpected dial to %q", addr)
		}
		f := os.NewFile(fd, name)
		fd++
		defer f.Close()
		return net.FileConn(f)
	}
	node, err := New(Config{Name: name, DataDir: t.TempDir() + "/state", Advertise: fmt.Sprintf("127.0.0.1:%d", 19901+int(name[0]-'A')), Dial: dial})
	if err != nil {
		t.Fatal(err)
	}
	defer node.Close()
	if err := node.joinNetwork(ctx, in); err != nil {
		t.Fatal(err)
	}
	if err := node.syncTo(ctx, in.Address, in.Member); err != nil {
		t.Fatal(err)
	}
	if len(node.listMembers()) != 3 {
		t.Fatal("incomplete member list")
	}
	services, err := node.queryServices(ctx, in.Member)
	if err != nil || len(services) != 1 {
		t.Fatalf("query: %v %v", services, err)
	}
	runCClient(t, node, 2, os.Getenv("SRVX_TEST_CHANNEL"), in.Member, name)
}
