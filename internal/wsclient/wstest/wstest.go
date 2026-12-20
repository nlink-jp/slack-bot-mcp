// Package wstest is a WebSocket server for tests: it upgrades a request and
// hands the connection to a script that writes server frames and reads the
// client's masked ones.
package wstest

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
)

// The opcodes.
const (
	OpText  = 0x1
	OpClose = 0x8
	OpPing  = 0x9
	OpPong  = 0xA
)

// Peer is the server's side of one connection.
type Peer struct {
	nc net.Conn
	rw *bufio.ReadWriter
	wm sync.Mutex
	// Query is the request's query.
	Query string
}

// Frame is a frame the client sent.
type Frame struct {
	Op      byte
	Payload []byte
}

// Upgrade answers a WebSocket handshake on w and returns the connection.
func Upgrade(w http.ResponseWriter, r *http.Request) (*Peer, error) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		http.Error(w, "not a websocket request", http.StatusBadRequest)
		return nil, errors.New("not a websocket request")
	}
	nc, rw, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return nil, err
	}
	h := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " +
		base64.StdEncoding.EncodeToString(h[:]) + "\r\n\r\n")
	if err := rw.Flush(); err != nil {
		nc.Close()
		return nil, err
	}
	return &Peer{nc: nc, rw: rw, Query: r.URL.RawQuery}, nil
}

// Text sends a text message.
func (p *Peer) Text(s string) error { return p.Write(OpText, []byte(s)) }

// Write sends one unmasked, final frame.
func (p *Peer) Write(op byte, payload []byte) error {
	p.wm.Lock()
	defer p.wm.Unlock()
	h := []byte{0x80 | op}
	switch n := len(payload); {
	case n < 126:
		h = append(h, byte(n))
	case n <= 0xFFFF:
		h = append(h, 126)
		h = binary.BigEndian.AppendUint16(h, uint16(n))
	default:
		h = append(h, 127)
		h = binary.BigEndian.AppendUint64(h, uint64(n))
	}
	p.rw.Write(h)
	p.rw.Write(payload)
	return p.rw.Flush()
}

// Read reads one client frame, unmasking it.
func (p *Peer) Read() (Frame, error) {
	var h [2]byte
	if _, err := io.ReadFull(p.rw, h[:]); err != nil {
		return Frame{}, err
	}
	n := uint64(h[1] & 0x7F)
	switch n {
	case 126:
		var b [2]byte
		if _, err := io.ReadFull(p.rw, b[:]); err != nil {
			return Frame{}, err
		}
		n = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err := io.ReadFull(p.rw, b[:]); err != nil {
			return Frame{}, err
		}
		n = binary.BigEndian.Uint64(b[:])
	}
	var key [4]byte
	if h[1]&0x80 != 0 {
		if _, err := io.ReadFull(p.rw, key[:]); err != nil {
			return Frame{}, err
		}
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(p.rw, payload); err != nil {
		return Frame{}, err
	}
	for i := range payload {
		payload[i] ^= key[i%4]
	}
	return Frame{Op: h[0] & 0x0F, Payload: payload}, nil
}

// Serve reads client frames until the connection ends: it answers pings,
// hands text messages to onText, and answers a Close with a Close.
func (p *Peer) Serve(onText func(string)) {
	for {
		f, err := p.Read()
		if err != nil {
			return
		}
		switch f.Op {
		case OpPing:
			p.Write(OpPong, f.Payload)
		case OpText:
			if onText != nil {
				onText(string(f.Payload))
			}
		case OpClose:
			p.Write(OpClose, f.Payload)
			p.Close()
			return
		}
	}
}

// Close drops the TCP connection without a close handshake.
func (p *Peer) Close() error { return p.nc.Close() }
