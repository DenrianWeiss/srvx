package srvx

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"
	"unicode"
)

// One interactive pairing window per node. Its local control socket owns it.
type pairSession struct {
	owner                        *ipcClient
	automatic                    bool
	until                        time.Time
	state, name, id, code, token string
	conn                         *peerConn
	confirm                      chan struct{}
}
type pairInfo struct {
	Name, Instance, Address string
	Grouped                 bool
}
type pairFile struct{ Address, Member, Token string }

func (n *Node) cancelPairLocked(owner *ipcClient) {
	if p := n.pair; p != nil && p.owner == owner {
		if p.conn != nil {
			p.conn.Close()
		}
		n.pair = nil
	}
}
func (n *Node) expirePairLocked() {
	if p := n.pair; p != nil && time.Now().After(p.until) {
		n.cancelPairLocked(p.owner)
	}
}

const pairPort = 47839

func manualAddress(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	a, err := netip.ParseAddrPort(raw)
	if err != nil {
		ip, e := netip.ParseAddr(raw)
		if e != nil {
			return "", problem("INVALID_ADDRESS", "enter one IP or IP:port")
		}
		a = netip.AddrPortFrom(ip, pairPort)
	}
	ip := a.Addr().Unmap()
	if a.Port() == 0 || ip.IsUnspecified() || ip.IsMulticast() || ip.String() == "255.255.255.255" || !pairAddress(a.String()) {
		return "", problem("INVALID_ADDRESS", "expected a unicast IP with a valid port")
	}
	return a.String(), nil
}

// Show the address used by this listener, including alternate local networks.
func (n *Node) invitationAddressesLocked() string {
	result := []string{n.address}
	if len(n.listeners) < 2 || n.cfg.Advertise != "" {
		return n.address
	}
	listen, ok := n.listeners[1].Addr().(*net.TCPAddr)
	if !ok || !listen.IP.IsUnspecified() {
		return n.address
	}
	interfaces, _ := net.Interfaces()
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			ip, _, _ := net.ParseCIDR(a.String())
			if ip.To4() == nil || !ip.IsPrivate() {
				continue
			}
			value := net.JoinHostPort(ip.String(), fmt.Sprint(listen.Port))
			if value != n.address && len(result) < 4 {
				result = append(result, value)
			}
		}
	}
	return strings.Join(result, "   ")
}

