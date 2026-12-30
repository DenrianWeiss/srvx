package srvx

import (
	"context"
	"testing"
	"time"
)

func TestPairWindow(t *testing.T) {
	node := func(name string) *Node {
		n, err := New(Config{Name: name, DataDir: t.TempDir() + "/state", Listen: "127.0.0.1:0", DisableDiscovery: true, DisableQUIC: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { n.Close() })
		if err := n.Start(); err != nil {
			t.Fatal(err)
		}
		return n
	}
	a, b, c, d := node("工作站"), node("笔记本"), node("三"), node("手动")
	user := &ipcClient{done: make(chan struct{})}
	call := func(n *Node, method string, args object) any {
		value, err := n.pairRPC(context.Background(), user, "pair."+method, args)
		if err != nil {
			t.Fatalf("%s %s: %v", n.cfg.Name, method, err)
		}
		return value
	}
	wait := func(n *Node, want string) object {
		for range 300 {
			v := call(n, "status", nil).(object)
			if v["state"] == want {
				return v
			}
			if v["state"] == "failed" {
				t.Fatalf("failed on %s waiting %s", n.cfg.Name, want)
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("timed out waiting for " + want)
		return nil
	}
	b.candidate(a.address)
	if len(call(b, "nearby", nil).([]any)) != 0 {
		t.Fatal("visible before consent")
	}
	for i, joiner := range []*Node{b, b, c, d} {
		args := object{}
		if i == 2 {
			args["mode"] = "file"
		}
		host := call(a, "listen", args).(object)
		var target object
		if i == 3 {
			target = object{"manual": host["address"]}
		} else if i == 2 {
			target = object{"file": host["file"]}
			if len(call(b, "nearby", nil).([]any)) != 0 {
				t.Fatal("file-only visible")
			}
		} else {
			list := call(b, "nearby", nil).([]any)
			if len(list) != 1 {
				t.Fatal("missing host")
			}
			target = list[0].(object)
		}
		call(joiner, "connect", target)
		av, bv := wait(a, "verify"), wait(joiner, "verify")
		if av["code"] != bv["code"] || av["id"] != joiner.id || bv["id"] != a.id {
			t.Fatal("mismatched confirmation")
		}
		if _, err := a.pairRPC(context.Background(), user, "pair.confirm", object{"code": "wrong"}); err == nil {
			t.Fatal("accepted stale code")
		}
		call(a, "confirm", av)
		if i == 0 {
			call(b, "cancel", nil)
			wait(a, "failed")
			if len(a.listMembers()) != 0 || len(b.listMembers()) != 0 {
				t.Fatal("paired after cancellation")
			}
		} else {
			call(joiner, "confirm", bv)
			wait(a, "done")
			wait(joiner, "done")
			if len(joiner.listMembers()) != i+1 || len(a.listMembers()) != i+1 {
				t.Fatal("incorrect membership")
			}
			call(joiner, "cancel", nil)
		}
		call(a, "cancel", nil)
	}
}

func TestManualAddress(t *testing.T) {
	for in, want := range map[string]string{" 10.211.55.2 ": "10.211.55.2:47839", "10.211.55.2:1234": "10.211.55.2:1234", "::1": "[::1]:47839", "[fd00::1]:1234": "[fd00::1]:1234"} {
		if got, e := manualAddress(in); e != nil || got != want {
			t.Errorf("%s got %q %v", in, got, e)
		}
	}
	for _, in := range []string{"", "server.local", "1.2.3.4:0", "10.0.0.1:65536", "224.0.0.251", "255.255.255.255", "::", "0.0.0.0", "http://10.0.0.2", "10.0.0.0/24"} {
		if _, e := manualAddress(in); e == nil {
			t.Errorf("accepted %q", in)
		}
	}
}

func TestAutomaticPairReverse(t *testing.T) {
	newDevice := func(name string) *Node {
		n, err := New(Config{Name: name, DataDir: t.TempDir() + "/state", Listen: "127.0.0.1:0", DisableDiscovery: true, DisableQUIC: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { n.Close() })
		if err := n.Start(); err != nil {
			t.Fatal(err)
		}
		return n
	}
	a, b := newDevice("group"), newDevice("new")
	if _, err := a.createNetwork(); err != nil {
		t.Fatal(err)
	}
	owner := &ipcClient{done: make(chan struct{})}
	call := func(n *Node, method string, args object) any {
		value, err := n.pairRPC(context.Background(), owner, "pair."+method, args)
		if err != nil {
			t.Fatalf("%s %s: %v", n.cfg.Name, method, err)
		}
		return value
	}
	for _, n := range []*Node{a, b} {
		call(n, "listen", object{"mode": "auto"})
	}
	a.candidate(b.address)
	b.candidate(a.address)
	list := call(a, "nearby", nil).([]any)
	if len(list) != 1 || len(call(b, "nearby", nil).([]any)) != 1 {
		t.Fatal("both devices must be visible")
	}
	call(a, "connect", list[0].(object))
	wait := func(n *Node, want string) object {
		for range 200 {
			v := call(n, "status", nil).(object)
			if v["state"] == want {
				return v
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("timed out waiting for " + want)
		return nil
	}
	left, right := wait(a, "verify"), wait(b, "verify")
	if left["code"] != right["code"] {
		t.Fatal("code mismatch")
	}
	call(a, "confirm", left)
	if len(b.listMembers()) != 0 || len(a.listMembers()) != 1 {
		t.Fatal("one-sided enrollment")
	}
	call(b, "confirm", right)
	wait(a, "done")
	wait(b, "done")
	if len(b.listMembers()) != 2 || len(a.listMembers()) != 2 {
		t.Fatal("missing members")
	}
	for _, n := range []*Node{a, b} {
		call(n, "cancel", nil)
		call(n, "listen", object{"mode": "auto"})
	}
	if len(call(a, "nearby", nil).([]any)) != 0 {
		t.Fatal("already paired device still visible")
	}
}
