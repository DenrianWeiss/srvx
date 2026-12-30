package srvx

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestLegacyStateMigration(t *testing.T) {
	localPublic, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	remotePublic, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	local := Member{ID: digest(localPublic), Name: "local", Address: "127.0.0.1:1234", Public: localPublic}
	remote := Member{ID: digest(remotePublic), Name: "remote", Address: "127.0.0.1:1235", Public: remotePublic}
	network, err := randomID(16)
	if err != nil {
		t.Fatal(err)
	}
	create, err := signChange(private, network, local.ID, "create", local, nil)
	if err != nil {
		t.Fatal(err)
	}
	admit, err := signChange(private, network, local.ID, "admit", remote, []string{create.id()})
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{DataDir: filepath.Join(t.TempDir(), "state"), Name: local.Name, Advertise: local.Address}
	if err := os.Mkdir(cfg.DataDir, 0700); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(cfg.DataDir, "state.json")
	owner := &ipcClient{clientOwner: clientOwner{uid: 123, app: "echo"}, done: make(chan struct{})}
	bindings := []binding{
		{Network: network, UID: owner.uid, App: owner.app, Type: "echo", Instance: "one", Number: 17},
		{Network: network, UID: owner.uid, App: owner.app, Type: "echo", Instance: "two", Number: 19},
	}
	s := state{Key: private.Seed(), Network: network, Changes: []signedChange{create, admit}, Bindings: bindings}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	// An invalid source must leave the import uninitialized so it can be retried.
	if err := os.WriteFile(legacy, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if n, err := New(cfg); err == nil {
		n.Close()
		t.Fatal("invalid legacy state was accepted")
	}
	if err := os.WriteFile(legacy, b, 0600); err != nil {
		t.Fatal(err)
	}
	n, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	if n.id != local.ID || n.state.Network != network || n.members.active[remote.ID].ID != remote.ID {
		t.Fatalf("migration did not restore identity, network and remote member: %+v", n.listMembers())
	}
	if number, err := n.register(owner, "echo", "two", 0); err != nil || number != 19 {
		t.Fatalf("restored binding = %d, %v", number, err)
	}
	if err := n.release(owner, "echo", "one", true); err != nil {
		t.Fatal(err)
	}
	if err := n.removeMember(remote.ID); err != nil {
		t.Fatal(err)
	}
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(cfg.DataDir, stateFile)
	info, err := os.Stat(dbPath)
	// Windows exposes access control through the file DACL, not Unix mode bits.
	if err != nil || !privatePath(dbPath, info) || (runtime.GOOS != "windows" && info.Mode().Perm() != 0600) {
		t.Fatalf("state database permissions: %v, %v", info, err)
	}
	if backup, err := os.ReadFile(legacy); err != nil || string(backup) != string(b) {
		t.Fatalf("legacy state was modified: %v", err)
	}
	n, err = New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	if n.id != local.ID || n.state.Network != network || !n.members.removed[remote.ID] {
		t.Fatal("restart did not restore the migrated identity and new member removal")
	}
	if len(n.state.Bindings) != 1 || n.state.Bindings[0] != bindings[1] {
		t.Fatalf("restart restored unexpected bindings: %+v", n.state.Bindings)
	}
	if number, err := n.register(owner, "echo", "one", 17); err != nil || number != 17 {
		t.Fatalf("released number was not available after restart: %d, %v", number, err)
	}
}
