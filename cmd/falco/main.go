// Command falco runs the Falco application: it opens the data directory,
// assembles all components and serves the web UI until interrupted.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"falco/internal/app"
	"falco/internal/backup"
	"falco/internal/web"
)

// version is the release version of the binary, stamped at build time with
// -ldflags "-X main.version=vX.Y.Z"; development builds report "dev". The web
// layer reports it through GET /api/version and the Settings page shows it.
var version = "dev"

// main parses flags and exits with a non-zero status on failure.
func main() {
	if err := run(os.Args[1:]); err != nil {
		if errors.Is(err, errRestartExit) {
			// A restart was requested from the UI but this process could not
			// re-exec itself; the restart exit code lets a supervisor start it
			// again, and the web UI tells the owner to start it manually.
			fmt.Fprintln(os.Stderr, "falco: restart requested; exiting with the restart code so it can be started again")
			os.Exit(restartExitCode)
		}
		fmt.Fprintln(os.Stderr, "falco:", err)
		os.Exit(1)
	}
}

// run validates the flags, builds the application and serves it until SIGINT
// or SIGTERM, then shuts down gracefully.
func run(args []string) error {
	fs := flag.NewFlagSet("falco", flag.ContinueOnError)
	home, _ := os.UserHomeDir()
	data := fs.String("data", filepath.Join(home, ".local", "share", "falco"), "data directory (database and keys)")
	listen := fs.String("listen", "127.0.0.1:8484", "address to listen on")
	origin := fs.String("origin", "", "public origin of the UI (default: derived from -listen)")
	cert := fs.String("tls-cert", "", "TLS certificate file (required off loopback unless -behind-proxy is set)")
	key := fs.String("tls-key", "", "TLS key file")
	behindProxy := fs.Bool("behind-proxy", false, "serve HTTP behind a trusted TLS-terminating reverse proxy")
	proxyIP := fs.String("proxy-ip", "", "trusted reverse proxy TCP peer IP (default: loopback peers only)")
	embedServer := fs.String("embed-server", "", "path of the llama-server binary for local embeddings (optional)")
	embedSHA := fs.String("embed-server-sha256", "", "SHA-256 the embedding server binary must match (optional)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	peer, err := validateProxyFlags(*behindProxy, *origin, *cert, *key, *proxyIP)
	if err != nil {
		return err
	}
	if (*cert == "") != (*key == "") {
		return errors.New("-tls-cert and -tls-key must be given together")
	}
	if _, port, err := net.SplitHostPort(*listen); err != nil {
		return fmt.Errorf("-listen %q must look like host:port, for example 127.0.0.1:8484", *listen)
	} else if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		return fmt.Errorf("-listen %q has an invalid port %q", *listen, port)
	}
	loopback := web.IsLoopbackAddr(*listen)
	if !loopback && *cert == "" && !*behindProxy {
		return errors.New("listening beyond loopback requires -tls-cert and -tls-key")
	}
	if !loopback && *origin == "" {
		return errors.New("listening beyond loopback requires an explicit https -origin")
	}
	if *origin == "" {
		scheme := "http"
		if *cert != "" {
			scheme = "https"
		}
		*origin = scheme + "://" + *listen
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// restartRequested is set by the web layer's restart endpoint; once the
	// graceful shutdown finishes, the process re-execs itself so a staged
	// restore (or a newer binary) takes effect without a terminal.
	var restartRequested atomic.Bool
	// A staged restore is swapped in before the data directory is opened; the
	// previous data is kept as a rollback copy next to it.
	applied, rollback, err := backup.ApplyStaged(*data, time.Now())
	if errors.Is(err, backup.ErrRestoreRecovered) {
		// The swap failed and was undone; start normally on the previous data
		// and let the owner retry the staged restore deliberately.
		fmt.Fprintf(os.Stderr, "falco: %v\n", err)
	} else if err != nil {
		return err
	} else if applied {
		fmt.Fprintf(os.Stderr, "falco: staged restore applied; previous data kept at %s\n", rollback)
	}
	a, err := app.New(ctx, app.Options{DataDir: *data, Origin: *origin, EmbedServer: *embedServer, EmbedServerSHA256: *embedSHA, Version: version,
		BehindProxy: *behindProxy, ProxyIP: peer,
		Restart: func() { restartRequested.Store(true); stop() }})
	if err != nil {
		return err
	}
	defer a.Close()
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	if *behindProxy {
		fmt.Fprintln(os.Stderr, "Running behind a proxy. TLS is terminated by the proxy. Ensure the proxy is trusted.")
	}
	fmt.Fprintf(os.Stderr, "falco: listening on %s\n", *origin)
	runErr := a.Run(ctx, ln, *cert, *key)
	if restartRequested.Load() {
		// A clean drain closes properly before the re-exec. A stuck drain skips
		// Close: the re-exec replaces the process image and the kernel reclaims
		// everything (SQLite recovers through its journal on the next open).
		if errors.Is(runErr, app.ErrLoopsStuck) {
			fmt.Fprintf(os.Stderr, "falco: %v; re-execing anyway\n", runErr)
		} else {
			_ = a.Close()
		}
		return restartSelf()
	}
	if errors.Is(runErr, app.ErrLoopsStuck) {
		fmt.Fprintf(os.Stderr, "falco: %v; exiting anyway\n", runErr)
		return nil
	}
	return runErr
}

// validateProxyFlags rejects incompatible TLS settings before opening application data.
func validateProxyFlags(behindProxy bool, origin, cert, key, proxyIP string) (netip.Addr, error) {
	if !behindProxy {
		if proxyIP != "" {
			return netip.Addr{}, errors.New("-proxy-ip requires -behind-proxy")
		}
		return netip.Addr{}, nil
	}
	if cert != "" || key != "" {
		return netip.Addr{}, errors.New("-behind-proxy cannot be used with -tls-cert or -tls-key")
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return netip.Addr{}, errors.New("-behind-proxy requires an explicit https -origin")
	}
	if proxyIP == "" {
		return netip.Addr{}, nil
	}
	ip, err := netip.ParseAddr(proxyIP)
	ip = ip.Unmap()
	if err != nil || ip.Zone() != "" || !(ip.IsGlobalUnicast() || ip.IsLoopback() || ip.IsLinkLocalUnicast()) {
		return netip.Addr{}, errors.New("-proxy-ip must be a single unicast IP address without a zone")
	}
	return ip, nil
}
