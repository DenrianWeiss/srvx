//go:build linux || darwin

package srvxc

import (
	"fmt"
	"net"
	"os"
	"syscall"
	"time"
)

func dial(endpoint string) (net.Conn, error) {
	info, e := os.Lstat(endpoint)
	if e != nil {
		return nil, e
	}
	if info.Mode()&os.ModeSocket == 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, fmt.Errorf("expected srvxd socket owned by current user")
	}
	return net.DialTimeout("unix", endpoint, 3*time.Second)
}
