// Package msgwire implements the bounded MessagePack subset shared by srvxd and Go clients.
package msgwire

import (
	"encoding/binary"
	"fmt"
	"io"
)

type object = map[string]any

func Read(r io.Reader, limit int) (any, error) { return (&mpReader{r: r, left: limit}).value(0) }

type mpReader struct {
	r    io.Reader
	left int
}

func (d *mpReader) take(n int) ([]byte, error) {
	if n < 0 || n > d.left {
		return nil, fmt.Errorf("MessagePack exceeds limit")
	}
	d.left -= n
	b := make([]byte, n)
	_, err := io.ReadFull(d.r, b)
	return b, err
}
func (d *mpReader) length(n int) (uint64, error) {
	b, err := d.take(n)
	if err != nil {
		return 0, err
	}
	var length uint64
	for _, v := range b {
		length = length<<8 | uint64(v)
	}
	return length, nil
}
func (d *mpReader) value(depth int) (any, error) {
	if depth > 16 {
		return nil, fmt.Errorf("MessagePack nesting exceeds limit")
	}
	marker, err := d.length(1)
	if err != nil {
		return nil, err
	}
	switch {
	case marker < 0x80:
		return marker, nil
	case marker >= 0xa0 && marker < 0xc0:
		return d.string(int(marker & 31))
	case marker >= 0x90 && marker < 0xa0:
		return d.array(int(marker&15), depth)
	case marker >= 0x80 && marker < 0x90:
		return d.mapValue(int(marker&15), depth)
	}
	switch marker {
	case 0xc0:
		return nil, nil
	case 0xc2, 0xc3:
		return marker == 0xc3, nil
	case 0xcc, 0xcd, 0xce, 0xcf:
		return d.length(1 << (marker - 0xcc))
	case 0xd9, 0xda, 0xdb:
		n, err := d.length(1 << (marker - 0xd9))
		if err != nil {
			return nil, err
		}
		return d.string(int(n))
	case 0xdc, 0xdd, 0xde, 0xdf:
		n, err := d.length(2 << (marker & 1))
		if err != nil {
			return nil, err
		}
		if marker < 0xde {
			return d.array(int(n), depth)
		}
		return d.mapValue(int(n), depth)
	default:
		return nil, fmt.Errorf("unsupported MessagePack marker %#x", marker)
	}
}
func (d *mpReader) string(size int) (string, error) {
	b, err := d.take(size)
	return string(b), err
}
func (d *mpReader) array(size, depth int) ([]any, error) {
	if size > 8192 || size > d.left {
		return nil, fmt.Errorf("invalid MessagePack array size")
	}
	a := make([]any, size)
	for i := range a {
		item, err := d.value(depth + 1)
		if err != nil {
			return nil, err
		}
		a[i] = item
	}
	return a, nil
}
func (d *mpReader) mapValue(size, depth int) (object, error) {
	if size > 8192 || size > d.left/2 {
		return nil, fmt.Errorf("invalid MessagePack map size")
	}
	m := make(object, size)
	for i := 0; i < size; i++ {
		key, err := d.value(depth + 1)
		if err != nil {
			return nil, err
		}
		k, ok := key.(string)
		if !ok {
			return nil, fmt.Errorf("MessagePack map key must be a string")
		}
		if _, exists := m[k]; exists {
			return nil, fmt.Errorf("duplicate MessagePack key")
		}
		m[k], err = d.value(depth + 1)
		if err != nil {
			return nil, err
		}
	}
	return m, nil
}
func Append(dst []byte, v any) []byte {
	switch x := v.(type) {
	case nil:
		return append(dst, 0xc0)
	case bool:
		if x {
			return append(dst, 0xc3)
		}
		return append(dst, 0xc2)
	case uint64:
		return binary.BigEndian.AppendUint64(append(dst, 0xcf), x)
	case uint32:
		return binary.BigEndian.AppendUint32(append(dst, 0xce), x)
	case int:
		return Append(dst, uint64(x))
	case string:
		if len(x) < 32 {
			return append(append(dst, byte(0xa0+len(x))), x...)
		}
		return append(binary.BigEndian.AppendUint32(append(dst, 0xdb), uint32(len(x))), x...)
	case []any:
		if len(x) < 16 {
			dst = append(dst, byte(0x90+len(x)))
		} else {
			dst = binary.BigEndian.AppendUint32(append(dst, 0xdd), uint32(len(x)))
		}
		for _, item := range x {
			dst = Append(dst, item)
		}
		return dst
	case object:
		if len(x) < 16 {
			dst = append(dst, byte(0x80+len(x)))
		} else {
			dst = binary.BigEndian.AppendUint32(append(dst, 0xdf), uint32(len(x)))
		}
		for k, item := range x {
			dst = Append(Append(dst, k), item)
		}
		return dst
	default:
		panic(fmt.Sprintf("unsupported MessagePack value %T", v))
	}
}
