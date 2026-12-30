package srvx

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"time"
)

type peerRequest struct {
	Summary     string         `json:"summary,omitempty"`
	Op          string         `json:"op"`
	Network     string         `json:"network"`
	Instance    string         `json:"instance"`
	Address     string         `json:"address"`
	Name        string         `json:"name,omitempty"`
	Token       string         `json:"token,omitempty"`
	Changes     []signedChange `json:"changes,omitempty"`
	ServiceType string         `json:"service_type,omitempty"`
	Number      uint32         `json:"number,omitempty"`
	Mode        string         `json:"mode,omitempty"`
}

type peerReply struct {
	Summary  string         `json:"summary,omitempty"`
	Error    *fault         `json:"error,omitempty"`
	Network  string         `json:"network,omitempty"`
	Instance string         `json:"instance,omitempty"`
	Address  string         `json:"address,omitempty"`
	Changes  []signedChange `json:"changes,omitempty"`
	Services []serviceInfo  `json:"services,omitempty"`
}

func (n *Node) servePeerRequest(ctx context.Context, conn *peerConn, key ed25519.PublicKey) {
	var req peerRequest
	if err := readJSON(conn, &req); err != nil {
		return
	}
	id := digest(key)
	var response peerReply
	var session *dataSession
	var err error
	switch req.Op {
	case "pair.info", "pair.begin", "pair.offer":
		n.acceptPair(conn, key, req)
		return
	case "join":
		response, err = n.receiveJoin(req, id, key)
	case "sync":
		response, err = n.receiveSync(req, id)
	case "services", "open":
		response, session, err = n.receiveService(req, id, conn)
	default:
		err = problem("UNKNOWN_METHOD", "unsupported peer operation")
	}
	if err != nil {
		response = peerReply{Error: faultFor(err)}
	}
	if err := writeJSON(conn, response); err != nil {
		if session != nil {
			n.finishSession(session)
		}
		return
	}
	if session == nil {
		if conn.quic != nil {
			// Let the client read the buffered reply before closing the connection.
			_ = conn.peerStream.Close()
			select {
			case <-ctx.Done():
			case <-conn.quic.Context().Done():
			case <-n.closed:
			}
		}
		return
	}
	_ = conn.SetDeadline(time.Time{})
	close(session.ready)
	select {
	case <-session.done:
	case <-conn.done():
	case <-n.closed:
	}
	n.finishSession(session)
}

func (n *Node) requestPeer(ctx context.Context, address, expected string, req peerRequest) (*peerConn, peerReply, string, error) {
	return n.requestPeerVia(ctx, address, expected, req, "")
}
func (n *Node) requestPeerVia(ctx context.Context, address, expected string, req peerRequest, transport string) (*peerConn, peerReply, string, error) {
	var reply peerReply
	dial := n.connectPeer
	switch transport {
	case "tcp":
		dial = n.dialTCP
	case "quic":
		if n.cfg.DisableQUIC || n.cfg.Dial != nil {
			return nil, reply, "", problem("UNREACHABLE", "QUIC disabled")
		}
		dial = n.dialQUIC
	case "":
	default:
		return nil, reply, "", problem("INVALID_ARGUMENT", "unknown transport")
	}
	conn, id, err := dial(ctx, address, expected)
	if err != nil {
		return nil, reply, "", err
	}
	success := false
	defer func() {
		if !success {
			n.closePeer(conn)
		}
	}()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return nil, reply, "", err
	}
	if err := writeJSON(conn, req); err != nil {
		return nil, reply, "", err
	}
	if err := readJSON(conn, &reply); err != nil {
		return nil, reply, "", err
	}
	if reply.Error != nil {
		return nil, reply, "", reply.Error
	}
	if !stop() {
		return nil, reply, "", ctx.Err()
	}
	success = true
	return conn, reply, id, nil
}

