package srvx

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/quic-go/quic-go"
	bolt "go.etcd.io/bbolt"
)

const protocolVersion = 1

type Config struct {
	DataDir          string
	LegacyDataDir    string // Optional import source for an empty data directory.
	Endpoint         string
	Listen           string
	PreferPairPort   bool // Desktop launcher only, never overrides an explicit listener.
	Advertise        string
	Name             string
	DisableDiscovery bool
	DisableQUIC      bool
	// Dial overrides the peer transport with a TCP-compatible connection.
	Dial func(context.Context, string) (net.Conn, error)
}

type invite struct {
	Network string `json:"network"`
	Member  string `json:"member"`
	Address string `json:"address"`
	Token   string `json:"token"`
}

type observation struct {
	instance string
	seen     time.Time
	conflict bool
}

type Node struct {
	cfg          Config
	key          ed25519.PrivateKey
	id           string
	instance     string
	cert         tls.Certificate
	mu           sync.Mutex
	db           *bolt.DB
	lock         *os.File
	state        state
	members      membership
	address      string
	pair         *pairSession
	invites      map[string]time.Time
	hints        map[string]string
	candidates   map[string]time.Time
	running      map[string]observation
	peerViews    map[string]string
	services     map[serviceKey]*service
	attachments  map[string]*dataSession
	sessions     map[*dataSession]bool
	connections  map[io.Closer]bool
	listeners    []net.Listener
	quicListener *quic.Listener
	closed       chan struct{}
}

func (n *Node) Endpoint() string { return n.cfg.Endpoint }

func New(cfg Config) (*Node, error) {
	if cfg.DataDir == "" {
		return nil, fmt.Errorf("data directory is required")
	}
	if cfg.Endpoint == "" {
		endpoint, err := defaultEndpoint(cfg.DataDir)
		if err != nil {
			return nil, err
		}
		cfg.Endpoint = endpoint
	}
	if cfg.Listen == "" {
		cfg.Listen = "0.0.0.0:0"
	}
	if cfg.Name == "" {
		name, err := os.Hostname()
		if err != nil || !validLabel(name, 128) {
			name = "srvx"
		}
		cfg.Name = name
	}
	if !validLabel(cfg.Name, 128) {
		return nil, fmt.Errorf("invalid device name")
	}
	if cfg.Advertise != "" && !validAddress(cfg.Advertise) {
		return nil, fmt.Errorf("invalid advertised address")
	}
	if err := os.MkdirAll(cfg.DataDir, 0700); err != nil {
		return nil, err
	}
	dir, err := os.Lstat(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	if !dir.IsDir() || !privatePath(cfg.DataDir, dir) {
		return nil, fmt.Errorf("data directory must be private: %w", ErrPrivateState)
	}
	lock, err := lockState(filepath.Join(cfg.DataDir, "lock"))
	if err != nil {
		return nil, err
	}
	result, err := loadNode(cfg, lock)
	if err != nil {
		unlockState(lock)
	}
	return result, err
}

func loadNode(cfg Config, lock *os.File) (*Node, error) {
	if cfg.LegacyDataDir != "" {
		if err := importPrevious(cfg.DataDir, cfg.LegacyDataDir); err != nil {
			return nil, fmt.Errorf("import from %q: %w", cfg.LegacyDataDir, err)
		}
	}
	db, s, err := openState(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	n, err := restoreNode(cfg, lock, db, s)
	if err != nil {
		_ = db.Close()
	}
	return n, err
}

func restoreNode(cfg Config, lock *os.File, db *bolt.DB, s state) (*Node, error) {
	n := &Node{
		peerViews: make(map[string]string),
		cfg:       cfg, lock: lock, db: db,
		address: cfg.Advertise,
		invites: make(map[string]time.Time), hints: make(map[string]string), candidates: make(map[string]time.Time),
		running: make(map[string]observation), services: make(map[serviceKey]*service),
		attachments: make(map[string]*dataSession), sessions: make(map[*dataSession]bool),
		connections: make(map[io.Closer]bool), closed: make(chan struct{}),
	}
	if len(s.Key) != ed25519.SeedSize {
		return nil, fmt.Errorf("invalid stored device identity")
	}
	n.state = s
	n.key = ed25519.NewKeyFromSeed(s.Key)
	n.id = digest(n.key.Public().(ed25519.PublicKey))
	var err error
	n.instance, err = randomID(16)
	if err != nil {
		return nil, err
	}
	n.cert, err = makeCertificate(n.key)
	if err != nil {
		return nil, err
	}
	if s.Network != "" {
		n.members, err = validateMembership(s.Network, s.Changes)
		if err != nil {
			return nil, err
		}
	}
	return n, nil
}

func makeCertificate(key ed25519.PrivateKey) (tls.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: serial, NotBefore: now.Add(-7 * 24 * time.Hour), NotAfter: now.AddDate(1, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}

func validAddress(address string) bool {
	host, port, err := net.SplitHostPort(address)
	number, parseErr := strconv.ParseUint(port, 10, 16)
	return err == nil && parseErr == nil && number != 0 && validLabel(host, 253)
}

func advertisedAddress(a *net.TCPAddr) string {
	if !a.IP.IsUnspecified() {
		return a.String()
	}
	interfaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range interfaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			addresses, _ := iface.Addrs()
			for _, address := range addresses {
				ip, _, err := net.ParseCIDR(address.String())
				if err == nil && ip.To4() != nil {
					return net.JoinHostPort(ip.String(), strconv.Itoa(a.Port))
				}
			}
		}
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(a.Port))
}

func (n *Node) Start() error {
	var network net.Listener
	var err error
	if n.cfg.PreferPairPort && n.cfg.Listen == "0.0.0.0:0" {
		network, err = net.Listen("tcp", fmt.Sprintf(":%d", pairPort))
	}
	if network == nil {
		network, err = net.Listen("tcp", n.cfg.Listen)
	}
	if err != nil {
		return err
	}
	ipc, err := listenIPC(n.cfg.Endpoint)
	if err != nil {
		network.Close()
		return err
	}
	n.mu.Lock()
	select {
	case <-n.closed:
		n.mu.Unlock()
		network.Close()
		ipc.Close()
		return net.ErrClosed
	default:
	}
	if len(n.listeners) != 0 {
		n.mu.Unlock()
		network.Close()
		ipc.Close()
		return fmt.Errorf("already started")
	}
	var quicListener *quic.Listener
	if !n.cfg.DisableQUIC {
		quicListener, _ = n.listenQUIC(network.Addr().String())
	}
	if n.address == "" {
		n.address = advertisedAddress(network.Addr().(*net.TCPAddr))
	}
	n.listeners = []net.Listener{ipc, network}
	n.quicListener = quicListener
	n.mu.Unlock()
	go n.accept(network, n.servePeer)
	if quicListener != nil {
		go n.acceptQUIC(quicListener)
	}
	go n.accept(ipc, func(conn net.Conn) {
		uid, err := peerUID(conn)
		if err != nil {
			conn.Close()
			return
		}
		n.serveIPC(conn, uid)
	})
	go n.syncLoop()
	if !n.cfg.DisableDiscovery {
		go n.discoveryLoop()
	}
	return nil
}

func (n *Node) accept(listener net.Listener, handle func(net.Conn)) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go handle(conn)
	}
}
func (n *Node) track(conn io.Closer) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	select {
	case <-n.closed:
		return false
	default:
	}
	if len(n.connections) >= 512 {
		return false
	}
	n.connections[conn] = true
	return true
}
func (n *Node) untrack(conn io.Closer) {
	n.mu.Lock()
	delete(n.connections, conn)
	n.mu.Unlock()
}

