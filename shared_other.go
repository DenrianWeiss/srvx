//go:build !linux

package srvx

import "io"

func forwardShared(io.Writer, io.Reader) error { return io.ErrUnexpectedEOF }
