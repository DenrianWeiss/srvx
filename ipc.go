package srvx

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"runtime"
	"srvx/internal/bulk"
	"srvx/internal/msgwire"
	"time"
)

func (n *Node) serveIPC(conn net.Conn, uid uint32) {
	defer conn.Close()
	if !n.track(conn) {
		return
	}
	defer n.untrack(conn)
	owner := &ipcClient{clientOwner: clientOwner{uid: uid}, done: make(chan struct{})}
	defer n.cleanupClient(owner)
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		value, err := msgwire.Read(conn, maxControl)
		if err != nil {
			return
		}
		request, ok := value.([]any)
		if !ok || len(request) != 4 || request[0] != uint64(0) {
			return
		}
		id, idOK := request[1].(uint64)
		method, methodOK := request[2].(string)
		args, argsOK := request[3].([]any)
		if !idOK || id > 1<<32-1 || !methodOK || !argsOK {
			return
		}
		var result any
		var responseError any
		var session *dataSession
		if owner.app == "" && method != "hello" {
			err = problem("HELLO_REQUIRED", "first request must be hello")
		} else {
			result, session, err = n.dispatchIPC(owner, method, args)
		}
		if err != nil {
			f := faultFor(err)
			responseError = object{"code": f.Code, "message": f.Message}
		}
		if session != nil {
			defer func() {
				if session.rx != nil {
					session.rx.Close()
				}
				if session.slot != nil {
					session.slot.Close()
				}
			}()
		}
		encoded := msgwire.Append(nil, []any{1, id, responseError, result})
		if len(encoded) > maxControl {
			return
		}
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		err = writeAll(conn, encoded)
		if err == nil && session != nil && session.slot != nil && session.slot.SendFD != nil {
			err = session.slot.SendFD(conn)
		}
		if err == nil && session != nil && session.rx != nil {
			if session.rx.SendFD != nil {
				err = session.rx.SendFD(conn)
			}
			if err == nil {
				_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
				var ack [1]byte
				_, err = io.ReadFull(conn, ack[:])
				if ack[0] == 0 {
					session.rx.Close()
					session.rx = nil
				} else if ack[0] != 1 {
					err = fmt.Errorf("invalid receive ring acknowledgement")
				}
			}
		}
		if err != nil {
			if session != nil {
				n.finishSession(session)
			}
			return
		}
		_ = conn.SetDeadline(time.Time{})
		if session != nil {
			n.bridge(conn, session)
			return
		}
		if owner.app == "" {
			return
		}
	}
}

