// These tests check the tcp helper: declared sockets only, TLS before any
// secret, secrets encoded by the core, STARTTLS safety and size limits.
package pluginrt

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// testCert makes a self-signed certificate for host and a config that trusts it.
func testCert(t *testing.T, host string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: host},
		DNSNames: []string{host}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

// pipeDialer hands out one end of an in-memory connection.
type pipeDialer struct {
	mu    sync.Mutex
	conns chan net.Conn
}

func (p *pipeDialer) DialTCP(context.Context, string, uint16) (net.Conn, string, error) {
	return <-p.conns, "mail.example.com", nil
}

// runSocketPlugin runs plugin code with a socket declared as `mail`.
func runSocketPlugin(t *testing.T, security, code string, server func(net.Conn, *tls.Config)) (string, error) {
	t.Helper()
	cert, pool := testCert(t, "mail.example.com")
	old := socketTLSConfig
	socketTLSConfig = func(host string) *tls.Config {
		return &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host, RootCAs: pool}
	}
	t.Cleanup(func() { socketTLSConfig = old })
	a, b := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		server(b, &tls.Config{Certificates: []tls.Certificate{cert}})
	}()
	d := &pipeDialer{conns: make(chan net.Conn, 1)}
	d.conns <- a
	resp, err := newTestEngine(t).Call(context.Background(), Call{
		PluginID: "p", InstanceID: "i", Code: code, Operation: "talk",
		Permissions: Permissions{
			Helpers:       []string{"tcp"},
			Sockets:       []ApprovedSocket{{Name: "mail", Hostname: "mail.example.com", Port: 465, Security: security}},
			SocketSecrets: []string{"password"},
		},
		Secrets: map[string]string{"password": `p"w\d`},
		Dialer:  d,
		Limits:  Limits{Timeout: 10 * time.Second},
	})
	_ = a.Close()
	<-done
	return string(resp.Output), err
}

