//go:build !darwin || !cgo

package srvx

func (n *Node) systemDiscovery(label string, port uint16) bool { return false }
