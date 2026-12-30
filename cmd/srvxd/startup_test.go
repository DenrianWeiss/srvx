package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"testing"

	"srvx"
)

func TestStartupCode(t *testing.T) {
	for _, tc := range []struct {
		err    error
		config bool
		code   int
	}{
		{errAlreadyRunning, false, 20},
		{fmt.Errorf("wrapped: %w", srvx.ErrPrivateState), false, 21},
		{os.ErrPermission, true, 21},
		{errors.New("invalid setting"), true, 22},
		{&net.OpError{Op: "listen", Err: errors.New("busy")}, false, 23},
		{errors.New("other"), false, 1},
	} {
		if got := startupCode(tc.err, tc.config); got != tc.code {
			t.Errorf("got %d, want %d", got, tc.code)
		}
	}
}