func (n *Node) receiveJoin(req peerRequest, id string, key ed25519.PublicKey) (peerReply, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if req.Network != n.state.Network || n.members.active[n.id].ID == "" {
		return peerReply{}, problem("WRONG_NETWORK", "invitations require an active network")
	}
	if !validID(req.Instance, 16) || !validLabel(req.Name, 128) || !validAddress(req.Address) {
		return peerReply{}, problem("INVALID_ARGUMENT", "invalid joining device description")
	}
	expiration, ok := n.invites[req.Token]
	if !ok || !expiration.After(time.Now()) {
		return peerReply{}, problem("INVITE_INVALID", "invitation is expired or unrecognized")
	}
	reply, err := n.admitLocked(req, id, key)
	if err == nil {
		delete(n.invites, req.Token)
	}
	return reply, err
}
func (n *Node) admitLocked(req peerRequest, id string, key ed25519.PublicKey) (peerReply, error) {
	if n.members.active[id].ID != "" {
		return peerReply{}, problem("ALREADY_JOINED", "this identity is already a member")
	}
	member := Member{ID: id, Name: req.Name, Address: req.Address, Public: key}
	item, err := signChange(n.key, n.state.Network, n.id, "admit", member, n.members.heads)
	if err != nil {
		return peerReply{}, err
	}
	if err := n.setMembership(n.state.Network, append(append([]signedChange(nil), n.state.Changes...), item)); err != nil {
		return peerReply{}, err
	}
	_ = n.observeLocked(id, req.Instance, req.Address)
	return n.statusLocked(true), nil
}

