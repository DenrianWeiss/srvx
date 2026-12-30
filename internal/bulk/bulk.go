// Package bulk defines local-only stream extensions negotiated at data.attach.
package bulk

const (
	Frame  = 64 << 10
	Max    = 1 << 20
	Shared = 0xffffffff
)
