package wsclient

import (
	"bufio"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"unicode/utf8"
)

// The opcodes (RFC 6455 §5.2).
const (
	opContinuation = 0x0
	opText         = 0x1
	opBinary       = 0x2
	opClose        = 0x8
	opPing         = 0x9
	opPong         = 0xA
)

// The close status codes used here (RFC 6455 §7.4.1).
const (
	CloseNormal          = 1000
	CloseProtocolError   = 1002
	CloseUnsupportedData = 1003
	CloseInvalidPayload  = 1007
	CloseTooBig          = 1009
)

// maxControl is the largest control frame payload (RFC 6455 §5.5).
const maxControl = 125

type frame struct {
	fin     bool
	op      byte
	payload []byte
}

// ProtocolError is a broken frame from the server; the connection is closed
// with Code.
type ProtocolError struct {
	Code int
	Msg  string
}

func (e *ProtocolError) Error() string { return fmt.Sprintf("%s (close %d)", e.Msg, e.Code) }

func protocolErr(code int, format string, args ...any) error {
	return &ProtocolError{code, fmt.Sprintf(format, args...)}
}

// readFrame reads one frame from a server. limit bounds its payload: a frame
// that says it is longer is refused before it is read.
func readFrame(r *bufio.Reader, limit int) (frame, error) {
	var h [2]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return frame{}, err
	}
	f := frame{fin: h[0]&0x80 != 0, op: h[0] & 0x0F}
	if h[0]&0x70 != 0 {
		return frame{}, protocolErr(CloseProtocolError, "a reserved bit is set")
	}
	if h[1]&0x80 != 0 {
		return frame{}, protocolErr(CloseProtocolError, "the server masked a frame")
	}
	switch f.op {
	case opContinuation, opText, opClose, opPing, opPong:
	case opBinary:
		return frame{}, protocolErr(CloseUnsupportedData, "a binary frame")
	default:
		return frame{}, protocolErr(CloseProtocolError, "unknown opcode %#x", f.op)
	}
	n := uint64(h[1] & 0x7F)
	switch n {
	case 126:
		var b [2]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return frame{}, err
		}
		n = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return frame{}, err
		}
		n = binary.BigEndian.Uint64(b[:])
		if n>>63 != 0 {
			return frame{}, protocolErr(CloseProtocolError, "the length's top bit is set")
		}
	}
	if f.op >= opClose {
		if n > maxControl {
			return frame{}, protocolErr(CloseProtocolError, "a control frame of %d bytes", n)
		}
		if !f.fin {
			return frame{}, protocolErr(CloseProtocolError, "a fragmented control frame")
		}
	}
	if n > uint64(limit) {
		return frame{}, protocolErr(CloseTooBig, "a frame of %d bytes", n)
	}
	f.payload = make([]byte, n)
	if _, err := io.ReadFull(r, f.payload); err != nil {
		return frame{}, err
	}
	return f, nil
}

// appendFrame appends a final, masked frame (a client masks every frame, RFC
// 6455 §5.3) with a fresh mask key.
func appendFrame(dst []byte, op byte, payload []byte) []byte {
	var key [4]byte
	_, _ = rand.Read(key[:])
	return appendFrameKey(dst, op, payload, key)
}

func appendFrameKey(dst []byte, op byte, payload []byte, key [4]byte) []byte {
	dst = append(dst, 0x80|op)
	switch n := len(payload); {
	case n < 126:
		dst = append(dst, 0x80|byte(n))
	case n <= 0xFFFF:
		dst = append(dst, 0x80|126)
		dst = binary.BigEndian.AppendUint16(dst, uint16(n))
	default:
		dst = append(dst, 0x80|127)
		dst = binary.BigEndian.AppendUint64(dst, uint64(n))
	}
	dst = append(dst, key[:]...)
	for i, b := range payload {
		dst = append(dst, b^key[i%4])
	}
	return dst
}

// closePayload is a Close frame's body: the status code and a reason.
func closePayload(code int, reason string) []byte {
	b := binary.BigEndian.AppendUint16(nil, uint16(code))
	return append(b, reason...)
}

// parseClose reads a Close frame's body (RFC 6455 §5.5.1, §7.4). An empty body
// carries no code (reported as 1005, which is never sent).
func parseClose(p []byte) (code int, reason string, err error) {
	switch {
	case len(p) == 0:
		return 1005, "", nil
	case len(p) == 1:
		return 0, "", protocolErr(CloseProtocolError, "a close body of one byte")
	}
	code = int(binary.BigEndian.Uint16(p))
	if !validCloseCode(code) {
		return 0, "", protocolErr(CloseProtocolError, "close code %d may not be sent", code)
	}
	if !utf8.Valid(p[2:]) {
		return 0, "", protocolErr(CloseProtocolError, "a close reason that is not UTF-8")
	}
	return code, string(p[2:]), nil
}

// validCloseCode reports whether code may appear in a Close frame (RFC 6455
// §7.4.1, §7.4.2, and the IANA registry's 1012–1014).
func validCloseCode(code int) bool {
	switch {
	case code >= 1000 && code <= 1003, code >= 1007 && code <= 1014:
		return true
	case code >= 3000 && code <= 4999:
		return true
	}
	return false
}