func pairAddress(addr string) bool {
	a, err := netip.ParseAddrPort(addr)
	return err == nil && a.Port() != 0 && (a.Addr().IsPrivate() || a.Addr().IsLoopback() || a.Addr().IsLinkLocalUnicast() || a.Addr().IsGlobalUnicast()) && !a.Addr().IsUnspecified()
}
func pairName(name string) bool {
	return validLabel(name, 128) && strings.IndexFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) < 0
}
func (n *Node) pairRPC(ctx context.Context, o *ipcClient, method string, args object) (any, error) {
	if method == "pair.nearby" {
		return n.nearby(ctx), nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.expirePairLocked()
	p := n.pair
	switch method {
	case "pair.listen", "pair.connect":
		if p != nil && !(p.owner == o && p.automatic && p.state == "waiting") {
			return nil, problem("BUSY", "another pairing is active")
		}
		p = &pairSession{owner: o, until: time.Now().Add(2 * time.Minute), state: "waiting", confirm: make(chan struct{})}
		if method == "pair.listen" {
			if n.state.Network != "" && n.members.active[n.id].ID == "" {
				return nil, problem("NOT_A_MEMBER", "not an active member")
			}
			var file string
			p.automatic = stringField(args, "mode") == "auto"
			if p.automatic {
				p.until = time.Now().Add(20 * time.Second)
			}
			if stringField(args, "mode") == "file" {
				token, err := randomID(24)
				if err != nil {
					return nil, err
				}
				p.token = token
				p.until = time.Now().Add(10 * time.Minute)
				b, _ := json.Marshal(pairFile{n.address, n.id, token})
				file = string(b)
			}
			n.pair = p
			return object{"file": file, "address": n.address, "addresses": n.invitationAddressesLocked()}, nil
		}
		if n.state.Network != "" && (n.members.active[n.id].ID == "" || stringField(args, "file") != "") {
			return nil, problem("ALREADY_JOINED", "cannot merge groups")
		}
		if raw, manual := args["manual"]; manual {
			text, _ := raw.(string)
			address, err := manualAddress(text)
			if err != nil || len(args) != 1 {
				return nil, problem("INVALID_ADDRESS", "expected a single IP or IP:port")
			}
			p.state = "connecting"
			n.pair = p
			go n.connectPair(p, pairFile{Address: address})
			return nil, nil
		}
		in := pairFile{Address: stringField(args, "address"), Member: stringField(args, "id")}
		if data := stringField(args, "file"); data != "" {
			if len(data) > 4096 || json.Unmarshal([]byte(data), &in) != nil || !validID(in.Token, 24) {
				return nil, problem("INVITE_INVALID", "invalid pairing file")
			}
		}
		if !pairAddress(in.Address) || !validID(in.Member, 32) {
			return nil, problem("INVITE_INVALID", "invalid target")
		}
		p.state = "connecting"
		n.pair = p
		go n.connectPair(p, in)
		return nil, nil
	}
	if p == nil || p.owner != o {
		return nil, problem("EXPIRED", "pairing window closed")
	}
	if p.automatic && p.state == "waiting" {
		p.until = time.Now().Add(20 * time.Second)
	}
	switch method {
	case "pair.cancel":
		n.cancelPairLocked(o)
		return nil, nil
	case "pair.confirm":
		if p.state != "verify" || p.code != stringField(args, "code") {
			return nil, problem("INVALID_ARGUMENT", "confirmation out of date")
		}
		p.state = "confirmed"
		close(p.confirm)
	}
	return object{"state": p.state, "id": p.id, "name": p.name, "code": p.code, "seconds": uint64(max(0, time.Until(p.until)/time.Second))}, nil
}

// Provisional TLS is confined to pairing messages. No service or membership
// operation uses it until the users have verified this exact connection.
func (n *Node) pairDial(ctx context.Context, addr, expected string) (*peerConn, string, error) {
	raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, "", err
	}
	c := &peerConn{raw: raw}
	if !n.track(c) {
		raw.Close()
		return nil, "", net.ErrClosed
	}
	config := n.clientTLS(tcpALPN, expected)
	if expected == "" {
		config.VerifyConnection = n.serverTLS(tcpALPN).VerifyConnection
	}
	secure := tls.Client(raw, config)
	c.peerStream = secure
	deadline, _ := ctx.Deadline()
	raw.SetDeadline(deadline)
	if err = secure.HandshakeContext(ctx); err != nil {
		n.closePeer(c)
		return nil, "", err
	}
	return c, digest(secure.ConnectionState().PeerCertificates[0].PublicKey.(ed25519.PublicKey)), nil
}
func (n *Node) nearby(ctx context.Context) []any {
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	n.mu.Lock()
	grouped := n.state.Network != ""
	var addresses []string
	for a, t := range n.candidates {
		if time.Since(t) < 2*time.Minute && pairAddress(a) && a != n.address {
			addresses = append(addresses, a)
			if len(addresses) == 32 {
				break
			}
		}
	}
	n.mu.Unlock()
	results := make(chan object, len(addresses))
	for _, addr := range addresses {
		go func() {
			var result object
			defer func() { results <- result }()
			c, id, err := n.pairDial(ctx, addr, "")
			if err != nil {
				return
			}
			defer n.closePeer(c)
			var info pairInfo
			if writeJSON(c, peerRequest{Op: "pair.info"}) == nil && readJSON(c, &info) == nil && pairName(info.Name) && !(grouped && info.Grouped) {
				result = object{"name": info.Name, "id": id, "address": addr}
			}
		}()
	}
	list := []any{}
	seen := map[any]bool{}
	for range addresses {
		if r := <-results; r != nil && !seen[r["id"]] {
			seen[r["id"]] = true
			list = append(list, r)
		}
	}
	return list
}

func (n *Node) verifyPair(p *pairSession, c *peerConn, id, name string) bool {
	state := c.peerStream.(*tls.Conn).ConnectionState()
	binding := n.id + id
	if n.id > id {
		binding = id + n.id
	}
	key, err := state.ExportKeyingMaterial("EXPORTER-srvx-device-pair-v1", []byte(binding), 8)
	if err != nil {
		return false
	}
	n.mu.Lock()
	if n.pair != p || time.Now().After(p.until) {
		n.mu.Unlock()
		return false
	}
	p.id = id
	p.name = name
	p.state = "verify"
	p.conn = c
	p.code = fmt.Sprintf("%06d", binary.BigEndian.Uint64(key)%1000000)
	until := p.until
	n.mu.Unlock()
	c.SetDeadline(until)
	// Read concurrently so closing either dialog also ends the other side.
	remote := make(chan bool, 1)
	go func() { var response string; remote <- (readJSON(c, &response) == nil && response == "confirmed") }()
	localOK, remoteOK := false, false
	timer := time.NewTimer(time.Until(until))
	defer timer.Stop()
	local := p.confirm
	for !localOK || !remoteOK {
		select {
		case <-local:
			if writeJSON(c, "confirmed") != nil {
				return false
			}
			localOK = true
			local = nil
		case remoteOK = <-remote:
			if !remoteOK {
				return false
			}
		case <-timer.C:
			return false
		case <-p.owner.done:
			return false
		case <-n.closed:
			return false
		}
	}
	return true
}
func (n *Node) finishPair(p *pairSession, ok bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.pair != p {
		return
	}
	p.state = "failed"
	if ok {
		p.state = "done"
	}
	p.conn = nil
	p.until = time.Now().Add(time.Minute)
}