func (n *Node) dispatchIPC(owner *ipcClient, method string, args []any) (any, *dataSession, error) {
	params := object{}
	if len(args) > 1 {
		return nil, nil, problem("INVALID_ARGUMENT", "expected at most one parameter map")
	}
	if len(args) == 1 {
		var ok bool
		params, ok = args[0].(object)
		if !ok {
			return nil, nil, problem("INVALID_ARGUMENT", "expected parameter map")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Second)
	defer cancel()
	kind, instance := stringField(params, "type"), stringField(params, "instance")
	number, err := getNumber(params, "number")
	if err != nil {
		return nil, nil, problem("INVALID_ARGUMENT", err.Error())
	}
	switch method {
	case "hello":
		if owner.app != "" {
			return nil, nil, problem("INVALID_ARGUMENT", "hello already completed")
		}
		if params["version"] != uint64(protocolVersion) {
			return nil, nil, problem("VERSION_UNSUPPORTED", "supported protocol version is 1")
		}
		app := stringField(params, "app")
		if !validLabel(app, 128) {
			return nil, nil, problem("INVALID_ARGUMENT", "app is required")
		}
		owner.app = app
		capabilities := []any{"stream", "datagram-tcp", "member-sync"}
		if !n.cfg.DisableQUIC {
			capabilities = append(capabilities, "datagram-quic")
		}
		return object{"version": protocolVersion, "max_control": maxControl, "max_data": MaxData, "capabilities": capabilities}, nil, nil
	case "pair.listen", "pair.connect", "pair.nearby", "pair.status", "pair.confirm", "pair.cancel":
		value, err := n.pairRPC(ctx, owner, method, params)
		return value, nil, err
	case "network.create":
		network, err := n.createNetwork()
		if err != nil {
			return nil, nil, err
		}
		return object{"network": network, "id": n.id}, nil, nil
	case "network.invite":
		in, err := n.makeInvite()
		if err != nil {
			return nil, nil, err
		}
		b, err := json.Marshal(in)
		return string(b), nil, err
	case "network.join":
		var in invite
		if err := json.Unmarshal([]byte(stringField(params, "invite")), &in); err != nil {
			return nil, nil, problem("INVALID_ARGUMENT", "invitation must be the JSON string from network.invite")
		}
		if address := stringField(params, "address"); address != "" {
			in.Address = address
		}
		return nil, nil, n.joinNetwork(ctx, in)
	case "device.list":
		return n.listMembers(), nil, nil
	case "device.discover":
		n.mu.Lock()
		candidates := make([]any, 0, len(n.candidates))
		for address, seen := range n.candidates {
			if address != n.address && time.Since(seen) < 2*time.Minute {
				candidates = append(candidates, address)
			}
		}
		n.mu.Unlock()
		return candidates, nil, nil
	case "device.remove":
		return nil, nil, n.removeMember(stringField(params, "device"))
	case "service.register":
		assigned, err := n.register(owner, kind, instance, number)
		if err != nil {
			return nil, nil, err
		}
		return object{"type": kind, "number": assigned}, nil, nil
	case "service.release":
		return nil, nil, n.release(owner, kind, instance, true)
	case "service.unregister":
		return nil, nil, n.release(owner, kind, instance, false)
	case "service.allow":
		allowed, ok := params["allowed"].(bool)
		if !ok {
			return nil, nil, problem("INVALID_ARGUMENT", "allowed must be a boolean")
		}
		return nil, nil, n.allow(owner, kind, number, stringField(params, "device"), allowed)
	case "service.list":
		items, err := n.queryServices(ctx, stringField(params, "device"))
		return items, nil, err
	case "service.open":
		transport, ok := params["transport"].(string)
		if _, set := params["transport"]; set && (!ok || (transport != "tcp" && transport != "quic") || stringField(params, "mode") != "stream") {
			return nil, nil, problem("INVALID_ARGUMENT", "transport must be tcp or quic for a stream")
		}
		s, err := n.openService(ctx, owner, stringField(params, "device"), kind, number, stringField(params, "mode"), transport)
		if err != nil {
			return nil, nil, err
		}
		return sessionInfo(s), nil, nil
	case "service.accept":
		ms, err := getNumber(params, "timeout_ms")
		if err != nil || ms > 8000 {
			return nil, nil, problem("INVALID_ARGUMENT", "timeout must be between 0 and 8000 milliseconds")
		}
		if ms == 0 {
			ms = 1
		}
		wait, cancel := context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
		defer cancel()
		s, err := n.acceptService(wait, owner, kind, number)
		if err != nil {
			return nil, nil, err
		}
		return sessionInfo(s), nil, nil
	case "data.attach":
		s, err := n.attach(owner, stringField(params, "token"))
		if err != nil {
			return nil, nil, err
		}
		if s.mode == "stream" && params["bulk"] == true {
			s.bulk = true
			s.shared = runtime.GOOS == "linux" && params["memfd"] == true
			options := object{"max_bulk": bulk.Max, "memfd": s.shared}
			ring := params["ring_v1"] == true
			if ring || (params["slot_v1"] == true && runtime.GOOS != "linux") {
				key := "slot_v1"
				if ring {
					key = "ring_v1"
				}
				s.slot = offerSlot(options, key, ring)
			}
			if params["rx_v1"] == true {
				s.rx = offerSlot(options, "rx_v1", true)
			}
			return options, s, nil
		}
		return nil, s, nil
	default:
		return nil, nil, problem("UNKNOWN_METHOD", fmt.Sprintf("unknown method %q", method))
	}
}

func offerSlot(opts object, key string, ring bool) *bulk.Slot {
	id := "fd"
	if runtime.GOOS != "linux" {
		id, _ = randomID(12)
	}
	slot := bulk.OpenSlot(id, true)
	if slot != nil {
		slot.Ring = ring
		opts[key] = id
	}
	return slot
}
