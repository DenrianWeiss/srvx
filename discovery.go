package srvx

import (
	"encoding/binary"
	"net"
	"strconv"
	"strings"
	"time"
)

const serviceDNS = "_srvx._tcp.local."

func (n *Node) discoveryLoop() {
	host, portText, err := net.SplitHostPort(n.address)
	if err != nil {
		return
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil || port == 0 || net.ParseIP(host).IsLoopback() {
		return
	}
	// The announcement ID is ephemeral. Only an authenticated connection
	// identifies a member. Do not publish device keys or service names.
	label := "srvx-" + n.instance[:16]
	if n.systemDiscovery(label, uint16(port)) {
		return
	}
	n.multicastDiscovery(label, uint16(port), net.ParseIP(host).To4())
}

func (n *Node) candidate(addr string) {
	if addr == n.address || !validAddress(addr) {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	now := time.Now()
	for a, seen := range n.candidates {
		if now.Sub(seen) > time.Minute {
			delete(n.candidates, a)
		}
	}
	if _, ok := n.candidates[addr]; ok || len(n.candidates) < 512 {
		n.candidates[addr] = now
	}
}

// The fallback speaks only the DNS-SD subset used to advertise a TCP listener
// on an IPv4 LAN. No packet received here can change the membership table.
func dnsName(b []byte, name string) []byte {
	for _, part := range strings.Split(strings.TrimSuffix(name, "."), ".") {
		b = append(b, byte(len(part)))
		b = append(b, part...)
	}
	return append(b, 0)
}

func discoveryTXT(quic bool) []byte {
	txt := []byte("\x03v=1")
	if quic {
		txt = append(txt, "\x06quic=1"...)
	}
	return txt
}

func discoveryPacket(label string, port uint16, ip net.IP, ttl uint32, quic bool) []byte {
	b := make([]byte, 12)
	b[2] = 0x84
	b[7] = 4
	rr := func(name string, kind, class uint16, value []byte) {
		b = dnsName(b, name)
		b = binary.BigEndian.AppendUint16(b, kind)
		b = binary.BigEndian.AppendUint16(b, class)
		b = binary.BigEndian.AppendUint32(b, ttl)
		b = binary.BigEndian.AppendUint16(b, uint16(len(value)))
		b = append(b, value...)
	}
	instance, host := label+"."+serviceDNS, label+".local."
	rr(serviceDNS, 12, 1, dnsName(nil, instance))
	rr(instance, 33, 0x8001, dnsName(binary.BigEndian.AppendUint16(make([]byte, 4), port), host))
	rr(instance, 16, 0x8001, discoveryTXT(quic))
	rr(host, 1, 0x8001, ip.To4())
	return b
}

// DNS compression pointers may only refer backwards. Bound both indirection
// and expanded name length, including when decoding untrusted LAN traffic.
func readName(b []byte, pos int) (string, int, bool) {
	var name strings.Builder
	next := -1
	for i := 0; i < 128 && pos < len(b); i++ {
		size := int(b[pos])
		pos++
		switch {
		case size == 0:
			if next < 0 {
				next = pos
			}
			return strings.ToLower(name.String()), next, true
		case size&0xc0 == 0xc0 && pos < len(b):
			dest := (size&63)<<8 | int(b[pos])
			if dest >= pos-1 {
				return "", 0, false
			}
			if next < 0 {
				next = pos + 1
			}
			pos = dest
		case size > 63 || pos+size > len(b) || name.Len()+size+1 > 254:
			return "", 0, false
		default:
			name.Write(b[pos : pos+size])
			name.WriteByte('.')
			pos += size
		}
	}
	return "", 0, false
}

func parseDiscovery(b []byte, self string) (query bool, addrs []string) {
	if len(b) < 12 || b[2]&0x78 != 0 || b[3]&15 != 0 {
		return false, nil
	}
	u16 := binary.BigEndian.Uint16
	p := 12
	for i := 0; i < int(u16(b[4:])); i++ {
		name, end, ok := readName(b, p)
		if !ok || end+4 > len(b) {
			return false, nil
		}
		typ := u16(b[end:])
		if b[2]&128 == 0 && name == serviceDNS && (typ == 12 || typ == 255) {
			query = true
		}
		p = end + 4
	}
	if b[2]&128 == 0 {
		return query, nil
	}
	addresses := make(map[string]net.IP)
	type endpoint struct {
		name string
		port uint16
	}
	var endpoints []endpoint
	records := int(u16(b[6:])) + int(u16(b[8:])) + int(u16(b[10:]))
	for i := 0; i < records; i++ {
		name, end, ok := readName(b, p)
		if !ok || end+10 > len(b) {
			return false, nil
		}
		data := end + 10
		p = data + int(u16(b[end+8:]))
		if p > len(b) {
			return false, nil
		}
		if u16(b[end+2:])&0x7fff != 1 || binary.BigEndian.Uint32(b[end+4:]) == 0 {
			continue
		}
		switch u16(b[end:]) {
		case 1:
			if p-data == 4 {
				addresses[name] = net.IP(b[data:p])
			}
		case 33:
			if !strings.HasSuffix(name, "."+serviceDNS) || name == self+"."+serviceDNS || p-data < 7 {
				continue
			}
			host, after, ok := readName(b, data+6)
			if !ok || after != p {
				continue
			}
			port := u16(b[data+4:])
			if port != 0 {
				endpoints = append(endpoints, endpoint{host, port})
			}
		}
	}
	for _, ep := range endpoints {
		if ip := addresses[ep.name]; ip != nil && !ip.IsUnspecified() && !ip.IsMulticast() && !ip.IsLoopback() {
			addrs = append(addrs, net.JoinHostPort(ip.String(), strconv.Itoa(int(ep.port))))
		}
	}
	return false, addrs
}

func (n *Node) multicastDiscovery(label string, port uint16, ip net.IP) {
	if ip == nil {
		return
	}
	group := &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}
	conn, err := net.ListenMulticastUDP("udp4", nil, group)
	if err != nil {
		return
	}
	defer conn.Close()
	configureMulticast(conn, ip)
	query := make([]byte, 12)
	query[5] = 1
	query = append(dnsName(query, serviceDNS), 0, 12, 0, 1)
	n.mu.Lock()
	quic := n.quicListener != nil
	n.mu.Unlock()
	announcement := discoveryPacket(label, port, ip, 60, quic)
	buf := make([]byte, 9000)
	var next, lastAnswer time.Time
	for {
		select {
		case <-n.closed:
			conn.WriteToUDP(discoveryPacket(label, port, ip, 0, quic), group)
			return
		default:
		}
		now := time.Now()
		if !now.Before(next) {
			conn.WriteToUDP(announcement, group)
			conn.WriteToUDP(query, group)
			next = now.Add(15 * time.Second)
		}
		conn.SetReadDeadline(now.Add(time.Second))
		size, _, err := conn.ReadFromUDP(buf)
		if e, ok := err.(net.Error); ok && e.Timeout() {
			continue
		}
		if err != nil {
			return
		}
		asked, addrs := parseDiscovery(buf[:size], label)
		if asked && time.Since(lastAnswer) > time.Second {
			conn.WriteToUDP(announcement, group)
			lastAnswer = time.Now()
		}
		for _, a := range addrs {
			n.candidate(a)
		}
	}
}
