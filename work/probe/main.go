// probe is a throwaway measurement tool for the slack-bot-mcp design phase.
// It is not part of the product. It never prints a token.
//
//	go run . call <bot|app> <method> [key=value ...]
//	go run . socket [-dur 10m] [-ack=true] [-reconnect=true] [-debug-reconnects] [-name A] [-log file.jsonl]
//
// Tokens come from ~/.config/sbm-probe/tokens.env (mode 0600):
// BOT_TOKEN, APP_TOKEN, CHANNEL.
package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		fatal("usage: probe call|socket ...")
	}
	tok, err := loadTokens()
	if err != nil {
		fatal(err.Error())
	}
	switch os.Args[1] {
	case "call":
		if len(os.Args) < 4 {
			fatal("usage: probe call <bot|app> <method> [key=value ...]")
		}
		os.Exit(call(tok, os.Args[2], os.Args[3], os.Args[4:]))
	case "socket":
		os.Exit(socket(tok, os.Args[2:]))
	default:
		fatal("unknown command " + os.Args[1])
	}
}

func fatal(s string) {
	fmt.Fprintln(os.Stderr, "probe:", s)
	os.Exit(2)
}

func loadTokens() (map[string]string, error) {
	home, _ := os.UserHomeDir()
	p := filepath.Join(home, ".config", "sbm-probe", "tokens.env")
	fi, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s: mode %o is wider than 0600", p, fi.Mode().Perm())
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		m[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return m, nil
}

func tokenFor(tok map[string]string, who string) string {
	switch who {
	case "bot":
		return tok["BOT_TOKEN"]
	case "app":
		return tok["APP_TOKEN"]
	}
	fatal("who must be bot or app")
	return ""
}

// expand replaces $CHANNEL in values. A value "@file:<path>" is read from
// that file, so a secret such as an action_token never appears on a command line.
func expand(tok map[string]string, v string) string {
	if p, ok := strings.CutPrefix(v, "@file:"); ok {
		b, err := os.ReadFile(p)
		if err != nil {
			fatal(err.Error())
		}
		return strings.TrimSpace(string(b))
	}
	return strings.ReplaceAll(v, "$CHANNEL", tok["CHANNEL"])
}

func call(tok map[string]string, who, method string, kv []string) int {
	form := url.Values{}
	for _, p := range kv {
		k, v, ok := strings.Cut(p, "=")
		if !ok {
			fatal("argument must be key=value: " + p)
		}
		form.Set(k, expand(tok, v))
	}
	req, _ := http.NewRequest("POST", "https://slack.com/api/"+method, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+tokenFor(tok, who))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Println("error:", err)
		return 1
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	fmt.Printf("HTTP %d\n", resp.StatusCode)
	for _, h := range []string{"X-Oauth-Scopes", "X-Accepted-Oauth-Scopes", "Retry-After", "X-Slack-Req-Id"} {
		if v := resp.Header.Get(h); v != "" {
			fmt.Printf("%s: %s\n", h, v)
		}
	}
	var out bytes.Buffer
	if json.Indent(&out, body, "", "  ") == nil {
		fmt.Println(out.String())
	} else {
		fmt.Println(string(body))
	}
	return 0
}

// ---- Socket Mode ----

func socket(tok map[string]string, args []string) int {
	fs := flag.NewFlagSet("socket", flag.ExitOnError)
	dur := fs.Duration("dur", 10*time.Minute, "how long to run")
	ack := fs.Bool("ack", true, "acknowledge envelopes")
	reconnect := fs.Bool("reconnect", true, "reconnect after a disconnect")
	debugRe := fs.Bool("debug-reconnects", false, "append debug_reconnects=true (short-lived connections)")
	name := fs.String("name", "A", "label for this connection in the log")
	logPath := fs.String("log", "", "append received frames to this JSONL file")
	fs.Parse(args)

	var logf *os.File
	if *logPath != "" {
		f, err := os.OpenFile(*logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			fatal(err.Error())
		}
		defer f.Close()
		logf = f
	}
	record := func(kind string, payload json.RawMessage) {
		line, _ := json.Marshal(map[string]any{
			"at": time.Now().UTC().Format(time.RFC3339Nano), "conn": *name, "kind": kind, "frame": payload,
		})
		fmt.Println(string(line))
		if logf != nil {
			logf.Write(append(line, '\n'))
		}
	}
	note := func(s string) {
		b, _ := json.Marshal(s)
		record("note", b)
	}

	deadline := time.Now().Add(*dur)
	for time.Now().Before(deadline) {
		wsURL, err := openConnection(tok["APP_TOKEN"])
		if err != nil {
			note("apps.connections.open: " + err.Error())
			return 1
		}
		if *debugRe {
			wsURL += "&debug_reconnects=true"
		}
		c, err := dial(wsURL)
		if err != nil {
			note("dial: " + err.Error())
			return 1
		}
		note("connected")
		reason := serve(c, deadline, *ack, record)
		c.close()
		note("disconnected: " + reason)
		if !*reconnect {
			break
		}
	}
	return 0
}

func openConnection(appToken string) (string, error) {
	req, _ := http.NewRequest("POST", "https://slack.com/api/apps.connections.open", nil)
	req.Header.Set("Authorization", "Bearer "+appToken)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var r struct {
		OK    bool   `json:"ok"`
		URL   string `json:"url"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return "", err
	}
	if !r.OK {
		return "", errors.New(r.Error)
	}
	return r.URL, nil
}

// serve reads frames until a disconnect envelope, an error or the deadline.
func serve(c *wsConn, deadline time.Time, ack bool, record func(string, json.RawMessage)) string {
	for {
		c.conn.SetReadDeadline(deadline)
		msg, err := c.readMessage()
		if err != nil {
			return err.Error()
		}
		var env struct {
			Type       string `json:"type"`
			EnvelopeID string `json:"envelope_id"`
			Reason     string `json:"reason"`
		}
		json.Unmarshal(msg, &env)
		record("frame", json.RawMessage(msg))
		if env.EnvelopeID != "" && ack {
			b, _ := json.Marshal(map[string]string{"envelope_id": env.EnvelopeID})
			if err := c.writeText(b); err != nil {
				return "ack: " + err.Error()
			}
		}
		if env.Type == "disconnect" && env.Reason != "warning" {
			return "disconnect " + env.Reason
		}
	}
}

// ---- minimal WebSocket client (RFC 6455), enough for a measurement ----

type wsConn struct {
	conn net.Conn
	r    *bufio.Reader
}

func dial(raw string) (*wsConn, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "wss" {
		return nil, fmt.Errorf("scheme %q", u.Scheme)
	}
	host := u.Host
	if u.Port() == "" {
		host += ":443"
	}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 15 * time.Second}, "tcp", host, &tls.Config{ServerName: u.Hostname()})
	if err != nil {
		return nil, err
	}
	keyRaw := make([]byte, 16)
	rand.Read(keyRaw)
	key := base64.StdEncoding.EncodeToString(keyRaw)
	path := u.RequestURI()
	fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", path, u.Hostname(), key)
	r := bufio.NewReader(conn)
	resp, err := http.ReadResponse(r, &http.Request{Method: "GET"})
	if err != nil {
		conn.Close()
		return nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		conn.Close()
		return nil, fmt.Errorf("handshake status %d", resp.StatusCode)
	}
	h := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	if resp.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(h[:]) {
		conn.Close()
		return nil, errors.New("bad Sec-WebSocket-Accept")
	}
	return &wsConn{conn: conn, r: r}, nil
}

func (c *wsConn) close() {
	c.writeFrame(0x8, []byte{0x03, 0xe8}) // 1000 normal closure
	c.conn.Close()
}

func (c *wsConn) readMessage() ([]byte, error) {
	var msg []byte
	for {
		var hdr [2]byte
		if _, err := io.ReadFull(c.r, hdr[:]); err != nil {
			return nil, err
		}
		fin := hdr[0]&0x80 != 0
		op := hdr[0] & 0x0f
		masked := hdr[1]&0x80 != 0
		n := uint64(hdr[1] & 0x7f)
		switch n {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(c.r, b[:]); err != nil {
				return nil, err
			}
			n = uint64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(c.r, b[:]); err != nil {
				return nil, err
			}
			n = binary.BigEndian.Uint64(b[:])
		}
		if n > 16<<20 {
			return nil, fmt.Errorf("frame of %d bytes", n)
		}
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(c.r, mask[:]); err != nil {
				return nil, err
			}
		}
		payload := make([]byte, n)
		if _, err := io.ReadFull(c.r, payload); err != nil {
			return nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i%4]
			}
		}
		switch op {
		case 0x9: // ping
			if err := c.writeFrame(0xA, payload); err != nil {
				return nil, err
			}
			continue
		case 0xA: // pong
			continue
		case 0x8: // close
			code := 0
			if len(payload) >= 2 {
				code = int(binary.BigEndian.Uint16(payload))
			}
			return nil, fmt.Errorf("close frame code %d %q", code, string(payload[min(2, len(payload)):]))
		case 0x1, 0x0:
			msg = append(msg, payload...)
			if fin {
				return msg, nil
			}
		default:
			return nil, fmt.Errorf("opcode %d", op)
		}
	}
}

func (c *wsConn) writeText(b []byte) error { return c.writeFrame(0x1, b) }

func (c *wsConn) writeFrame(op byte, payload []byte) error {
	var buf bytes.Buffer
	buf.WriteByte(0x80 | op)
	n := len(payload)
	switch {
	case n < 126:
		buf.WriteByte(0x80 | byte(n))
	case n < 1<<16:
		buf.WriteByte(0x80 | 126)
		binary.Write(&buf, binary.BigEndian, uint16(n))
	default:
		buf.WriteByte(0x80 | 127)
		binary.Write(&buf, binary.BigEndian, uint64(n))
	}
	var mask [4]byte
	rand.Read(mask[:])
	buf.Write(mask[:])
	for i, b := range payload {
		buf.WriteByte(b ^ mask[i%4])
	}
	c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, err := c.conn.Write(buf.Bytes())
	return err
}
