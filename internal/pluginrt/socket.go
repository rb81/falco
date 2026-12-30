// This file implements the tcp helper: bounded, TLS-only text sockets for
// plugins that speak line protocols such as mail protocols.
//
// A plugin may only open sockets its metadata declares, by name. The core
// decides the host, port and security mode, dials through the same egress
// rules as HTTP (public addresses only unless the user allowed private
// networks) and refuses to send any secret before TLS is active. Secrets are
// written by name and encoded here, so the plugin never sees them.
package pluginrt

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"falco/internal/httpegress"
)

// Limits for the tcp helper.
const (
	maxOpenSockets     = 2
	maxSocketOps       = 1024
	maxSocketLine      = 16 << 10
	maxSocketRead      = 1 << 20
	maxSocketWrite     = 4 << 20
	maxSocketTotalRead = 16 << 20
	// maxSocketTotalWrite bounds cumulative socket writes per call. It sits
	// above the read ceiling because writes carry base64 attachment slices
	// (a third larger than the binary) and mail uploads are legitimately
	// large; it still bounds a call far below the per-call limit times the
	// operation limit, which would otherwise allow gigabytes of writes.
	maxSocketTotalWrite = 64 << 20
)

// socketConn is one open connection owned by a plugin call.
type socketConn struct {
	conn     net.Conn
	r        *bufio.Reader
	host     string
	security string
	secure   bool
	// partial holds the start of a line interrupted by a read timeout.
	partial []byte
}

// handleSocket runs one tcp.* operation. The first return value is the JSON
// reply, the second a plugin-catchable error message and the third an
// uncatchable limit error.
func (d *callDispatcher) handleSocket(op string, payload []byte) ([]byte, string, error) {
	if !d.allowed["tcp"] {
		return nil, ErrPermissionDenied.Error(), nil
	}
	d.mu.Lock()
	d.socketOps++
	over := d.socketOps > maxSocketOps
	d.mu.Unlock()
	if over {
		return nil, "", ErrHelperLimit
	}
	res, err := d.socketOp(op, payload)
	if errors.Is(err, ErrOutputLimit) || errors.Is(err, ErrTimeout) {
		return nil, "", err
	}
	if err != nil {
		if d.ctx.Err() != nil {
			return nil, "", ErrTimeout
		}
		return nil, err.Error(), nil
	}
	return res, "", nil
}

// socketOp dispatches the operation after the common checks.
func (d *callDispatcher) socketOp(op string, payload []byte) ([]byte, error) {
	var arg struct {
		Socket string `json:"socket"`
		ID     string `json:"id"`
		N      int    `json:"n"`
		// TimeoutMS, for read_line, gives up waiting after that long.
		TimeoutMS int `json:"timeout_ms"`
		// Binary, for read, returns one character per byte (0-255) so bytes
		// that are not valid UTF-8 survive.
		Binary bool            `json:"binary"`
		Parts  json.RawMessage `json:"parts"`
	}
	if err := json.Unmarshal(payload, &arg); err != nil {
		return nil, ErrInvalidCall
	}
	if op == "tcp.open" {
		return d.socketOpen(arg.Socket)
	}
	d.mu.Lock()
	sc := d.sockets[arg.ID]
	d.mu.Unlock()
	if sc == nil {
		return nil, ErrInvalidCall
	}
	// Every call starts from the call's own deadline, clearing any short
	// wait left by an earlier read_line with a timeout.
	dl, _ := d.ctx.Deadline()
	_ = sc.conn.SetDeadline(dl)
	switch op {
	case "tcp.read_line":
		return d.socketReadLine(sc, arg.TimeoutMS)
	case "tcp.read":
		return d.socketRead(sc, arg.N, arg.Binary)
	case "tcp.write":
		return d.socketWrite(sc, arg.Parts)
	case "tcp.start_tls":
		return d.socketStartTLS(sc)
	case "tcp.close":
		d.mu.Lock()
		delete(d.sockets, arg.ID)
		d.mu.Unlock()
		_ = sc.conn.Close()
		return []byte(`{"ok":true}`), nil
	}
	return nil, ErrPermissionDenied
}

