// Tests for the command's proxy and direct-listener startup checks.
package main

import (
	"net/netip"
	"strings"
	"testing"
)

// TestRejectListenerFlags checks the startup diagnostics for incompatible flags.
func TestRejectListenerFlags(t *testing.T) {
	for _, tc := range []struct {
		name string
		args string
		want string
	}{
		{"non-loopback without TLS", "-listen=0.0.0.0:8484", "listening beyond loopback requires -tls-cert and -tls-key"},
		{"non-loopback TLS without origin", "-listen=0.0.0.0:8484 -tls-cert=cert -tls-key=key", "listening beyond loopback requires an explicit https -origin"},
		{"direct TLS key missing", "-tls-cert=cert", "-tls-cert and -tls-key must be given together"},
		{"proxy without origin on loopback", "-behind-proxy", "-behind-proxy requires an explicit https -origin"},
		{"proxy without origin off loopback", "-behind-proxy -listen=0.0.0.0:8484", "-behind-proxy requires an explicit https -origin"},
		{"proxy with HTTP origin", "-behind-proxy -origin=http://localhost", "-behind-proxy requires an explicit https -origin"},
		{"proxy with both TLS files", "-behind-proxy -origin=https://falco.example -tls-cert=cert -tls-key=key", "-behind-proxy cannot be used with -tls-cert or -tls-key"},
		{"proxy with cert", "-behind-proxy -origin=https://falco.example -tls-cert=cert", "-behind-proxy cannot be used with -tls-cert or -tls-key"},
		{"proxy with key", "-behind-proxy -origin=https://falco.example -tls-key=key", "-behind-proxy cannot be used with -tls-cert or -tls-key"},
		{"proxy IP without proxy mode", "-proxy-ip=192.0.2.10", "-proxy-ip requires -behind-proxy"},
		{"proxy IP is not a single address", "-behind-proxy -origin=https://falco.example -proxy-ip=192.0.2.0/24", "-proxy-ip must be a single unicast IP address without a zone"},
		{"proxy IP is wildcard", "-behind-proxy -origin=https://falco.example -proxy-ip=0.0.0.0", "-proxy-ip must be a single unicast IP address without a zone"},
		{"proxy listen is malformed", "-behind-proxy -origin=https://falco.example -listen=0.0.0.0", `-listen "0.0.0.0" must look like host:port, for example 127.0.0.1:8484`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := run(strings.Fields(tc.args))
			if err == nil || err.Error() != tc.want {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

// TestProxyPeerFlag accepts an explicit IP, including IPv4-mapped IPv6 spelling.
func TestProxyPeerFlag(t *testing.T) {
	peer, err := validateProxyFlags(true, "https://falco.example", "", "", "::ffff:192.0.2.10")
	if err != nil || peer != netip.MustParseAddr("192.0.2.10") {
		t.Fatalf("got %v, %v; want 192.0.2.10", peer, err)
	}
}
