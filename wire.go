package srvx

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"srvx/internal/bulk"
)

const (
	maxControl = 1 << 20
	MaxData    = bulk.Frame
)

type object = map[string]any

type fault struct {
	Code    string
	Message string
}

func (f *fault) Error() string       { return f.Code + ": " + f.Message }
func problem(code, msg string) error { return &fault{Code: code, Message: msg} }
func faultFor(err error) *fault {
	var f *fault
	if errors.As(err, &f) {
		return f
	}
	return &fault{Code: "IO", Message: err.Error()}
}

func stringField(m object, k string) string {
	v, _ := m[k].(string)
	return v
}
func validLabel(v string, size int) bool {
	return v != "" && len(v) <= size && !strings.ContainsAny(v, "\x00\r\n")
}

func writeAll(w io.Writer, b []byte) error {
	for len(b) != 0 {
		n, err := w.Write(b)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}
func readFrame(r io.Reader, limit uint32) ([]byte, error) {
	var size uint32
	if err := binary.Read(r, binary.BigEndian, &size); err != nil {
		return nil, err
	}
	if size > limit {
		return nil, fmt.Errorf("frame exceeds %d bytes", limit)
	}
	b := make([]byte, size)
	_, err := io.ReadFull(r, b)
	return b, err
}
func writeFrame(w io.Writer, data []byte) error {
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(data)))
	if err := writeAll(w, header[:]); err != nil {
		return err
	}
	return writeAll(w, data)
}
func readJSON(r io.Reader, v any) error {
	b, err := readFrame(r, maxControl)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
func writeJSON(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > maxControl {
		return fmt.Errorf("control frame too large")
	}
	return writeFrame(w, b)
}
