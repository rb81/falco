// Command falco runs the Falco application: it opens the data directory,
// assembles all components and serves the web UI until interrupted.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"falco/internal/app"
	"falco/internal/backup"
	"falco/internal/web"
)

// main parses flags and exits with a non-zero status on failure.
func main() {
	if err := run(os.Args[1:]); err != nil {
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
	cert := fs.String("tls-cert", "", "TLS certificate file (required for a non-loopback address)")
	key := fs.String("tls-key", "", "TLS key file")
	embedServer := fs.String("embed-server", "", "path of the llama-server binary for local embeddings (optional)")
	embedSHA := fs.String("embed-server-sha256", "", "SHA-256 the embedding server binary must match (optional)")
	if err := fs.Parse(args); err != nil {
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
	if !loopback && *cert == "" {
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
	// A staged restore is swapped in before the data directory is opened; the
	// previous data is kept as a rollback copy next to it.
	applied, err := backup.ApplyStaged(*data, time.Now())
	if err != nil {
		return err
	}
	if applied {
		fmt.Fprintf(os.Stderr, "falco: staged restore applied; previous data kept as a rollback copy\n")
	}
	a, err := app.New(ctx, app.Options{DataDir: *data, Origin: *origin, EmbedServer: *embedServer, EmbedServerSHA256: *embedSHA})
	if err != nil {
		return err
	}
	defer a.Close()
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "falco: listening on %s\n", *origin)
	return a.Run(ctx, ln, *cert, *key)
}
