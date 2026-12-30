package srvx

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/qlog"
	"github.com/quic-go/quic-go/qlogwriter"
)

const (
	tcpALPN  = "srvx-tcp/1"
	quicALPN = "srvx-quic/1"
)

type peerStream interface {
	io.ReadWriteCloser
	SetDeadline(time.Time) error
}

type peerConn struct {
	peerStream
	raw  net.Conn
	quic *quic.Conn
}

func (c *peerConn) Close() error {
	if c.quic != nil {
		return c.quic.CloseWithError(0, "")
	}
	return c.raw.Close()
}

func (c *peerConn) done() <-chan struct{} {
	if c.quic != nil {
		return c.quic.Context().Done()
	}
	return nil
}

func (c *peerConn) supportsDatagrams() bool {
	if c.quic == nil {
		return true
	}
	support := c.quic.ConnectionState().SupportsDatagrams
	return support.Local && support.Remote
}

func (n *Node) closePeer(conn *peerConn) {
	conn.Close()
	n.untrack(conn)
}

func tlsIdentity(state tls.ConnectionState, alpn string) (ed25519.PublicKey, error) {
	if state.NegotiatedProtocol != alpn || len(state.PeerCertificates) != 1 {
		return nil, problem("AUTH_FAILED", "peer did not present an srvx identity")
	}
	cert := state.PeerCertificates[0]
	key, ok := cert.PublicKey.(ed25519.PublicKey)
	if !ok || cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature) != nil {
		return nil, problem("AUTH_FAILED", "peer certificate is invalid")
	}
	return key, nil
}

func (n *Node) serverTLS(alpn string) *tls.Config {
	return &tls.Config{
		Certificates: []tls.Certificate{n.cert}, MinVersion: tls.VersionTLS13,
		ClientAuth: tls.RequireAnyClientCert, NextProtos: []string{alpn},
		VerifyConnection: func(state tls.ConnectionState) error {
			key, err := tlsIdentity(state, alpn)
			if err != nil {
				return err
			}
			if digest(key) == n.id {
				return problem("DUPLICATE_IDENTITY", "peer has this daemon's identity")
			}
			return nil
		},
	}
}

func (n *Node) clientTLS(alpn, expected string) *tls.Config {
	return &tls.Config{
		Certificates: []tls.Certificate{n.cert}, MinVersion: tls.VersionTLS13,
		NextProtos: []string{alpn}, InsecureSkipVerify: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			key, err := tlsIdentity(state, alpn)
			if err != nil {
				return err
			}
			id := digest(key)
			if id == n.id {
				return problem("DUPLICATE_IDENTITY", "peer has this daemon's identity")
			}
			if expected != "" {
				if id != expected {
					return problem("AUTH_FAILED", "peer identity differs from expected identity")
				}
				return nil
			}
			n.mu.Lock()
			defer n.mu.Unlock()
			if n.members.active[id].ID == "" {
				return problem("AUTH_FAILED", "peer is not an active member")
			}
			return nil
		},
	}
}

func (n *Node) servePeer(raw net.Conn) {
	conn := &peerConn{raw: raw}
	if !n.track(conn) {
		conn.Close()
		return
	}
	defer n.closePeer(conn)
	_ = raw.SetDeadline(time.Now().Add(10 * time.Second))
	secure := tls.Server(raw, n.serverTLS(tcpALPN))
	if err := secure.Handshake(); err != nil {
		return
	}
	conn.peerStream = secure
	key := secure.ConnectionState().PeerCertificates[0].PublicKey.(ed25519.PublicKey)
	n.servePeerRequest(context.Background(), conn, key)
}

func (n *Node) listenQUIC(address string) (*quic.Listener, error) {
	return quic.ListenAddr(address, n.serverTLS(quicALPN), &quic.Config{
		EnableDatagrams: true, MaxIncomingStreams: 1, MaxIncomingUniStreams: -1,
		KeepAlivePeriod: 10 * time.Second,
	})
}

func (n *Node) acceptQUIC(listener *quic.Listener) {
	for {
		secure, err := listener.Accept(context.Background())
		if err != nil {
			return
		}
		conn := &peerConn{quic: secure}
		if !n.track(conn) {
			conn.Close()
			continue
		}
		go n.serveQUIC(conn)
	}
}

