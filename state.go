package srvx

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	bolt "go.etcd.io/bbolt"
)

const stateFile = "state.db"

var (
	identityBucket = []byte("identity")
	changesBucket  = []byte("changes")
	bindingsBucket = []byte("bindings")
	seedKey        = []byte("seed")
	networkKey     = []byte("network")
)

type binding struct {
	Network  string `json:"network"`
	UID      uint32 `json:"uid"`
	App      string `json:"app"`
	Type     string `json:"type"`
	Instance string `json:"instance"`
	Number   uint32 `json:"number"`
}

type state struct {
	Key      []byte         `json:"key"`
	Network  string         `json:"network,omitempty"`
	Changes  []signedChange `json:"changes,omitempty"`
	Bindings []binding      `json:"bindings,omitempty"`
}

func readLegacyState(path string) (state, error) {
	var s state
	b, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("invalid state: %w", err)
	}
	return s, nil
}

var ErrPrivateState = errors.New("device data must be private")

func openState(dir string) (db *bolt.DB, s state, err error) {
	path := filepath.Join(dir, stateFile)
	info, err := os.Lstat(path)
	if err == nil && (!info.Mode().IsRegular() || !privatePath(path, info)) {
		return nil, s, fmt.Errorf("state database must be a private regular file: %w", ErrPrivateState)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, s, err
	}
	db, err = bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, s, err
	}
	if s, err = loadState(db, dir); err != nil {
		_ = db.Close()
		return nil, s, err
	}
	return db, s, nil
}

func loadState(db *bolt.DB, dir string) (state, error) {
	var s state
	var initialized bool
	if err := db.View(func(tx *bolt.Tx) error {
		identity := tx.Bucket(identityBucket)
		if identity == nil {
			return nil
		}
		initialized = true
		s.Key = append([]byte(nil), identity.Get(seedKey)...)
		s.Network = string(identity.Get(networkKey))
		if err := readStateRecords(tx.Bucket(changesBucket), &s.Changes); err != nil {
			return err
		}
		return readStateRecords(tx.Bucket(bindingsBucket), &s.Bindings)
	}); err != nil {
		return state{}, fmt.Errorf("read state database: %w", err)
	}
	if initialized {
		return s, nil
	}
	s, err := readLegacyState(filepath.Join(dir, "state.json"))
	switch {
	case errors.Is(err, os.ErrNotExist):
		_, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return state{}, err
		}
		s.Key = private.Seed()
	case err != nil:
		return state{}, err
	}
	if len(s.Key) != ed25519.SeedSize {
		return state{}, fmt.Errorf("invalid stored device identity")
	}
	if s.Network != "" || len(s.Changes) != 0 {
		if _, err := validateMembership(s.Network, s.Changes); err != nil {
			return state{}, err
		}
	}
	// A single commit initializes the identity and both record sets. Leave the
	// source in place so an interrupted import can be safely retried.
	if err := saveState(db, s); err != nil {
		return state{}, err
	}
	return s, nil
}

func readStateRecords[T any](b *bolt.Bucket, records *[]T) error {
	if b == nil {
		return fmt.Errorf("missing state records")
	}
	return b.ForEach(func(_, value []byte) error {
		var item T
		if err := json.Unmarshal(value, &item); err != nil {
			return err
		}
		*records = append(*records, item)
		return nil
	})
}

func writeStateRecords[T any](tx *bolt.Tx, name []byte, records []T) error {
	b, err := tx.CreateBucketIfNotExists(name)
	if err != nil {
		return err
	}
	var key [8]byte
	for i, record := range records {
		value, err := json.Marshal(record)
		if err != nil {
			return err
		}
		binary.BigEndian.PutUint64(key[:], uint64(i))
		if err := b.Put(key[:], value); err != nil {
			return err
		}
	}
	binary.BigEndian.PutUint64(key[:], uint64(len(records)))
	cursor := b.Cursor()
	for k, _ := cursor.Seek(key[:]); k != nil; k, _ = cursor.Seek(key[:]) {
		if err := cursor.Delete(); err != nil {
			return err
		}
	}
	return nil
}

func saveState(db *bolt.DB, s state) error {
	return db.Update(func(tx *bolt.Tx) error {
		identity, err := tx.CreateBucketIfNotExists(identityBucket)
		if err != nil {
			return err
		}
		if err := identity.Put(seedKey, s.Key); err != nil {
			return err
		}
		if err := identity.Put(networkKey, []byte(s.Network)); err != nil {
			return err
		}
		if err := writeStateRecords(tx, changesBucket, s.Changes); err != nil {
			return err
		}
		return writeStateRecords(tx, bindingsBucket, s.Bindings)
	})
}

func (n *Node) updateState(s state) error {
	if err := saveState(n.db, s); err != nil {
		return err
	}
	n.state = s
	return nil
}

func (n *Node) setMembership(network string, changes []signedChange) error {
	m, err := validateMembership(network, changes)
	if err != nil {
		return err
	}
	s := n.state
	s.Network, s.Changes = network, changes
	if err := n.updateState(s); err != nil {
		return err
	}
	n.members = m
	_, localActive := m.active[n.id]
	if !localActive {
		clear(n.invites)
		for key, svc := range n.services {
			n.stopServiceLocked(key, svc)
		}
	}
	for id := range n.peerViews {
		if m.active[id].ID == "" {
			delete(n.peerViews, id)
		}
	}
	for session := range n.sessions {
		if _, active := m.active[session.peer]; !active || !localActive {
			session.close()
			delete(n.sessions, session)
			delete(n.attachments, session.token)
			if session.outbound {
				delete(n.connections, session.conn)
			}
			if session.timer != nil {
				session.timer.Stop()
			}
		}
	}
	return nil
}

func (n *Node) mergeMembership(network string, incoming []signedChange) error {
	if n.state.Network != network {
		return problem("WRONG_NETWORK", "peer belongs to another network")
	}
	if len(incoming) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	for _, c := range n.state.Changes {
		seen[c.id()] = true
	}
	changes := append([]signedChange(nil), n.state.Changes...)
	for _, c := range incoming {
		if !seen[c.id()] {
			changes = append(changes, c)
			seen[c.id()] = true
		}
	}
	if len(changes) == len(n.state.Changes) {
		return nil
	}
	return n.setMembership(network, changes)
}