func (n *Node) Close() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	select {
	case <-n.closed:
		return nil
	default:
	}
	close(n.closed)
	for _, l := range n.listeners {
		l.Close()
	}
	if n.quicListener != nil {
		n.quicListener.Close()
	}
	for c := range n.connections {
		c.Close()
	}
	for s := range n.sessions {
		s.close()
	}
	err := n.db.Close()
	unlockState(n.lock)
	return err
}

func (n *Node) self() Member {
	return Member{ID: n.id, Name: n.cfg.Name, Address: n.address, Public: n.key.Public().(ed25519.PublicKey)}
}

func (n *Node) createNetwork() (string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.createNetworkLocked()
}
func (n *Node) createNetworkLocked() (string, error) {
	if !validAddress(n.address) {
		return "", problem("NOT_READY", "daemon needs an advertised address")
	}
	if n.state.Network != "" && len(n.members.active) != 0 {
		return "", problem("ALREADY_JOINED", "this instance has an active network")
	}
	network, err := randomID(16)
	if err != nil {
		return "", err
	}
	create, err := signChange(n.key, network, n.id, "create", n.self(), nil)
	if err != nil {
		return "", err
	}
	if err := n.setMembership(network, []signedChange{create}); err != nil {
		return "", err
	}
	return network, nil
}

func (n *Node) makeInvite() (invite, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, ok := n.members.active[n.id]; !ok {
		return invite{}, problem("NOT_A_MEMBER", "join or create a network first")
	}
	now := time.Now()
	for token, expiration := range n.invites {
		if !expiration.After(now) {
			delete(n.invites, token)
		}
	}
	if len(n.invites) >= 100 {
		return invite{}, problem("BUSY", "too many outstanding invitations")
	}
	token, err := randomID(24)
	if err != nil {
		return invite{}, err
	}
	n.invites[token] = now.Add(10 * time.Minute)
	return invite{Network: n.state.Network, Member: n.id, Address: n.address, Token: token}, nil
}

func (n *Node) removeMember(id string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, ok := n.members.active[n.id]; !ok {
		return problem("NOT_A_MEMBER", "current identity is no longer a member")
	}
	member, ok := n.members.active[id]
	if !ok {
		return problem("UNKNOWN_DEVICE", "device is not an active member")
	}
	item, err := signChange(n.key, n.state.Network, n.id, "remove", member, n.members.heads)
	if err != nil {
		return err
	}
	return n.setMembership(n.state.Network, append(append([]signedChange(nil), n.state.Changes...), item))
}

func (n *Node) listMembers() []any {
	n.mu.Lock()
	defer n.mu.Unlock()
	ids := make([]string, 0, len(n.members.active))
	for id := range n.members.active {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	result := make([]any, 0, len(ids))
	for _, id := range ids {
		member := n.members.active[id]
		address := n.hints[id]
		if address == "" {
			address = member.Address
		}
		if id == n.id {
			address = n.address
		}
		obs := n.running[id]
		result = append(result, object{"id": id, "name": member.Name, "address": address, "self": id == n.id, "conflict": obs.conflict, "online": id == n.id || time.Since(obs.seen) < 8*time.Second})
	}
	return result
}