// socketOpen connects to a declared socket by name.
func (d *callDispatcher) socketOpen(name string) ([]byte, error) {
	var sock *ApprovedSocket
	for i := range d.call.Permissions.Sockets {
		if d.call.Permissions.Sockets[i].Name == name {
			sock = &d.call.Permissions.Sockets[i]
		}
	}
	if sock == nil || (sock.Security != "tls" && sock.Security != "starttls") {
		return nil, ErrPermissionDenied
	}
	d.mu.Lock()
	full := len(d.sockets) >= maxOpenSockets
	d.mu.Unlock()
	if full {
		return nil, ErrHelperLimit
	}
	dialer := d.dialer
	if dialer == nil {
		client, err := httpegress.NewWithOptions(
			[]httpegress.Destination{{Hostname: sock.Hostname, Port: sock.Port}},
			httpegress.Options{AllowPrivate: sock.AllowPrivate})
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrPermissionDenied, err)
		}
		dialer = client
	}
	conn, host, err := dialer.DialTCP(d.ctx, sock.Hostname, sock.Port)
	if err != nil {
		return nil, err
	}
	sc := &socketConn{conn: conn, host: host, security: sock.Security}
	if sock.Security == "tls" {
		if err := sc.upgrade(d.ctx); err != nil {
			_ = conn.Close()
			return nil, err
		}
	} else {
		sc.r = bufio.NewReaderSize(conn, 4096)
	}
	d.mu.Lock()
	d.nextSocketID++
	id := "socket-" + strconv.Itoa(d.nextSocketID)
	d.sockets[id] = sc
	d.mu.Unlock()
	return json.Marshal(map[string]any{"id": id, "secure": sc.secure})
}

// socketTLSConfig is replaced by tests to trust a test certificate.
var socketTLSConfig = func(host string) *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
}

// upgrade runs the TLS handshake and switches reading to the encrypted stream.
func (sc *socketConn) upgrade(ctx context.Context) error {
	tc := tls.Client(sc.conn, socketTLSConfig(sc.host))
	hctx, cancel := context.WithTimeout(ctx, httpegress.Timeout)
	defer cancel()
	if err := tc.HandshakeContext(hctx); err != nil {
		// A server that answers in plain text is on a port that expects the
		// connection to start unencrypted, so say what to change.
		var rh tls.RecordHeaderError
		if errors.As(err, &rh) {
			return fmt.Errorf("tls handshake failed: the server did not answer with TLS on this port; try the other connection security setting or port (%w)", err)
		}
		return fmt.Errorf("tls handshake failed: %w", err)
	}
	sc.conn = tc
	sc.r = bufio.NewReaderSize(tc, 4096)
	sc.secure = true
	return nil
}

// socketStartTLS upgrades a "starttls" socket. Data already received from the
// plain connection must be empty — both what still sits in the reader and a
// line fragment a timed-out read saved — otherwise a network attacker could
// inject commands that would be read as if they were encrypted.
func (d *callDispatcher) socketStartTLS(sc *socketConn) ([]byte, error) {
	if sc.security != "starttls" || sc.secure {
		return nil, ErrInvalidCall
	}
	if sc.r.Buffered() != 0 || len(sc.partial) != 0 {
		return nil, errors.New("unexpected data before TLS")
	}
	if err := sc.upgrade(d.ctx); err != nil {
		return nil, err
	}
	return []byte(`{"secure":true}`), nil
}

// addRead counts bytes read from sockets against the per-call ceiling.
func (d *callDispatcher) addRead(n int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.socketBytes += n
	if d.socketBytes > maxSocketTotalRead {
		return ErrOutputLimit
	}
	return nil
}

