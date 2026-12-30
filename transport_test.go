package srvx

import (
	"context"
	"syscall"
	"testing"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/qlog"
)

func TestQUICFallbackClassification(t *testing.T) {
	tests := []struct {
		name        string
		err         error
		responded   bool
		unreachable bool
	}{
		{name: "no UDP response", err: &quic.IdleTimeoutError{}, unreachable: true},
		{name: "no handshake response", err: &quic.HandshakeTimeoutError{}, unreachable: true},
		{name: "no route", err: syscall.ENETUNREACH, unreachable: true},
		{name: "peer responded before idle timeout", err: &quic.IdleTimeoutError{}, responded: true},
		{name: "peer responded before handshake timeout", err: &quic.HandshakeTimeoutError{}, responded: true},
		{name: "invalid identity", err: problem("AUTH_FAILED", "identity mismatch")},
		{name: "invalid QUIC protocol", err: &quic.TransportError{ErrorCode: quic.ProtocolViolation}},
		{name: "caller deadline", err: context.DeadlineExceeded},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var response quicResponse
			if test.responded {
				response.RecordEvent(qlog.PacketReceived{})
			}
			if got := quicUnreachable(test.err, response.Load()); got != test.unreachable {
				t.Fatalf("classified %v with response=%v as unreachable=%v", test.err, test.responded, got)
			}
		})
	}
}