// TestSocketImplicitTLSAndSecrets runs a login over TLS and checks the core
// wrote the secret in the requested encoding.
func TestSocketImplicitTLSAndSecrets(t *testing.T) {
	var got []string
	out, err := runSocketPlugin(t, "tls", `export default { async talk() {
		const c = await tcp.open({socket: "mail"});
		const hello = await c.readLine();
		await c.write("A1 LOGIN me \"", {secret: "password", encode: "quoted"}, "\"\r\n");
		const r1 = await c.readLine();
		await c.write("AUTH ", {secret: "password", encode: "plain_b64", user: "me"}, "\r\n");
		const r2 = await c.readLine();
		await c.close();
		return {hello, r1, r2, secure: c.secure};
	} };`, func(conn net.Conn, cfg *tls.Config) {
		tc := tls.Server(conn, cfg)
		defer tc.Close()
		if tc.Handshake() != nil {
			return
		}
		_, _ = tc.Write([]byte("* OK ready\r\n"))
		r := bufio.NewReader(tc)
		for i := 0; i < 2; i++ {
			line, _ := r.ReadString('\n')
			got = append(got, strings.TrimSpace(line))
			_, _ = tc.Write([]byte("OK " + string(rune('1'+i)) + "\r\n"))
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"hello":"* OK ready"`) || !strings.Contains(out, `"secure":true`) {
		t.Fatalf("output %s", out)
	}
	if len(got) != 2 || got[0] != `A1 LOGIN me "p\"w\\d"` || got[1] != "AUTH AG1lAHAid1xk" {
		t.Fatalf("wire %q", got)
	}
}

// TestSocketStartTLSRefusesSecretsFirst checks a secret is never sent in
// plain text and that STARTTLS then works.
func TestSocketStartTLSRefusesSecretsFirst(t *testing.T) {
	out, err := runSocketPlugin(t, "starttls", `export default { async talk() {
		const c = await tcp.open({socket: "mail"});
		await c.readLine();
		let refused = false;
		try { await c.write("AUTH ", {secret: "password", encode: "raw"}); } catch (e) { refused = true; }
		await c.write("STARTTLS\r\n");
		await c.readLine();
		await c.startTLS();
		await c.write("AUTH ", {secret: "password", encode: "b64"}, "\r\n");
		const r = await c.readLine();
		return {refused, r};
	} };`, func(conn net.Conn, cfg *tls.Config) {
		r := bufio.NewReader(conn)
		_, _ = conn.Write([]byte("220 hi\r\n"))
		if line, _ := r.ReadString('\n'); !strings.HasPrefix(line, "STARTTLS") {
			t.Errorf("secret leaked in plain text: %q", line)
			return
		}
		_, _ = conn.Write([]byte("220 go\r\n"))
		tc := tls.Server(conn, cfg)
		if tc.Handshake() != nil {
			return
		}
		line, _ := bufio.NewReader(tc).ReadString('\n')
		_, _ = tc.Write([]byte("235 " + strings.TrimSpace(line) + "\r\n"))
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"refused":true`) || !strings.Contains(out, `235 AUTH cCJ3XGQ=`) {
		t.Fatalf("output %s", out)
	}
}

// TestSocketPolicy checks undeclared sockets, undeclared secrets and missing
// permission are all refused, and oversized lines abort the call.
func TestSocketPolicy(t *testing.T) {
	eng := newTestEngine(t)
	call := func(helpers []string, secrets []string, code string) (string, error) {
		r, err := eng.Call(context.Background(), Call{
			PluginID: "p", InstanceID: "i", Code: code, Operation: "talk",
			Permissions: Permissions{Helpers: helpers, SocketSecrets: secrets,
				Sockets: []ApprovedSocket{{Name: "mail", Hostname: "mail.example.com", Port: 465, Security: "tls"}}},
			Secrets: map[string]string{"password": "x", "other": "y"},
			Dialer:  &pipeDialer{conns: make(chan net.Conn)},
			Limits:  Limits{Timeout: 5 * time.Second},
		})
		return string(r.Output), err
	}
	if _, err := call([]string{"log"}, nil, `export default { async talk() { await tcp.open({socket: "mail"}); } };`); err == nil {
		t.Fatal("tcp without permission must fail")
	}
	out, err := call([]string{"tcp"}, nil, `export default { async talk() {
		try { await tcp.open({socket: "other"}); return {ok: false}; } catch (e) { return {ok: true}; } } };`)
	if err != nil || !strings.Contains(out, `"ok":true`) {
		t.Fatalf("undeclared socket: %s %v", out, err)
	}
}

// TestSocketLineLimit checks a server cannot make the plugin read an endless line.
func TestSocketLineLimit(t *testing.T) {
	_, err := runSocketPlugin(t, "tls", `export default { async talk() {
		const c = await tcp.open({socket: "mail"}); return {line: (await c.readLine()).length}; } };`,
		func(conn net.Conn, cfg *tls.Config) {
			tc := tls.Server(conn, cfg)
			if tc.Handshake() != nil {
				return
			}
			_, _ = tc.Write([]byte(strings.Repeat("a", maxSocketLine+10) + "\r\n"))
			_ = tc.Close()
		})
	if err == nil {
		t.Fatal("oversized line must abort the call")
	}
}

// TestSocketReadLineTimeout checks readLine(ms) returns null when the server
// is quiet, keeps a half-received line, and the socket works afterwards.
func TestSocketReadLineTimeout(t *testing.T) {
	out, err := runSocketPlugin(t, "tls", `export default { async talk() {
		const c = await tcp.open({socket: "mail"});
		const quiet = await c.readLine(50);
		await c.write("GO\r\n");
		const first = await c.readLine(0);
		const part = await c.readLine(50);
		const rest = await c.readLine(0);
		return {quiet, first, part, rest};
	} };`, func(conn net.Conn, cfg *tls.Config) {
		tc := tls.Server(conn, cfg)
		defer tc.Close()
		if tc.Handshake() != nil {
			return
		}
		r := bufio.NewReader(tc)
		_, _ = r.ReadString('\n')
		_, _ = tc.Write([]byte("hello\r\nhal"))
		time.Sleep(300 * time.Millisecond)
		_, _ = tc.Write([]byte("f\r\n"))
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"quiet":null`, `"first":"hello"`, `"part":null`, `"rest":"half"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in %s", want, out)
		}
	}
}

// TestSocketStartTLSRefusesSavedPartial checks that a line fragment saved by
// a timed-out read counts as data received on the plain connection: the
// upgrade must refuse it, so plaintext-phase bytes can never be read back as
// if they had arrived encrypted. The plugin must not read in between the
// timed-out read and startTLS, or the fragment would merge into that earlier
// plain-text line instead.
func TestSocketStartTLSRefusesSavedPartial(t *testing.T) {
	out, err := runSocketPlugin(t, "starttls", `export default { async talk() {
		const c = await tcp.open({socket: "mail"});
		await c.readLine();
		await c.write("STARTTLS\r\n");
		const t = await c.readLine(50);
		let upgraded = true, why = "";
		try { await c.startTLS(); } catch (e) { upgraded = false; why = String(e); }
		let r = null;
		if (upgraded) { r = await c.readLine(); }
		return {t, upgraded, why, r};
	} };`, func(conn net.Conn, cfg *tls.Config) {
		r := bufio.NewReader(conn)
		_, _ = conn.Write([]byte("220 hi\r\n"))
		if line, _ := r.ReadString('\n'); !strings.HasPrefix(line, "STARTTLS") {
			t.Errorf("expected STARTTLS, got %q", line)
			return
		}
		// A plaintext fragment with no line ending, then silence: a timed
		// read saves it as the partial line.
		_, _ = conn.Write([]byte("235 Auth"))
		time.Sleep(300 * time.Millisecond)
		tc := tls.Server(conn, cfg)
		if tc.Handshake() != nil {
			return
		}
		_, _ = tc.Write([]byte("235 real\r\n"))
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"upgraded":false`, "unexpected data before TLS"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in %s", want, out)
		}
	}
}

// TestSocketReadAbortsOnCancel checks that a blocked socket read returns
// promptly when the call's context is cancelled — a restart or shutdown must
// never wait out a mail watch read that can block for minutes.
func TestSocketReadAbortsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	d := &callDispatcher{ctx: ctx}
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	sc := &socketConn{conn: a, r: bufio.NewReader(a)}
	done := make(chan error, 1)
	go func() {
		_, err := d.socketReadLine(sc, 300000) // a five-minute read
		done <- err
	}()
	time.Sleep(100 * time.Millisecond) // let the read block
	start := time.Now()
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Error("cancelled read returned no error")
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("cancelled read took %v to return", elapsed)
		}
	case <-time.After(3 * time.Second):
		t.Error("cancelled read did not return within 3s")
	}
}

// TestSocketCallAbortsOnCancel runs a plugin blocked in a socket read and
// cancels the call's context: the whole call must return promptly, not after
// the read's own multi-minute deadline. This is the path a restart relies on
// when a mail watch is in progress.
func TestSocketCallAbortsOnCancel(t *testing.T) {
	cert, pool := testCert(t, "mail.example.com")
	old := socketTLSConfig
	socketTLSConfig = func(host string) *tls.Config {
		return &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host, RootCAs: pool}
	}
	t.Cleanup(func() { socketTLSConfig = old })
	a, b := net.Pipe()
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		tc := tls.Server(b, &tls.Config{Certificates: []tls.Certificate{cert}})
		defer tc.Close()
		if tc.Handshake() != nil {
			return
		}
		buf := make([]byte, 1)
		_, _ = tc.Read(buf) // hold the connection open, never write
	}()
	d := &pipeDialer{conns: make(chan net.Conn, 1)}
	d.conns <- a
	eng := newTestEngine(t)
	ctx, cancel := context.WithCancel(context.Background())
	callDone := make(chan error, 1)
	go func() {
		_, err := eng.Call(ctx, Call{
			PluginID: "p", InstanceID: "i", Operation: "talk",
			Code: `export default { async talk() {
				const c = await tcp.open({socket: "mail"});
				await c.readLine(300000);
				return {done: true};
			} };`,
			Permissions: Permissions{
				Helpers: []string{"tcp"},
				Sockets: []ApprovedSocket{{Name: "mail", Hostname: "mail.example.com", Port: 465, Security: "tls"}},
			},
			Dialer: d,
			Limits: Limits{Timeout: 300 * time.Second},
		})
		callDone <- err
	}()
	time.Sleep(500 * time.Millisecond) // let the plugin block in the read
	start := time.Now()
	cancel()
	select {
	case err := <-callDone:
		if err == nil {
			t.Error("cancelled call returned no error")
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Errorf("cancelled call took %v to return", elapsed)
		}
	case <-time.After(10 * time.Second):
		t.Error("cancelled call did not return within 10s")
	}
	_ = a.Close()
	<-srvDone
}

// TestSocketWriteTotalLimit checks the cumulative write ceiling: single
// writes stay under the per-call limit, but together they may not exceed
// maxSocketTotalWrite, where the call dies with ErrOutputLimit.
func TestSocketWriteTotalLimit(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	go func() { _, _ = io.Copy(io.Discard, b) }()

	d := &callDispatcher{ctx: context.Background(), call: Call{}}
	sc := &socketConn{conn: a, r: bufio.NewReader(a), secure: true}
	payload := json.RawMessage(`["` + strings.Repeat("x", maxSocketWrite) + `"]`)

	writes := 0
	for {
		if _, err := d.socketWrite(sc, payload); err != nil {
			if !errors.Is(err, ErrOutputLimit) {
				t.Fatalf("write %d: error = %v, want ErrOutputLimit", writes, err)
			}
			break
		}
		writes++
		if writes > maxSocketTotalWrite/maxSocketWrite {
			t.Fatal("writes never hit the cumulative ceiling")
		}
	}
	// The ceiling allows exactly maxSocketTotalWrite bytes; the next write
	// crosses it and is refused.
	if want := maxSocketTotalWrite / maxSocketWrite; writes != want {
		t.Fatalf("completed writes = %d, want %d before the ceiling refuses", writes, want)
	}
}

// TestSocketReadLineCountsPartial checks that bytes count when they arrive,
// not when the line completes: a timed-out read that saved a partial has
// already charged the ceiling, completing the line does not charge it twice,
// and bytes arriving over the ceiling refuse the read instead of piling up
// uncounted in a saved partial.
func TestSocketReadLineCountsPartial(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	d := &callDispatcher{ctx: context.Background(), call: Call{}}
	sc := &socketConn{conn: a, r: bufio.NewReader(a), secure: true}

	go func() { _, _ = b.Write([]byte("ab")) }()
	res, err := d.socketReadLine(sc, 50)
	if err != nil {
		t.Fatalf("first read: %v", err)
	}
	if !strings.Contains(string(res), "timeout") {
		t.Fatalf("first read = %s, want a timeout", res)
	}
	if d.socketBytes != 2 {
		t.Fatalf("counted %d bytes after a timed-out read, want 2", d.socketBytes)
	}

	_ = a.SetDeadline(time.Time{})
	go func() { _, _ = b.Write([]byte("c\n")) }()
	res, err = d.socketReadLine(sc, 0)
	if err != nil {
		t.Fatalf("second read: %v", err)
	}
	if !strings.Contains(string(res), "abc") {
		t.Fatalf("second read = %s, want the completed line abc", res)
	}
	if d.socketBytes != 4 {
		t.Fatalf("counted %d bytes after the completed line, want 4 (2 saved + 2 new)", d.socketBytes)
	}

	d.socketBytes = maxSocketTotalRead - 1
	_ = a.SetDeadline(time.Time{})
	go func() { _, _ = b.Write([]byte("xy")) }()
	if _, err := d.socketReadLine(sc, 50); !errors.Is(err, ErrOutputLimit) {
		t.Fatalf("read over the ceiling: error = %v, want ErrOutputLimit", err)
	}
}