// addWrite counts bytes written to sockets against the per-call ceiling.
func (d *callDispatcher) addWrite(n int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.socketWritten += n
	if d.socketWritten > maxSocketTotalWrite {
		return ErrOutputLimit
	}
	return nil
}

// interruptOnCancel forces a blocked read to return when the call's context
// is cancelled: a watcher sets the read deadline to now, so a restart or
// shutdown never waits out a socket read (a mail watch can block for
// minutes). The returned function stops the watcher; the read itself reports
// the cancellation through the usual ctx check.
func (d *callDispatcher) interruptOnCancel(sc *socketConn) func() {
	stop := make(chan struct{})
	go func() {
		select {
		case <-d.ctx.Done():
			_ = sc.conn.SetReadDeadline(time.Now())
		case <-stop:
		}
	}()
	return func() { close(stop) }
}

// socketReadLine reads one line, without its line ending, up to maxSocketLine.
func (d *callDispatcher) socketReadLine(sc *socketConn, timeoutMS int) ([]byte, error) {
	stopWatch := d.interruptOnCancel(sc)
	defer stopWatch()
	line := sc.partial
	sc.partial = nil
	if timeoutMS > 0 {
		// A short wait lets a plugin watch for news (such as a server push) and give
		// up in time; it can never extend the whole call's own deadline.
		wait := time.Now().Add(time.Duration(min(timeoutMS, 300_000)) * time.Millisecond)
		if dl, ok := d.ctx.Deadline(); !ok || wait.Before(dl) {
			_ = sc.conn.SetReadDeadline(wait)
		}
	}
	for {
		chunk, err := sc.r.ReadSlice('\n')
		// Count each chunk as it arrives, not the line at the end: bytes a
		// timed-out read saved in sc.partial were already counted when they
		// were read, and a line the plugin abandons must not go uncounted.
		if len(chunk) > 0 {
			if err := d.addRead(len(chunk)); err != nil {
				return nil, err
			}
		}
		line = append(line, chunk...)
		if len(line) > maxSocketLine {
			return nil, ErrOutputLimit
		}
		if err == nil {
			break
		}
		var ne net.Error
		if timeoutMS > 0 && errors.As(err, &ne) && ne.Timeout() && d.ctx.Err() == nil {
			sc.partial = line
			return []byte(`{"timeout":true}`), nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, fmt.Errorf("read: %w", err)
		}
	}
	text := strings.TrimRight(string(line), "\r\n")
	return json.Marshal(map[string]string{"line": strings.ToValidUTF8(text, "\uFFFD")})
}

// socketRead reads exactly n bytes (for example a length-prefixed block).
func (d *callDispatcher) socketRead(sc *socketConn, n int, binary bool) ([]byte, error) {
	if n < 0 || n > maxSocketRead {
		return nil, ErrOutputLimit
	}
	stopWatch := d.interruptOnCancel(sc)
	defer stopWatch()
	buf := make([]byte, n)
	if _, err := io.ReadFull(sc.r, buf); err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}
	if err := d.addRead(n); err != nil {
		return nil, err
	}
	if binary {
		runes := make([]rune, len(buf))
		for i, b := range buf {
			runes[i] = rune(b)
		}
		return json.Marshal(map[string]string{"data": string(runes)})
	}
	return json.Marshal(map[string]string{"data": strings.ToValidUTF8(string(buf), "\uFFFD")})
}

