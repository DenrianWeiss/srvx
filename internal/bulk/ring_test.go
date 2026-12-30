package bulk

import (
	"bytes"
	"sync/atomic"
	"testing"
)

func TestRingWrap(t *testing.T) {
	// Exercise both the physical end and uint32 rollover without writing 4 GiB.
	view := make([]byte, SlotSize)
	const start = ^uint32(0) - 2
	producer := &Slot{Ring: true, View: view, cursor: start}
	consumer := &Slot{Ring: true, View: view, cursor: start}
	atomic.StoreUint32(producer.flag(), start)
	atomic.StoreUint32(producer.tail(), start)
	for _, size := range []int{3, 7, Max - 10} {
		dst := producer.Reserve(Max)
		if len(dst) < size {
			t.Fatal(len(dst), size)
		}
		for i := range dst[:size] {
			dst[i] = byte(size)
		}
		producer.Commit(size)
	}
	if len(producer.Reserve(1)) != 0 {
		t.Fatal("overwrote unread data")
	}
	if consumer.Peek(4) != nil {
		t.Fatal("accepted cross-boundary descriptor")
	}
	for _, size := range []int{3, 7, Max - 10} {
		src := consumer.Peek(uint32(size))
		if !bytes.Equal(src, bytes.Repeat([]byte{byte(size)}, size)) {
			t.Fatal("damaged ring data")
		}
		consumer.Consume(uint32(size))
	}
	if consumer.Peek(1) != nil || len(producer.Reserve(Max)) != 3 {
		t.Fatal("cursor mismatch")
	}
	atomic.StoreUint32(producer.flag(), consumer.cursor+Max+1)
	if consumer.Peek(1) != nil {
		t.Fatal("accepted impossible producer position")
	}
	atomic.StoreUint32(producer.tail(), producer.cursor+1)
	if producer.Reserve(1) != nil {
		t.Fatal("accepted impossible consumer position")
	}
}

func TestReceiveCounterWrap(t *testing.T) {
	for _, start := range []uint32{^uint32(0) - 1, ^uint32(0) - 5} {
		view := make([]byte, SlotSize)
		w := &Slot{Ring: true, View: view, cursor: start}
		r := &Slot{Ring: true, View: view, cursor: start}
		atomic.StoreUint32(w.tail(), start)
		ok, wake, err := w.Receive(bytes.NewReader([]byte("12345")), []byte{0, 0, 0, 5}, 5)
		if !ok || !wake || err != nil {
			t.Fatal(err)
		}
		n, err := r.NextFrame(r.Claim())
		if err != nil || n != 5 {
			t.Fatal(n, err)
		}
		var got []byte
		for n != 0 {
			span := r.ReadSpan(int(n))
			got = append(got, span...)
			r.Consume(uint32(len(span)))
			n -= uint32(len(span))
		}
		if string(got) != "12345" || r.cursor != w.cursor {
			t.Fatal("wrap", got)
		}
	}
}
