package srvx

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"time"

	"github.com/quic-go/quic-go"
)

const (
	datagramHeader   = 12
	datagramFragment = 1000
	maxFragments     = (MaxData + datagramFragment - 1) / datagramFragment
	maxReassemblies  = 8
	reassemblyTime   = 2 * time.Second
)

type datagramMessage struct {
	fragments [][]byte
	received  int
	deadline  time.Time
}

type datagramReceiver map[uint64]*datagramMessage

func (r datagramReceiver) expire(now time.Time) time.Time {
	var next time.Time
	for id, message := range r {
		if !message.deadline.After(now) {
			delete(r, id)
		} else if next.IsZero() || message.deadline.Before(next) {
			next = message.deadline
		}
	}
	return next
}

func (r datagramReceiver) add(packet []byte, now time.Time) ([]byte, bool) {
	if len(packet) < datagramHeader || len(packet) > datagramHeader+datagramFragment {
		return nil, false
	}
	id := binary.BigEndian.Uint64(packet)
	index := int(binary.BigEndian.Uint16(packet[8:]))
	count := int(binary.BigEndian.Uint16(packet[10:]))
	data := packet[datagramHeader:]
	if count < 1 || count > maxFragments || index >= count ||
		(index < count-1 && len(data) != datagramFragment) ||
		(count > 1 && len(data) == 0) || index*datagramFragment+len(data) > MaxData {
		return nil, false
	}
	if count == 1 {
		return data, true
	}
	message := r[id]
	if message == nil {
		if len(r) >= maxReassemblies {
			return nil, false
		}
		message = &datagramMessage{fragments: make([][]byte, count), deadline: now.Add(reassemblyTime)}
		r[id] = message
	}
	if len(message.fragments) != count || message.fragments[index] != nil {
		return nil, false
	}
	message.fragments[index] = data
	message.received++
	if message.received != count {
		return nil, false
	}
	delete(r, id)
	last := message.fragments[count-1]
	frame := make([]byte, 0, (count-1)*datagramFragment+len(last))
	for _, fragment := range message.fragments {
		frame = append(frame, fragment...)
	}
	return frame, true
}

func sendDatagramFrames(conn *quic.Conn, source io.Reader) error {
	var packet [datagramHeader + datagramFragment]byte
	for id := uint64(0); ; id++ {
		frame, err := readFrame(source, MaxData)
		if err != nil {
			return err
		}
		count := max(1, (len(frame)+datagramFragment-1)/datagramFragment)
		binary.BigEndian.PutUint64(packet[:], id)
		binary.BigEndian.PutUint16(packet[10:], uint16(count))
		for index := range count {
			binary.BigEndian.PutUint16(packet[8:], uint16(index))
			data := frame[index*datagramFragment : min(len(frame), (index+1)*datagramFragment)]
			copy(packet[datagramHeader:], data)
			if err := conn.SendDatagram(packet[:datagramHeader+len(data)]); err != nil {
				var tooLarge *quic.DatagramTooLargeError
				if errors.As(err, &tooLarge) {
					break
				}
				return err
			}
		}
	}
}

func receiveDatagramFrames(target io.Writer, conn *quic.Conn) error {
	receiver := make(datagramReceiver)
	ctx := conn.Context()
	for {
		wait := ctx
		cancel := func() {}
		if deadline := receiver.expire(time.Now()); !deadline.IsZero() {
			wait, cancel = context.WithDeadline(ctx, deadline)
		}
		packet, err := conn.ReceiveDatagram(wait)
		cancel()
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
				continue
			}
			return err
		}
		now := time.Now()
		receiver.expire(now)
		if frame, complete := receiver.add(packet, now); complete {
			if err := writeFrame(target, frame); err != nil {
				return err
			}
		}
	}
}

func bridgeDatagrams(local net.Conn, session *dataSession) {
	conn := session.conn.quic
	incoming, outgoing := make(chan error, 1), make(chan error, 1)
	go func() { incoming <- receiveDatagramFrames(local, conn) }()
	go func() { outgoing <- sendDatagramFrames(conn, local) }()
	select {
	case <-incoming:
	case err := <-outgoing:
		if errors.Is(err, io.EOF) {
			// SendDatagram queues packets. Give a final message a chance to leave
			// the queue before closing the connection.
			rtt := conn.ConnectionStats().SmoothedRTT
			drain := time.NewTimer(min(2*time.Second, max(250*time.Millisecond, 3*rtt)))
			defer drain.Stop()
			select {
			case <-incoming:
			case <-session.done:
			case <-drain.C:
			}
		}
	case <-session.done:
	}
}