// socketWrite sends text, secrets and approved attachment slices over a socket.
// Non-text parts require TLS; attachment bytes never enter the JavaScript heap.
func (d *callDispatcher) socketWrite(sc *socketConn, raw json.RawMessage) ([]byte, error) {
	var parts []json.RawMessage
	if err := json.Unmarshal(raw, &parts); err != nil || len(parts) == 0 || len(parts) > 32 {
		return nil, ErrInvalidCall
	}
	var out []byte
	for _, p := range parts {
		var text string
		if json.Unmarshal(p, &text) == nil {
			if !utf8.ValidString(text) {
				return nil, ErrInvalidCall
			}
			out = append(out, text...)
		} else {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(p, &fields); err != nil {
				return nil, ErrInvalidCall
			}
			var b []byte
			var err error
			if _, attachment := fields["attachment"]; attachment {
				b, err = d.attachmentPart(sc, p)
			} else {
				b, err = d.secretPart(sc, p)
			}
			if err != nil {
				return nil, err
			}
			out = append(out, b...)
		}
		if len(out) > maxSocketWrite {
			return nil, ErrOutputLimit
		}
	}
	n, err := sc.conn.Write(out)
	if err != nil {
		return nil, fmt.Errorf("write: %w", err)
	}
	if n != len(out) {
		return nil, fmt.Errorf("write: %w", io.ErrShortWrite)
	}
	if err := d.addWrite(n); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]int{"written": len(out)})
}

// attachmentPart encodes one approved slice as RFC 2045 base64 lines.
func (d *callDispatcher) attachmentPart(sc *socketConn, raw json.RawMessage) ([]byte, error) {
	var ref struct {
		Attachment string `json:"attachment"`
		Offset     int    `json:"offset"`
		Length     int    `json:"length"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ref); err != nil || ref.Attachment == "" || ref.Offset < 0 ||
		ref.Length < 1 || ref.Length > 57*1024 || ref.Offset%57 != 0 {
		return nil, ErrInvalidCall
	}
	if !sc.secure {
		return nil, fmt.Errorf("%w: attachments are only sent over TLS", ErrPermissionDenied)
	}
	data, ok := d.call.AttachmentData[ref.Attachment]
	if !ok {
		return nil, ErrPermissionDenied
	}
	if ref.Offset > len(data) || ref.Length > len(data)-ref.Offset ||
		(ref.Offset+ref.Length < len(data) && ref.Length%57 != 0) {
		return nil, ErrInvalidCall
	}
	encoded := base64.StdEncoding.EncodeToString(data[ref.Offset : ref.Offset+ref.Length])
	out := make([]byte, 0, len(encoded)+(len(encoded)+75)/76*2)
	for len(encoded) > 0 {
		n := min(76, len(encoded))
		out = append(out, encoded[:n]...)
		out = append(out, '\r', '\n')
		encoded = encoded[n:]
	}
	return out, nil
}

// secretPart encodes one secret reference. Encodings: "raw" (as is), "quoted"
// (escaped for a quoted string), "b64" (base64) and "plain_b64" (base64 of
// NUL user NUL secret, for SASL PLAIN).
func (d *callDispatcher) secretPart(sc *socketConn, raw json.RawMessage) ([]byte, error) {
	var ref struct {
		Secret string `json:"secret"`
		Encode string `json:"encode"`
		User   string `json:"user"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ref); err != nil || ref.Secret == "" {
		return nil, ErrInvalidCall
	}
	if !sc.secure {
		return nil, fmt.Errorf("%w: secrets are only sent over TLS", ErrPermissionDenied)
	}
	if !slices.Contains(d.call.Permissions.SocketSecrets, ref.Secret) {
		return nil, ErrPermissionDenied
	}
	value, ok := d.call.Secrets[ref.Secret]
	if !ok || value == "" || strings.ContainsAny(value, "\r\n\x00") || strings.ContainsAny(ref.User, "\r\n\x00") {
		return nil, ErrPermissionDenied
	}
	switch ref.Encode {
	case "raw":
		return []byte(value), nil
	case "quoted":
		return []byte(strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value)), nil
	case "b64":
		return []byte(base64.StdEncoding.EncodeToString([]byte(value))), nil
	case "plain_b64":
		return []byte(base64.StdEncoding.EncodeToString([]byte("\x00" + ref.User + "\x00" + value))), nil
	}
	return nil, ErrInvalidCall
}

// Compile-time check that the egress client can dial for the helper.
var _ SocketDialer = (*httpegress.Client)(nil)
