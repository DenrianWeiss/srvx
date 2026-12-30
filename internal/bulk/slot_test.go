//go:build darwin || windows

package bulk

import (
	"crypto/rand"
	"encoding/hex"
	"testing"
)

func TestSlot(t *testing.T) {
	var raw [12]byte
	rand.Read(raw[:])
	id := hex.EncodeToString(raw[:])
	if OpenSlot("../invalid", true) != nil {
		t.Fatal("invalid name")
	}
	a := OpenSlot(id, true)
	if a == nil {
		t.Fatal("create mapping")
	}
	defer a.Close()
	if OpenSlot(id, true) != nil {
		t.Fatal("collision")
	}
	b := OpenSlot(id, false)
	if b == nil {
		t.Fatal("open mapping")
	}
	defer b.Close()
	b.Data()[Max-1] = 37
	b.Publish()
	if !a.Ready() || a.Data()[Max-1] != 37 {
		t.Fatal("payload")
	}
	a.Release()
	if !b.Idle() {
		t.Fatal("release")
	}
}