func (n *Node) serveQUIC(conn *peerConn) {
	defer n.closePeer(conn)
	ctx, cancel := context.WithTimeout(conn.quic.Context(), 10*time.Second)
	defer cancel()
	stream, err := conn.quic.AcceptStream(ctx)
	if err != nil {
		return
	}
	_ = stream.SetDeadline(time.Now().Add(10 * time.Second))
	conn.peerStream = stream
	key := conn.quic.ConnectionState().TLS.PeerCertificates[0].PublicKey.(ed25519.PublicKey)
	n.servePeerRequest(ctx, conn, key)
}

func (n *Node) connectPeer(ctx context.Context, address, expected string) (*peerConn, string, error) {
	if !n.cfg.DisableQUIC && n.cfg.Dial == nil {
		conn, id, err := n.dialQUIC(ctx, address, expected)
		if err == nil || !isFault(err, "UNREACHABLE") || ctx.Err() != nil {
			return conn, id, err
		}
	}
	return n.dialTCP(ctx, address, expected)
}

func (n *Node) dialTCP(ctx context.Context, address, expected string) (*peerConn, string, error) {
	var raw net.Conn
	var err error
	if n.cfg.Dial != nil {
		raw, err = n.cfg.Dial(ctx, address)
	} else {
		dialer := net.Dialer{Timeout: 4 * time.Second}
		raw, err = dialer.DialContext(ctx, "tcp", address)
	}
	if err != nil {
		return nil, "", problem("UNREACHABLE", err.Error())
	}
	conn := &peerConn{raw: raw}
	if !n.track(conn) {
		conn.Close()
		return nil, "", net.ErrClosed
	}
	secure := tls.Client(raw, n.clientTLS(tcpALPN, expected))
	handshake, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := secure.HandshakeContext(handshake); err != nil {
		n.closePeer(conn)
		return nil, "", problem("AUTH_FAILED", err.Error())
	}
	conn.peerStream = secure
	key := secure.ConnectionState().PeerCertificates[0].PublicKey.(ed25519.PublicKey)
	return conn, digest(key), nil
}

func (n *Node) dialQUIC(ctx context.Context, address, expected string) (*peerConn, string, error) {
	var response quicResponse
	secure, err := quic.DialAddr(ctx, address, n.clientTLS(quicALPN, expected), &quic.Config{
		EnableDatagrams: true, MaxIncomingStreams: -1, MaxIncomingUniStreams: -1,
		KeepAlivePeriod: 10 * time.Second, HandshakeIdleTimeout: time.Second,
		Tracer: func(context.Context, bool, quic.ConnectionID) qlogwriter.Trace { return &response },
	})
	if err != nil {
		if quicUnreachable(err, response.Load()) {
			return nil, "", problem("UNREACHABLE", err.Error())
		}
		return nil, "", problem("AUTH_FAILED", err.Error())
	}
	conn := &peerConn{quic: secure}
	if !n.track(conn) {
		conn.Close()
		return nil, "", net.ErrClosed
	}
	stream, err := secure.OpenStreamSync(ctx)
	if err != nil {
		n.closePeer(conn)
		return nil, "", err
	}
	conn.peerStream = stream
	key := secure.ConnectionState().TLS.PeerCertificates[0].PublicKey.(ed25519.PublicKey)
	return conn, digest(key), nil
}

// The handshake idle timer can fire after a response. Observe valid QUIC
// packets so a stalled or rejected handshake cannot trigger TCP fallback.
type quicResponse struct{ atomic.Bool }

func (r *quicResponse) AddProducer() qlogwriter.Recorder { return r }
func (r *quicResponse) Close() error                     { return nil }
func (r *quicResponse) RecordEvent(event qlogwriter.Event) {
	if _, received := event.(qlog.PacketReceived); received {
		r.Store(true)
	}
}

func quicUnreachable(err error, responded bool) bool {
	if responded {
		return false
	}
	var handshake *quic.HandshakeTimeoutError
	var idle *quic.IdleTimeoutError
	return errors.As(err, &handshake) || errors.As(err, &idle) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) ||
		errors.Is(err, syscall.EAFNOSUPPORT) || errors.Is(err, syscall.EPROTONOSUPPORT) ||
		errors.Is(err, syscall.EADDRNOTAVAIL)
}
