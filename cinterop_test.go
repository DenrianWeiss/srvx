//go:build darwin || linux

package srvx

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Exercise the actual IPC stream decoder in a separate C process. Passing the
// connected fd also works on builders where binding a local socket is disabled.
func runCClient(t *testing.T, n *Node, count int, executable string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, args...)
	done := make(chan struct{}, count)
	for range count {
		pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
		if err != nil {
			t.Fatal(err)
		}
		server := os.NewFile(uintptr(pair[0]), "srvxd")
		client := os.NewFile(uintptr(pair[1]), "srvxc")
		defer client.Close()
		c, err := net.FileConn(server)
		server.Close()
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		uid, err := peerUID(c)
		if err != nil || uid != uint32(os.Getuid()) {
			t.Fatalf("peer uid: %d, %v", uid, err)
		}
		go func() {
			n.serveIPC(c, uid)
			done <- struct{}{}
		}()
		cmd.ExtraFiles = append(cmd.ExtraFiles, client)
	}
	out, err := cmd.CombinedOutput()
	for _, f := range cmd.ExtraFiles {
		f.Close()
	}
	if err != nil {
		t.Fatalf("C client %v: %v\n%s", args, err, out)
	}
	for range count {
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal("daemon did not release the IPC session after the C client exited")
		}
	}
	return string(out)
}

func buildCClient(t *testing.T, sources ...string) string {
	t.Helper()
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("C interop requires cc")
	}
	executable := filepath.Join(t.TempDir(), "interop")
	args := []string{"-std=c11", "-Wall", "-Wextra", "-o", executable}
	args = append(args, sources...)
	if out, err := exec.Command(cc, args...).CombinedOutput(); err != nil {
		t.Fatalf("compile C client: %v\n%s", err, out)
	}
	return executable
}

func TestCServiceRegistration(t *testing.T) {
	exe := buildCClient(t, "-Iinclude", "-pthread", "testdata/interop.c", "client/srvxc.c")
	config := Config{DataDir: t.TempDir() + "/state", Advertise: "127.0.0.1:12000"}
	node, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	defer node.Close()
	if _, err := node.createNetwork(); err != nil {
		t.Fatal(err)
	}
	first := runCClient(t, node, 1, exe, "register")
	if err := node.Close(); err != nil {
		t.Fatal(err)
	}
	node, err = New(config)
	if err != nil {
		t.Fatal(err)
	}
	defer node.Close()
	second := runCClient(t, node, 1, exe, "restore")
	if first != second {
		t.Fatalf("binding changed from %q to %q", first, second)
	}
	runCClient(t, node, 1, exe, "release")
}
