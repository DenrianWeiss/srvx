package srvx

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

func datagramPacket(id uint64, index, count int, data []byte) []byte {
	b := binary.BigEndian.AppendUint64(nil, id)
	b = binary.BigEndian.AppendUint16(b, uint16(index))
	b = binary.BigEndian.AppendUint16(b, uint16(count))
	return append(b, data...)
}

func TestDatagramReassembly(t *testing.T) {
	now := time.Now()
	r := make(datagramReceiver)
	frame := make([]byte, MaxData)
	for i := range frame {
		frame[i] = byte(i % 251)
	}
	for index := maxFragments - 1; index >= 0; index-- {
		packet := datagramPacket(0, index, maxFragments, frame[index*datagramFragment:min(len(frame), (index+1)*datagramFragment)])
		got, complete := r.add(packet, now)
		if index > 0 && complete {
			t.Fatal("delivered an incomplete datagram")
		}
		if index == 0 && (!complete || !bytes.Equal(got, frame)) {
			t.Fatalf("reassembled datagram: %d bytes, complete %v", len(got), complete)
		}
	}
	if got, complete := r.add(datagramPacket(1, 0, 1, nil), now); !complete || len(got) != 0 {
		t.Fatalf("empty datagram: %v, complete %v", got, complete)
	}
}

func TestDatagramReassemblyBounds(t *testing.T) {
	now := time.Now()
	r := make(datagramReceiver)
	data := make([]byte, datagramFragment)
	if _, complete := r.add(datagramPacket(0, maxFragments-1, maxFragments, data), now); complete || len(r) != 0 {
		t.Fatal("oversized datagram fragment was retained")
	}
	for id := uint64(0); id <= maxReassemblies; id++ {
		if _, complete := r.add(datagramPacket(id, 0, 2, data), now); complete {
			t.Fatal("delivered a datagram with a missing fragment")
		}
	}
	if len(r) != maxReassemblies {
		t.Fatalf("kept %d partially received datagrams", len(r))
	}
	want := []byte("another message")
	if got, complete := r.add(datagramPacket(maxReassemblies+1, 0, 1, want), now); !complete || !bytes.Equal(want, got) {
		t.Fatalf("an incomplete message delayed delivery: %q, complete %v", got, complete)
	}
	if next := r.expire(now.Add(reassemblyTime)); !next.IsZero() || len(r) != 0 {
		t.Fatalf("expired fragments retained: %d, next time %v", len(r), next)
	}
	if _, complete := r.add(datagramPacket(0, 1, 2, []byte{1}), now.Add(reassemblyTime)); complete {
		t.Fatal("delivered an expired datagram")
	}
}
