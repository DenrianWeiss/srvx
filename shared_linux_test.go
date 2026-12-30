package srvx

import (
	"bytes"
	"net"
	"os"
	"srvx/internal/bulk"
	"srvx/srvxc"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestSharedStream(t *testing.T) {
	dir := t.TempDir()
	n, err := New(Config{DataDir: dir + "/state", Advertise: "127.0.0.1:19902"})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	if _, err = n.createNetwork(); err != nil {
		t.Fatal(err)
	}
	path := dir + "/ipc"
	listener, err := listenIPC(path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go n.serveIPC(conn, uint32(os.Getuid()))
		}
	}()
	c, err := srvxc.Dial(path, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	number, err := c.Register("echo", "shared")
	if err != nil {
		t.Fatal(err)
	}
	a, b := net.Pipe()
	defer b.Close()
	b.SetDeadline(time.Now().Add(5 * time.Second))
	n.mu.Lock()
	svc := n.services[serviceKey{"echo", number}]
	session, err := n.makeSessionLocked(svc.owner, "peer", "stream", &peerConn{peerStream: a, raw: a}, false)
	n.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	close(session.ready)
	svc.inbox <- session
	s, err := c.Accept("echo", number)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !s.SupportsShared() {
		t.Fatal("missing memfd negotiation")
	}
	data := bytes.Repeat([]byte("01234567"), bulk.Max/8)
	fd, err := unix.MemfdCreate("test", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		t.Fatal(err)
	}
	file := os.NewFile(uintptr(fd), "test")
	defer file.Close()
	if _, err = file.Write(data); err != nil {
		t.Fatal(err)
	}
	if err = s.SendShared(file); err == nil {
		t.Fatal("accepted mutable file")
	}
	if _, err = unix.FcntlInt(file.Fd(), unix.F_ADD_SEALS, unix.F_SEAL_WRITE|unix.F_SEAL_SHRINK|unix.F_SEAL_GROW); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Write([]byte("before")); err != nil {
		t.Fatal(err)
	}
	if err = s.SendShared(file); err != nil {
		t.Fatal(err)
	}
	file.Close()
	if _, err = s.Write([]byte("after")); err != nil {
		t.Fatal(err)
	}
	for _, want := range [][]byte{[]byte("before"), data, []byte("after")} {
		for len(want) > 0 {
			frame, err := readFrame(b, MaxData)
			size := min(len(want), MaxData)
			if err != nil || !bytes.Equal(frame, want[:size]) {
				t.Fatal("unexpected frame", len(frame), err)
			}
			want = want[size:]
		}
	}
}

func TestSharedRejectDescriptors(t *testing.T) {
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(pair[0])
	file := os.NewFile(uintptr(pair[1]), "receiver")
	receiver, err := net.FileConn(file)
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer receiver.Close()
	receiver.SetDeadline(time.Now().Add(3 * time.Second))
	for _, size := range []int{1, 0, bulk.Max + 1} {
		fd, err := unix.MemfdCreate("invalid", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
		if err != nil {
			t.Fatal(err)
		}
		defer unix.Close(fd)
		if err = unix.Ftruncate(fd, int64(size)); err != nil {
			t.Fatal(err)
		}
		if size != 1 {
			if _, err = unix.FcntlInt(uintptr(fd), unix.F_ADD_SEALS, unix.F_SEAL_WRITE|unix.F_SEAL_SHRINK|unix.F_SEAL_GROW); err != nil {
				t.Fatal(err)
			}
		}
		for _, rights := range [][]byte{nil, unix.UnixRights(fd), unix.UnixRights(fd, fd), unix.UnixRights(fd, fd, fd)} {
			if err = unix.Sendmsg(pair[0], []byte{1}, rights, nil, 0); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			if err = forwardShared(&out, receiver); err == nil || out.Len() != 0 {
				t.Fatal("accepted invalid descriptor", size)
			}
		}
	}
}