func (n *Node) acceptPair(c *peerConn, key ed25519.PublicKey, r peerRequest) {
	if c.quic != nil {
		return
	}
	id := digest(key)
	n.mu.Lock()
	n.expirePairLocked()
	p := n.pair
	if p == nil || p.state != "waiting" || p.token != r.Token || n.members.active[id].ID != "" {
		n.mu.Unlock()
		return
	}
	info := pairInfo{n.cfg.Name, n.instance, n.address, n.state.Network != ""}
	if r.Op == "pair.offer" && (info.Grouped || p.token != "") {
		n.mu.Unlock()
		return
	}
	if r.Op == "pair.info" {
		n.mu.Unlock()
		writeJSON(c, info)
		return
	}
	if !pairName(r.Name) || !validID(r.Instance, 16) || !pairAddress(r.Address) {
		n.mu.Unlock()
		return
	}
	if p.automatic {
		p.until = time.Now().Add(2 * time.Minute)
	}
	p.state = "connecting"
	p.conn = c
	n.mu.Unlock()
	ok := false
	defer func() { n.finishPair(p, ok) }()
	if writeJSON(c, info) != nil || !n.verifyPair(p, c, id, r.Name) {
		return
	}
	if r.Op == "pair.offer" {
		ok = n.receiveGroup(c, id, r.Instance, r.Address)
	} else {
		ok = n.sendGroup(p, c, r, id, key)
	}
}

// The existing group admits the new device regardless of who clicked first.
func (n *Node) sendGroup(p *pairSession, c *peerConn, r peerRequest, id string, key ed25519.PublicKey) bool {
	n.mu.Lock()
	if n.pair != p || time.Now().After(p.until) || n.members.active[id].ID != "" {
		n.mu.Unlock()
		return false
	}
	if n.state.Network == "" {
		if _, err := n.createNetworkLocked(); err != nil {
			n.mu.Unlock()
			return false
		}
	}
	if n.members.active[n.id].ID == "" {
		n.mu.Unlock()
		return false
	}
	reply, err := n.admitLocked(r, id, key)
	n.mu.Unlock()
	if err != nil || writeJSON(c, reply) != nil {
		return false
	}
	var ack string
	return readJSON(c, &ack) == nil && ack == "joined"
}
func (n *Node) connectPair(p *pairSession, in pairFile) {
	ok := false
	defer func() { n.finishPair(p, ok) }()
	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
	defer cancel()
	if in.Member == "" {
		// Resolve just the entered endpoint and pin its identity for pair.begin.
		probe, id, err := n.pairDial(ctx, in.Address, "")
		if err != nil {
			return
		}
		var info pairInfo
		valid := writeJSON(probe, peerRequest{Op: "pair.info"}) == nil && readJSON(probe, &info) == nil && pairName(info.Name)
		n.closePeer(probe)
		if !valid {
			return
		}
		in.Member = id
	}
	c, id, err := n.pairDial(ctx, in.Address, in.Member)
	if err != nil {
		return
	}
	defer n.closePeer(c)
	n.mu.Lock()
	if n.pair != p {
		n.mu.Unlock()
		return
	}
	p.conn = c
	op := "pair.begin"
	if n.state.Network != "" {
		op = "pair.offer"
	}
	req := peerRequest{Op: op, Instance: n.instance, Address: n.address, Name: n.cfg.Name, Token: in.Token}
	n.mu.Unlock()
	var info pairInfo
	if writeJSON(c, req) != nil || readJSON(c, &info) != nil || !pairName(info.Name) || !n.verifyPair(p, c, id, info.Name) {
		return
	}
	if op == "pair.offer" {
		if !validID(info.Instance, 16) || info.Grouped {
			return
		}
		key := c.peerStream.(*tls.Conn).ConnectionState().PeerCertificates[0].PublicKey.(ed25519.PublicKey)
		ok = n.sendGroup(p, c, peerRequest{Instance: info.Instance, Address: in.Address, Name: info.Name}, id, key)
	} else {
		ok = n.receiveGroup(c, id, info.Instance, in.Address)
	}
}

func (n *Node) receiveGroup(c *peerConn, id, instance, address string) bool {
	var reply peerReply
	if readJSON(c, &reply) != nil || reply.Instance != instance || !validID(reply.Network, 16) {
		return false
	}
	if n.applyJoin(invite{Address: address, Member: id, Network: reply.Network}, reply) != nil {
		return false
	}
	return writeJSON(c, "joined") == nil
}
