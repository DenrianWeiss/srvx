package srvx

import (
	"crypto/ed25519"
	"fmt"
	"reflect"
	"testing"
)

// Peers that reconnect can receive signed histories in different orders.
// Each new member here was introduced by a different existing member.
func TestConcurrentMembershipConvergence(t *testing.T) {
	const network = "0123456789abcdef0123456789abcdef"
	keys := make([]ed25519.PrivateKey, 10)
	devices := make([]Member, len(keys))
	for i := range keys {
		pub, priv, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		keys[i] = priv
		devices[i] = Member{ID: digest(pub), Public: pub, Name: "workspace", Address: fmt.Sprintf("127.0.0.1:%d", 14000+i)}
	}
	change := func(actor int, op string, target int, parents ...string) signedChange {
		t.Helper()
		c, err := signChange(keys[actor], network, devices[actor].ID, op, devices[target], parents)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	history := []signedChange{change(0, "create", 0)}
	for i := 1; i < 5; i++ {
		history = append(history, change(i-1, "admit", i, history[i-1].id()))
	}
	branch := history[4].id()
	for i := 5; i < 10; i++ {
		history = append(history, change(i-5, "admit", i, branch))
	}
	check := func(want int) membership {
		t.Helper()
		m, err := validateMembership(network, history)
		if err != nil || len(m.active) != want {
			t.Fatalf("got %d active, want %d: %v", len(m.active), want, err)
		}
		for i := 1; i < len(history); i++ {
			rotated := append(append([]signedChange{}, history[i:]...), history[:i]...)
			other, err := validateMembership(network, rotated)
			if err != nil || !reflect.DeepEqual(m.active, other.active) || !reflect.DeepEqual(m.removed, other.removed) || !reflect.DeepEqual(m.heads, other.heads) {
				t.Fatalf("different view for rotation %d: %v", i, err)
			}
		}
		return m
	}
	m := check(10)
	history = append(history, change(6, "remove", 7, m.heads...), change(7, "remove", 6, m.heads...))
	m = check(8)
	for _, i := range []int{6, 7} {
		if !m.removed[devices[i].ID] {
			t.Fatalf("missing concurrent removal of %d", i)
		}
	}
	history = append(history, change(0, "admit", 7, m.heads...))
	m = check(9)
	if !m.removed[devices[6].ID] || m.active[devices[7].ID].ID == "" {
		t.Fatal("readmission affected wrong member")
	}
}
