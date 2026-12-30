package srvxc

import (
	"fmt"
	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
	"net"
	"strings"
	"time"
)

func dial(endpoint string) (net.Conn, error) {
	if !strings.HasPrefix(endpoint, `\\.\pipe\`) {
		return nil, fmt.Errorf("expected a local srvxd named pipe")
	}
	u, e := windows.GetCurrentProcessToken().GetTokenUser()
	if e != nil {
		return nil, e
	}
	d := 3 * time.Second
	c, e := winio.DialPipe(endpoint, &d)
	if e != nil {
		return nil, e
	}
	if e = checkServer(c, u.User.Sid); e != nil {
		c.Close()
		return nil, e
	}
	return c, nil
}
func checkServer(c net.Conn, sid *windows.SID) error {
	f, ok := c.(interface{ Fd() uintptr })
	if !ok {
		return fmt.Errorf("missing pipe handle")
	}
	var pid uint32
	if e := windows.GetNamedPipeServerProcessId(windows.Handle(f.Fd()), &pid); e != nil {
		return e
	}
	h, e := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if e != nil {
		return e
	}
	defer windows.CloseHandle(h)
	var tok windows.Token
	if e = windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); e != nil {
		return e
	}
	defer tok.Close()
	user, e := tok.GetTokenUser()
	if e != nil {
		return e
	}
	if !user.User.Sid.Equals(sid) {
		return fmt.Errorf("unexpected srvxd account")
	}
	return nil
}
