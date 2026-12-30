package srvx

import (
	"bytes"
	"encoding/binary"
	"io"
	"srvx/internal/bulk"
	"testing"
)

func TestLocalBulk(t *testing.T) {
	var src, dst bytes.Buffer
	payload := bytes.Repeat([]byte("abcdefgh"), bulk.Max/8)
	for _, n := range []int{bulk.Max, MaxData + 3, 0, 4} {
		if err := writeFrame(&src, payload[:n]); err != nil {
			t.Fatal(err)
		}
	}
	if err := relayFrames(&dst, &src, bulk.Max, false, nil); err != io.EOF {
		t.Fatal(err)
	}
	for _, n := range []int{bulk.Max, MaxData + 3, 0, 4} {
		for start := 0; ; {
			block, err := readFrame(&dst, MaxData)
			end := min(start+MaxData, n)
			if err != nil || !bytes.Equal(block, payload[start:end]) {
				t.Fatalf("size %d offset %d: %v", n, start, err)
			}
			if end == n {
				break
			}
			start = end
		}
	}
	if dst.Len() != 0 {
		t.Fatal("trailing data")
	}
	for _, limit := range []uint32{MaxData, bulk.Max} {
		for _, n := range []uint32{limit + 1, bulk.Shared, bulk.SlotFrame} {
			err := relayFrames(&dst, bytes.NewReader(binary.BigEndian.AppendUint32(nil, n)), limit, false, nil)
			if err == nil || err == io.EOF || dst.Len() != 0 {
				t.Fatal("invalid size accepted", n)
			}
		}
	}
}

func TestRejectInvalidSlotFrame(t *testing.T) {
	slot := &bulk.Slot{View: make([]byte, bulk.SlotSize)}
	for _, size := range []uint32{1, 0, bulk.Max + 1} {
		if size != 1 {
			slot.Publish()
		}
		buf := binary.BigEndian.AppendUint32(nil, bulk.SlotFrame)
		buf = binary.BigEndian.AppendUint32(buf, size)
		var dst bytes.Buffer
		if err := relayFrames(&dst, bytes.NewReader(buf), bulk.Max, false, slot); err == nil || err == io.EOF || dst.Len() != 0 {
			t.Fatal("accepted invalid slot", size)
		}
	}
}

func TestRingRelayMixed(t *testing.T) {
	view := make([]byte, bulk.SlotSize)
	producer := &bulk.Slot{Ring: true, View: view}
	consumer := &bulk.Slot{Ring: true, View: view}
	var input, output bytes.Buffer
	var expected bytes.Buffer
	for _, n := range []int{5, MaxData + 11, 3} {
		data := bytes.Repeat([]byte{byte(n)}, n)
		copy(producer.Reserve(n), data)
		producer.Commit(n)
		input.Write(binary.BigEndian.AppendUint32(nil, bulk.RingFrame|uint32(n)))
		for len(data) > 0 {
			size := min(MaxData, len(data))
			writeFrame(&expected, data[:size])
			data = data[size:]
		}
		writeFrame(&input, []byte("inline"))
		writeFrame(&expected, []byte("inline"))
	}
	if err := relayFrames(&output, &input, bulk.Max, false, consumer); err != io.EOF || !bytes.Equal(output.Bytes(), expected.Bytes()) {
		t.Fatal("ring ordering", err)
	}
	for _, marker := range []uint32{bulk.RingFrame, bulk.RingFrame | 1, bulk.RingFrame | (bulk.Max + 1), bulk.SlotFrame} {
		input.Write(binary.BigEndian.AppendUint32(nil, marker))
		if err := relayFrames(io.Discard, &input, bulk.Max, false, consumer); err == nil || err == io.EOF {
			t.Fatal("invalid descriptor", marker)
		}
	}
}
