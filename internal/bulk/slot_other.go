//go:build !linux

package bulk

import "net"

func AttachSlot(id string, _ net.Conn) (*Slot, error) { return OpenSlot(id, false), nil }
