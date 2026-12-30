package srvx

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"sort"
	"srvx/internal/bulk"
	"sync"
	"time"
)

type clientOwner struct {
	uid uint32
	app string
}

type ipcClient struct {
	clientOwner
	done chan struct{}
}

type serviceKey struct {
	kind   string
	number uint32
}
type service struct {
	binding binding
	owner   *ipcClient
	allowed map[string]bool
	inbox   chan *dataSession
	done    chan struct{}
}
type serviceInfo struct {
	Type   string `json:"type"`
	Number uint32 `json:"number"`
}

type dataSession struct {
	peer         string
	service      *service
	owner        *ipcClient
	mode         string
	token        string
	conn         *peerConn
	outbound     bool
	bulk, shared bool
	slot, rx     *bulk.Slot
	ready        chan struct{}
	done         chan struct{}
	once         sync.Once
	timer        *time.Timer
}

func (s *dataSession) close() {
	s.once.Do(func() {
		close(s.done)
		s.conn.Close()
	})
}
func (n *Node) finishSession(s *dataSession) {
	s.close()
	n.mu.Lock()
	delete(n.sessions, s)
	delete(n.attachments, s.token)
	if s.outbound {
		delete(n.connections, s.conn)
	}
	if s.timer != nil {
		s.timer.Stop()
	}
	n.mu.Unlock()
}