func (n *Node) joinNetwork(ctx context.Context, in invite) error {
	if !validID(in.Network, 16) || !validID(in.Member, 32) || !validID(in.Token, 24) || !validAddress(in.Address) {
		return problem("INVALID_ARGUMENT", "invalid invitation")
	}
	n.mu.Lock()
	if n.state.Network != "" && (n.state.Network != in.Network || n.members.active[n.id].ID != "") {
		n.mu.Unlock()
		return problem("ALREADY_JOINED", "this instance already has a network")
	}
	address := n.address
	n.mu.Unlock()
	if !validAddress(address) {
		return problem("NOT_READY", "daemon needs an advertised address")
	}
	req := peerRequest{Op: "join", Network: in.Network, Instance: n.instance, Address: address, Name: n.cfg.Name, Token: in.Token}
	conn, reply, _, err := n.requestPeer(ctx, in.Address, in.Member, req)
	if err != nil {
		return err
	}
	defer n.closePeer(conn)
	return n.applyJoin(in, reply)
}
func (n *Node) applyJoin(in invite, reply peerReply) error {
	m, err := validateMembership(in.Network, reply.Changes)
	if err != nil || reply.Network != in.Network || m.active[in.Member].ID == "" || m.active[n.id].ID == "" {
		return problem("AUTH_FAILED", "invitation did not establish valid membership")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.state.Network != "" && n.state.Network != in.Network {
		return problem("ALREADY_JOINED", "network changed while joining")
	}
	if err := n.setMembership(in.Network, reply.Changes); err != nil {
		return err
	}
	if err := n.observeLocked(in.Member, reply.Instance, reply.Address); err != nil {
		return err
	}
	// A reachable invitation may use another interface than the advertised one.
	n.hints[in.Member] = in.Address
	return nil
}

func (n *Node) observeLocked(id, instance, address string) error {
	if !validID(instance, 16) || !validAddress(address) {
		return problem("AUTH_FAILED", "invalid peer instance or address")
	}
	old := n.running[id]
	now := time.Now()
	if old.instance != "" && old.instance != instance && now.Sub(old.seen) < 8*time.Second {
		return problem("DUPLICATE_IDENTITY", "another instance of this identity is active")
	}
	n.running[id] = observation{instance: instance, seen: now}
	if old.instance != instance || n.hints[id] == "" || n.hints[id] == n.members.active[id].Address {
		n.hints[id] = address
	}
	return nil
}

func (n *Node) statusLocked(history bool) peerReply {
	reply := peerReply{Network: n.state.Network, Instance: n.instance, Address: n.address}
	if history {
		reply.Changes = n.state.Changes
	}
	return reply
}
func (n *Node) requestLocked(op string) peerRequest {
	return peerRequest{Op: op, Network: n.state.Network, Instance: n.instance, Address: n.address}
}

func (n *Node) receiveSync(req peerRequest, id string) (peerReply, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if req.Network != n.state.Network || req.Network == "" {
		return peerReply{}, problem("WRONG_NETWORK", "sync requires the same network")
	}
	if n.members.active[id].ID == "" && !n.members.removed[id] {
		return peerReply{}, problem("AUTH_FAILED", "unknown member")
	}
	if err := n.observeLocked(id, req.Instance, req.Address); err != nil {
		return peerReply{}, err
	}
	if err := n.mergeMembership(req.Network, req.Changes); err != nil {
		return peerReply{}, problem("INVALID_MEMBERSHIP", err.Error())
	}

	if n.members.active[id].ID != "" {
		reply := n.statusLocked(req.Summary != n.members.summary)
		reply.Summary = n.members.summary
		return reply, nil
	}
	// A revoked peer receives only the removals that affect it and their
	// causal prefixes. It cannot use sync to learn later admissions.
	reply := n.statusLocked(false)
	allowed := make(map[string]bool)
	for _, item := range n.state.Changes {
		if item.Change.Target.ID != id || item.Change.Operation != "remove" {
			continue
		}
		key := item.id()
		allowed[key] = true
		for parent := range n.members.ancestors[key] {
			allowed[parent] = true
		}
	}
	for _, item := range n.state.Changes {
		if allowed[item.id()] {
			reply.Changes = append(reply.Changes, item)
		}
	}
	return reply, nil
}

func (n *Node) syncTo(ctx context.Context, address, expected string) error {
	n.mu.Lock()
	req := n.requestLocked("sync")
	req.Summary = n.members.summary
	// Only skip a push after the authenticated peer has acknowledged the
	// same view. If it restores an older backup its next reply invalidates
	// the acknowledgement and the following sync repairs the missing history.
	if expected != "" && n.peerViews[expected] != req.Summary {
		req.Changes = n.state.Changes
	}
	n.mu.Unlock()
	if req.Network == "" {
		return nil
	}
	conn, reply, id, err := n.requestPeer(ctx, address, expected, req)
	if err != nil {
		return err
	}
	defer n.closePeer(conn)
	n.mu.Lock()
	defer n.mu.Unlock()
	if err := n.observeLocked(id, reply.Instance, reply.Address); err != nil {
		return err
	}
	if err := n.mergeMembership(reply.Network, reply.Changes); err != nil {
		return err
	}
	n.hints[id] = address
	if reply.Summary == n.members.summary {
		n.peerViews[id] = reply.Summary
	} else {
		delete(n.peerViews, id)
	}
	return nil
}

func (n *Node) syncOnce(ctx context.Context) {
	n.mu.Lock()
	targets := make(map[string]string)
	for id, member := range n.members.active {
		if id == n.id {
			continue
		}
		address := n.hints[id]
		if address == "" {
			address = member.Address
		}
		targets[address] = id
	}
	for address, seen := range n.candidates {
		if time.Since(seen) > 2*time.Minute {
			delete(n.candidates, address)
			continue
		}
		if address != n.address {
			if _, ok := targets[address]; !ok {
				targets[address] = ""
			}
		}
	}
	n.mu.Unlock()
	// A bounded set of workers keeps an offline member from delaying reachable peers.
	jobs := make(chan [2]string)
	done := make(chan struct{}, 8)
	for range 8 {
		go func() {
			for item := range jobs {
				attempt, cancel := context.WithTimeout(ctx, 3*time.Second)
				_ = n.syncTo(attempt, item[0], item[1])
				cancel()
			}
			done <- struct{}{}
		}()
	}
	for address, id := range targets {
		select {
		case <-ctx.Done():
		case jobs <- [2]string{address, id}:
		}
	}
	close(jobs)
	for range 8 {
		<-done
	}
}
func (n *Node) syncLoop() {
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-n.closed:
			return
		case <-t.C:
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			n.syncOnce(ctx)
			cancel()
		}
	}
}
func (n *Node) peerAddress(id string) (string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.members.active[n.id].ID == "" {
		return "", problem("NOT_A_MEMBER", "join or create a network first")
	}
	m := n.members.active[id]
	if m.ID == "" {
		return "", problem("UNKNOWN_DEVICE", "target identity is not an active member")
	}
	if obs := n.running[id]; obs.conflict {
		return "", problem("DUPLICATE_IDENTITY", "target identity has an unresolved conflict")
	}
	if addr := n.hints[id]; addr != "" {
		return addr, nil
	}
	if !validAddress(m.Address) {
		return "", problem("UNREACHABLE", fmt.Sprintf("device %s has no address", id))
	}
	return m.Address, nil
}
func isFault(err error, code string) bool {
	var f *fault
	return errors.As(err, &f) && f.Code == code
}
