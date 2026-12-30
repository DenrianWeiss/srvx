package srvx

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"

	"srvx/internal/bulk"
)

func TestReceiveWakeAndFence(t *testing.T) {
	view := make([]byte, bulk.SlotSize)
	producer := &bulk.Slot{Ring: true, View: view}
	reader := &bulk.Slot{Ring: true, View: view}
	var in, out bytes.Buffer
	// Leave room for a small frame after forcing one inline. It must not
	// overtake the inline frame by joining the outstanding shared batch.
	payload := bytes.Repeat([]byte{37}, MaxData-5)
	for range 16 {
		writeFrame(&in, payload)
	}
	writeFrame(&in, []byte("too large to fit!"))
	writeFrame(&in, []byte("x"))
	if err := forwardReceive(&out, &in, producer); err != io.EOF {
		t.Fatal(err)
	}
	var wake uint32
	if err := binary.Read(&out, binary.BigEndian, &wake); err != nil || wake != bulk.Wake {
		t.Fatal("missing wake")
	}
	left := reader.Claim()
	if left != bulk.Max-16 {
		t.Fatal("wrong batch", left)
	}
	for range 16 {
		n, e := reader.NextFrame(left)
		if e != nil || !bytes.Equal(reader.ReadSpan(int(n)), payload) {
			t.Fatal(n, e)
		}
		reader.Consume(n)
		left -= 4 + n
	}
	for _, want := range []string{"too large to fit!", "x"} {
		got, err := readFrame(&out, MaxData)
		if err != nil || string(got) != want {
			t.Fatal("inline order", err)
		}
	}
	if out.Len() != 0 {
		t.Fatal("extra wake")
	}
	// A partial frame must not become visible.
	in.Write([]byte{0, 0, 0, 2, 1})
	if err := forwardReceive(&out, &in, producer); err != io.ErrUnexpectedEOF || out.Len() != 0 || reader.Claim() != 0 {
		t.Fatal("partial publish", err)
	}
}