func (n *Node) register(owner *ipcClient, kind, instance string, requested uint32) (uint32, error) {
	if !validLabel(kind, 64) || !validLabel(instance, 128) {
		return 0, problem("INVALID_ARGUMENT", "type and instance are required")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.members.active[n.id].ID == "" {
		return 0, problem("NOT_A_MEMBER", "join or create a network before registering")
	}
	var existing binding
	occupied := make(map[uint32]bool)
	for _, b := range n.state.Bindings {
		if b.Network != n.state.Network || b.Type != kind {
			continue
		}
		occupied[b.Number] = true
		if b.UID == owner.uid && b.App == owner.app && b.Instance == instance {
			existing = b
		}
	}
	if existing.Number != 0 {
		if requested != 0 && requested != existing.Number {
			return 0, problem("SERVICE_NUMBER_CONFLICT", "instance already has a different service number")
		}
	} else {
		number := requested
		if number == 0 {
			number = 1
			for occupied[number] {
				if number == math.MaxUint32 {
					return 0, problem("SERVICE_NUMBER_CONFLICT", "no service numbers are available")
				}
				number++
			}
		} else if occupied[number] {
			return 0, problem("SERVICE_NUMBER_CONFLICT", "service number is already reserved")
		}
		existing = binding{Network: n.state.Network, UID: owner.uid, App: owner.app, Type: kind, Instance: instance, Number: number}
		state := n.state
		state.Bindings = append(append([]binding(nil), state.Bindings...), existing)
		if err := n.updateState(state); err != nil {
			return 0, err
		}
	}
	key := serviceKey{kind, existing.Number}
	if s := n.services[key]; s != nil {
		if s.owner == owner {
			return existing.Number, nil
		}
		return 0, problem("SERVICE_INSTANCE_ACTIVE", "instance is registered by another live client")
	}
	n.services[key] = &service{binding: existing, owner: owner, allowed: make(map[string]bool), inbox: make(chan *dataSession, 64), done: make(chan struct{})}
	return existing.Number, nil
}
func belongs(b binding, owner *ipcClient, kind, instance, network string) bool {
	return b.UID == owner.uid && b.App == owner.app && b.Type == kind && b.Instance == instance && b.Network == network
}
func (n *Node) release(owner *ipcClient, kind, instance string, permanent bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	for i, b := range n.state.Bindings {
		if !belongs(b, owner, kind, instance, n.state.Network) {
			continue
		}
		key := serviceKey{kind, b.Number}
		s := n.services[key]
		if s != nil && s.owner != owner {
			return problem("SERVICE_INSTANCE_ACTIVE", "another client owns the live registration")
		}
		if permanent && s != nil {
			return problem("SERVICE_INSTANCE_ACTIVE", "stop the service before releasing its number")
		}
		if permanent {
			pending := n.state
			pending.Bindings = append(append([]binding(nil), pending.Bindings[:i]...), pending.Bindings[i+1:]...)
			if err := n.updateState(pending); err != nil {
				return err
			}
		}
		if s != nil {
			n.stopServiceLocked(key, s)
		}
		return nil
	}
	return problem("UNKNOWN_SERVICE", "no service binding found")
}
func (n *Node) stopServiceLocked(key serviceKey, s *service) {
	close(s.done)
	delete(n.services, key)
	for session := range n.sessions {
		if session.service == s {
			session.close()
		}
	}
}
func (n *Node) cleanupClient(owner *ipcClient) {
	close(owner.done)
	n.mu.Lock()
	n.cancelPairLocked(owner)
	for key, s := range n.services {
		if s.owner == owner {
			n.stopServiceLocked(key, s)
		}
	}
	var sessions []*dataSession
	for s := range n.sessions {
		if s.owner == owner {
			sessions = append(sessions, s)
		}
	}
	n.mu.Unlock()
	for _, s := range sessions {
		n.finishSession(s)
	}
}
func (n *Node) ownedServiceLocked(owner *ipcClient, kind string, number uint32) (*service, error) {
	s := n.services[serviceKey{kind, number}]
	if s == nil || s.owner != owner {
		return nil, problem("UNKNOWN_SERVICE", "client does not own this active service")
	}
	return s, nil
}
func (n *Node) allow(owner *ipcClient, kind string, number uint32, id string, allowed bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	s, err := n.ownedServiceLocked(owner, kind, number)
	if err != nil {
		return err
	}
	if id != "*" && n.members.active[id].ID == "" {
		return problem("UNKNOWN_DEVICE", "authorization requires an active member or *")
	}
	if allowed {
		s.allowed[id] = true
	} else {
		delete(s.allowed, id)
		for session := range n.sessions {
			if session.service == s && !s.allowed["*"] && !s.allowed[session.peer] {
				session.close()
			}
		}
	}
	return nil
}
func (n *Node) acceptService(ctx context.Context, owner *ipcClient, kind string, number uint32) (*dataSession, error) {
	n.mu.Lock()
	s, err := n.ownedServiceLocked(owner, kind, number)
	n.mu.Unlock()
	if err != nil {
		return nil, err
	}
	for {
		select {
		case <-ctx.Done():
			return nil, problem("TIMEOUT", "no incoming session")
		case <-s.done:
			return nil, problem("UNKNOWN_SERVICE", "service stopped")
		case <-n.closed:
			return nil, net.ErrClosed
		case session := <-s.inbox:
			select {
			case <-session.done:
				continue
			default:
				return session, nil
			}
		}
	}
}

func (n *Node) receiveService(req peerRequest, id string, conn *peerConn) (peerReply, *dataSession, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if req.Network == "" || req.Network != n.state.Network ||
		n.members.active[id].ID == "" || n.members.active[n.id].ID == "" {
		return peerReply{}, nil, problem("AUTH_FAILED", "peer is not an active member of this network")
	}
	if err := n.observeLocked(id, req.Instance, req.Address); err != nil {
		return peerReply{}, nil, err
	}
	reply := n.statusLocked(false)
	if req.Op == "services" {
		for _, s := range n.services {
			reply.Services = append(reply.Services, serviceInfo{Type: s.binding.Type, Number: s.binding.Number})
		}
		sort.Slice(reply.Services, func(i, j int) bool {
			if reply.Services[i].Type != reply.Services[j].Type {
				return reply.Services[i].Type < reply.Services[j].Type
			}
			return reply.Services[i].Number < reply.Services[j].Number
		})
		return reply, nil, nil
	}
	if !validMode(req.Mode) {
		return peerReply{}, nil, problem("INVALID_ARGUMENT", "invalid data mode")
	}
	if req.Mode == "datagram" && !conn.supportsDatagrams() {
		return peerReply{}, nil, problem("DATAGRAM_UNSUPPORTED", "peer did not negotiate QUIC datagrams")
	}
	s := n.services[serviceKey{req.ServiceType, req.Number}]
	if s == nil {
		return peerReply{}, nil, problem("UNKNOWN_SERVICE", "service is not online")
	}
	if !s.allowed[id] && !s.allowed["*"] {
		return peerReply{}, nil, problem("ACCESS_DENIED", "service has not granted access to this member")
	}
	if len(s.inbox) == cap(s.inbox) {
		return peerReply{}, nil, problem("BUSY", "service has too many pending sessions")
	}
	session, err := n.makeSessionLocked(s.owner, id, req.Mode, conn, false)
	if err != nil {
		return peerReply{}, nil, err
	}
	session.service = s
	s.inbox <- session
	return reply, session, nil
}

func validMode(mode string) bool { return mode == "stream" || mode == "datagram" }

func (n *Node) makeSessionLocked(owner *ipcClient, id, mode string, conn *peerConn, outbound bool) (*dataSession, error) {
	if len(n.sessions) >= 256 {
		return nil, problem("BUSY", "too many active sessions")
	}
	token, err := randomID(24)
	if err != nil {
		return nil, err
	}
	s := &dataSession{peer: id, owner: owner, mode: mode, token: token, conn: conn, outbound: outbound, ready: make(chan struct{}), done: make(chan struct{})}
	n.sessions[s] = true
	n.attachments[token] = s
	s.timer = time.AfterFunc(15*time.Second, func() { n.finishSession(s) })
	return s, nil
}

func (n *Node) openService(ctx context.Context, owner *ipcClient, id, kind string, number uint32, mode, transport string) (*dataSession, error) {
	if !validLabel(kind, 64) || number == 0 || !validMode(mode) {
		return nil, problem("INVALID_ARGUMENT", "invalid service or data mode")
	}
	address, err := n.peerAddress(id)
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	req := n.requestLocked("open")
	req.ServiceType, req.Number, req.Mode = kind, number, mode
	n.mu.Unlock()
	conn, reply, _, err := n.requestPeerVia(ctx, address, id, req, transport)
	if err != nil {
		return nil, err
	}
	if mode == "datagram" && !conn.supportsDatagrams() {
		n.closePeer(conn)
		return nil, problem("DATAGRAM_UNSUPPORTED", "peer did not negotiate QUIC datagrams")
	}
	_ = conn.SetDeadline(time.Time{})
	n.mu.Lock()
	if n.members.active[id].ID == "" || n.members.active[n.id].ID == "" {
		err = problem("AUTH_FAILED", "membership changed while opening service")
	} else {
		err = n.observeLocked(id, reply.Instance, reply.Address)
	}
	var s *dataSession
	if err == nil {
		s, err = n.makeSessionLocked(owner, id, mode, conn, true)
	}
	n.mu.Unlock()
	if err != nil {
		n.closePeer(conn)
		return nil, err
	}
	close(s.ready)
	return s, nil
}
func (n *Node) queryServices(ctx context.Context, id string) ([]any, error) {
	address, err := n.peerAddress(id)
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	req := n.requestLocked("services")
	n.mu.Unlock()
	conn, reply, _, err := n.requestPeer(ctx, address, id, req)
	if err != nil {
		return nil, err
	}
	defer n.closePeer(conn)
	n.mu.Lock()
	err = n.observeLocked(id, reply.Instance, reply.Address)
	n.mu.Unlock()
	if err != nil {
		return nil, err
	}
	items := make([]any, 0, len(reply.Services))
	for _, s := range reply.Services {
		items = append(items, object{"type": s.Type, "number": s.Number})
	}
	return items, nil
}

func (n *Node) attach(owner *ipcClient, token string) (*dataSession, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	s := n.attachments[token]
	if s == nil || s.owner.clientOwner != owner.clientOwner {
		return nil, problem("INVALID_SESSION", "session token is invalid or expired")
	}
	if !s.timer.Stop() {
		return nil, problem("INVALID_SESSION", "session token has expired")
	}
	delete(n.attachments, token)
	return s, nil
}
func (n *Node) bridge(local net.Conn, session *dataSession) {
	defer n.finishSession(session)
	select {
	case <-session.ready:
	case <-session.done:
		return
	case <-n.closed:
		return
	}
	defer local.Close()
	if session.mode == "datagram" && session.conn.quic != nil {
		bridgeDatagrams(local, session)
		return
	}
	incoming, outgoing := make(chan error, 1), make(chan error, 1)
	rx := session.rx
	session.rx = nil
	go func() {
		if rx != nil {
			defer rx.Close()
		}
		incoming <- forwardReceive(local, session.conn, rx)
	}()
	// Transfer sole ownership to the relay. The other direction can
	// finish while this goroutine is still reading the mapping.
	slot := session.slot
	session.slot = nil
	go func() {
		if slot != nil {
			defer slot.Close()
		}
		limit := uint32(MaxData)
		if session.bulk {
			limit = bulk.Max
		}
		err := relayFrames(session.conn, local, limit, session.shared, slot)
		if session.conn.quic != nil {
			_ = session.conn.peerStream.Close()
		}
		outgoing <- err
	}()
	select {
	case <-incoming:
	case err := <-outgoing:
		if session.conn.quic != nil && errors.Is(err, io.EOF) {
			// A FIN lets the peer read the queued stream frames before the
			// QUIC connection is closed.
			timeout := time.NewTimer(2 * time.Second)
			defer timeout.Stop()
			select {
			case <-incoming:
			case <-session.done:
			case <-timeout.C:
			}
		}
	case <-session.done:
	}
}

func forwardFrames(dst io.Writer, src io.Reader) error {
	return relayFrames(dst, src, MaxData, false, nil)
}

// Only the local sending side may opt into larger frames. Keep one legacy
// frame in flight even when the declared local payload is much larger.
func relayFrames(dst io.Writer, src io.Reader, limit uint32, shared bool, slot *bulk.Slot) error {
	frame := make([]byte, 4+4096)
	for {
		if _, err := io.ReadFull(src, frame[:4]); err != nil {
			return err
		}
		n := binary.BigEndian.Uint32(frame[:4])
		if shared && n == bulk.Shared {
			if err := forwardShared(dst, src); err != nil {
				return err
			}
			continue
		}
		var mapped []byte
		if slot != nil && slot.Ring && n&bulk.RingFrame != 0 {
			n &^= bulk.RingFrame
			mapped = slot.Peek(n)
			if mapped == nil {
				return fmt.Errorf("invalid ring notification")
			}
		} else if slot != nil && !slot.Ring && n == bulk.SlotFrame {
			if _, err := io.ReadFull(src, frame[:4]); err != nil {
				return err
			}
			n = binary.BigEndian.Uint32(frame[:4])
			mapped = slot.Peek(n)
			if mapped == nil {
				return fmt.Errorf("invalid shared block")
			}
		}
		if n > limit {
			return fmt.Errorf("frame exceeds %d bytes", limit)
		}
		for {
			size := min(n, MaxData)
			if len(frame) < int(size)+4 {
				frame = make([]byte, 4+MaxData)
			}
			binary.BigEndian.PutUint32(frame, uint32(size))
			if mapped != nil {
				// Mutable peer memory must never back an in-flight TLS or QUIC write.
				copy(frame[4:4+size], mapped[:size])
				mapped = mapped[size:]
				if slot.Ring || len(mapped) == 0 {
					slot.Consume(size)
				}
			} else if _, err := io.ReadFull(src, frame[4:4+size]); err != nil {
				return err
			}
			if err := writeAll(dst, frame[:4+size]); err != nil {
				return err
			}
			n -= size
			if n == 0 {
				break
			}
		}
	}
}

func sessionInfo(s *dataSession) object {
	transport := "tcp"
	if s.conn.quic != nil {
		transport = "quic"
	}
	return object{"token": s.token, "peer": s.peer, "mode": s.mode, "transport": transport}
}
func getNumber(params object, key string) (uint32, error) {
	value, exists := params[key]
	if !exists {
		return 0, nil
	}
	number, ok := value.(uint64)
	if !ok || number > math.MaxUint32 {
		return 0, fmt.Errorf("invalid %s", key)
	}
	return uint32(number), nil
}
