package srvx

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

const maxChanges = 2000

type Member struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Address string `json:"address"`
	Public  []byte `json:"public"`
}

type change struct {
	Network   string   `json:"network"`
	Actor     string   `json:"actor"`
	Operation string   `json:"operation"`
	Target    Member   `json:"target"`
	Parents   []string `json:"parents,omitempty"`
	UnixTime  int64    `json:"time"`
	Nonce     string   `json:"nonce"`
}

type signedChange struct {
	Change    change `json:"change"`
	Signature []byte `json:"signature"`
}

func randomID(size int) (string, error) {
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func validID(id string, size int) bool {
	if len(id) != size*2 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}
func (c signedChange) body() []byte {
	b, _ := json.Marshal(c.Change)
	return b
}
func (c signedChange) id() string { return digest(c.body()) }
func signChange(key ed25519.PrivateKey, network, actor, operation string, target Member, parents []string) (signedChange, error) {
	nonce, err := randomID(16)
	if err != nil {
		return signedChange{}, err
	}
	c := signedChange{Change: change{
		Network: network, Actor: actor, Operation: operation, Target: target,
		Parents: parents, UnixTime: time.Now().Unix(), Nonce: nonce,
	}}
	c.Signature = ed25519.Sign(key, c.body())
	return c, nil
}

type membership struct {
	network   string
	changes   []signedChange
	ancestors map[string]map[string]bool
	active    map[string]Member
	removed   map[string]bool
	heads     []string
	summary   string
}

// membershipAt resolves the maximal changes targeting each identity. A removal
// wins among concurrent changes. A new admission can follow a known removal.
func membershipAt(changes map[string]signedChange, ancestors map[string]map[string]bool, view map[string]bool) (map[string]Member, map[string]bool) {
	byTarget := make(map[string][]string)
	for id := range view {
		c := changes[id].Change
		byTarget[c.Target.ID] = append(byTarget[c.Target.ID], id)
	}
	active := make(map[string]Member)
	removed := make(map[string]bool)
	for target, ids := range byTarget {
		var winner string
		for _, id := range ids {
			superseded := false
			for _, other := range ids {
				if ancestors[other][id] {
					superseded = true
					break
				}
			}
			if superseded {
				continue
			}
			if changes[id].Change.Operation == "remove" {
				removed[target] = true
			}
			if id > winner {
				winner = id
			}
		}
		if !removed[target] && winner != "" {
			active[target] = changes[winner].Change.Target
		}
	}
	return active, removed
}

func validateMembership(network string, changes []signedChange) (membership, error) {
	m := membership{network: network, changes: changes, ancestors: make(map[string]map[string]bool)}
	if len(changes) == 0 || len(changes) > maxChanges || !validID(network, 16) {
		return m, fmt.Errorf("invalid member history size or network")
	}
	all := make(map[string]signedChange, len(changes))
	for _, item := range changes {
		c := item.Change
		if c.Network != network || !validID(c.Nonce, 16) ||
			len(c.Target.Public) != ed25519.PublicKeySize || c.Target.ID != digest(c.Target.Public) ||
			!validLabel(c.Target.Name, 128) || !validAddress(c.Target.Address) {
			return m, fmt.Errorf("invalid membership change")
		}
		id := item.id()
		if _, exists := all[id]; exists {
			return m, fmt.Errorf("duplicate membership change")
		}
		all[id] = item
	}
	known := make(map[string]bool, len(changes))
	parented := make(map[string]bool, len(changes))
	var root string
	for len(known) < len(changes) {
		before := len(known)
		for id, item := range all {
			if known[id] {
				continue
			}
			c := item.Change
			direct := make(map[string]bool)
			view := make(map[string]bool)
			waiting := false
			for _, parent := range c.Parents {
				if _, exists := all[parent]; !exists || direct[parent] || parent == id {
					return m, fmt.Errorf("invalid membership parent")
				}
				direct[parent] = true
				if !known[parent] {
					waiting = true
					continue
				}
				view[parent] = true
				for ancestor := range m.ancestors[parent] {
					view[ancestor] = true
				}
			}
			if waiting {
				continue
			}
			var author Member
			if c.Operation == "create" {
				if root != "" || len(c.Parents) != 0 || c.Actor != c.Target.ID {
					return m, fmt.Errorf("invalid network root")
				}
				root = id
				author = c.Target
			} else {
				if root == "" || !view[root] {
					return m, fmt.Errorf("membership change has no network root")
				}
				active, _ := membershipAt(all, m.ancestors, view)
				author = active[c.Actor]
				switch c.Operation {
				case "admit":
					if active[c.Target.ID].ID != "" {
						return m, fmt.Errorf("identity already admitted")
					}
				case "remove":
					if active[c.Target.ID].ID == "" {
						return m, fmt.Errorf("identity is not an active member")
					}
				default:
					return m, fmt.Errorf("invalid membership operation")
				}
			}
			if author.ID == "" || !ed25519.Verify(author.Public, item.body(), item.Signature) {
				return m, fmt.Errorf("membership change has an invalid signature or author")
			}
			m.ancestors[id] = view
			known[id] = true
			for parent := range direct {
				parented[parent] = true
			}
		}
		if before == len(known) {
			return m, fmt.Errorf("membership history has a cycle")
		}
	}
	m.active, m.removed = membershipAt(all, m.ancestors, known)
	for id := range all {
		if !parented[id] {
			m.heads = append(m.heads, id)
		}
	}
	sort.Strings(m.heads)
	// Each fixed-width head ID commits to its full chain of predecessors.
	m.summary = digest([]byte(strings.Join(m.heads, "")))
	return m, nil
}
