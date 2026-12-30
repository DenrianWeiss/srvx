package srvx

import (
	"bytes"
	"encoding/hex"
	"io"
	"reflect"
	"srvx/internal/msgwire"
	"testing"
	"testing/iotest"
)

// The four rpc.md examples encoded independently with Python msgpack 1.1.2.
// Feed adjacent objects one byte at a time to exercise stream framing.
func TestMessagePackCompatibility(t *testing.T) {
	const wire = "940029b0736572766963652e72656769737465729182a474797065a472696f78a8696e7374616e6365ab776f726b73706163652d61" +
		"940129c082a474797065a472696f78a66e756d62657201" +
		"94002ab0736572766963652e72656769737465729183a474797065a472696f78a8696e7374616e6365ab776f726b73706163652d62a66e756d62657201" +
		"94012a81a4636f6465b7534552564943455f4e554d4245525f434f4e464c494354c0"
	data, err := hex.DecodeString(wire)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{
		{uint64(0), uint64(41), "service.register", []any{object{"type": "riox", "instance": "workspace-a"}}},
		{uint64(1), uint64(41), nil, object{"type": "riox", "number": uint64(1)}},
		{uint64(0), uint64(42), "service.register", []any{object{"type": "riox", "instance": "workspace-b", "number": uint64(1)}}},
		{uint64(1), uint64(42), object{"code": "SERVICE_NUMBER_CONFLICT"}, nil},
	}
	r := iotest.OneByteReader(bytes.NewReader(data))
	for i, expected := range want {
		got, err := msgwire.Read(r, maxControl)
		if err != nil || !reflect.DeepEqual(got, expected) {
			t.Fatalf("message %d: got %#v, err %v", i, got, err)
		}
	}
	if _, err := r.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("expected EOF after last object, got %v", err)
	}
}

func TestForwardAdjacentFrames(t *testing.T) {
	var src, dst bytes.Buffer
	for _, n := range []int{0, 4, MaxData, 1, 64000} {
		if e := writeFrame(&src, bytes.Repeat([]byte{byte(n)}, n)); e != nil {
			t.Fatal(e)
		}
	}
	if e := forwardFrames(&dst, iotest.OneByteReader(bytes.NewReader(src.Bytes()))); e != io.EOF || !bytes.Equal(dst.Bytes(), src.Bytes()) {
		t.Fatal("changed stream", e)
	}
	for _, bad := range [][]byte{{0, 1, 0, 1}, {0, 0, 0, 3, 1}, {1, 0}} {
		dst.Reset()
		if err := forwardFrames(&dst, bytes.NewReader(bad)); err == nil || dst.Len() != 0 {
			t.Fatal("invalid frame forwarded")
		}
	}
}
