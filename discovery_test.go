package srvx

import (
	"bytes"
	"encoding/binary"
	"net"
	"testing"
)

func TestDiscoveryPacket(t *testing.T) {
	ip := net.IPv4(192, 0, 2, 8)
	packet := discoveryPacket("srvx-abc", 54321, ip, 60, true)
	if !bytes.Contains(packet, []byte("\x06quic=1")) || bytes.Contains(discoveryPacket("srvx-abc", 54321, ip, 60, false), []byte("quic=1")) {
		t.Fatal("QUIC announcement does not match active transport")
	}
	query, addresses := parseDiscovery(packet, "srvx-other")
	if query || len(addresses) != 1 || addresses[0] != "192.0.2.8:54321" {
		t.Fatalf("unexpected discovery: %t %v", query, addresses)
	}
	for size := 0; size < len(packet); size++ {
		if _, a := parseDiscovery(packet[:size], "srvx-other"); len(a) != 0 {
			t.Fatalf("accepted truncated packet at %d", size)
		}
	}
	if _, a := parseDiscovery(packet, "srvx-abc"); len(a) != 0 {
		t.Fatal("discovered own listener")
	}
	if _, a := parseDiscovery(discoveryPacket("srvx-abc", 54321, ip, 0, false), "other"); len(a) != 0 {
		t.Fatal("accepted goodbye as fresh advertisement")
	}
	question := make([]byte, 12)
	binary.BigEndian.PutUint16(question[4:], 1)
	question = append(dnsName(question, serviceDNS), 0, 12, 0, 1)
	if ask, _ := parseDiscovery(question, "self"); !ask {
		t.Fatal("did not recognize PTR question")
	}
}
func TestDiscoveryCompressedNames(t *testing.T) {
	b := dnsName(nil, serviceDNS)
	at := len(b)
	b = append(b, 3, 'a', 'b', 'c', 0xc0, 0)
	if name, next, ok := readName(b, at); !ok || next != len(b) || name != "abc."+serviceDNS {
		t.Fatalf("name=%s next=%d ok=%t", name, next, ok)
	}
	if _, _, ok := readName([]byte{0xc0, 0}, 0); ok {
		t.Fatal("accepted pointer loop")
	}
}
