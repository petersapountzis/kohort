// Command gateway serves the Kohort catalog and submits authorized AgentRuns.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-logr/logr"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/petersapountzis/kohort/internal/gateway"
)

func main() {
	namespace := flag.String("namespace", "", "Namespace whose callers and Agents this gateway serves")
	address := flag.String("listen", ":8443", "HTTPS listen address")
	cert := flag.String("tls-cert-file", "", "Server certificate chain (PEM)")
	key := flag.String("tls-private-key-file", "", "Server private key (PEM)")
	flag.Parse()

	log.SetLogger(logr.FromSlogHandler(slog.Default().Handler()))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *namespace, *address, *cert, *key); err != nil {
		slog.Error("Gateway stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, namespace, address, cert, key string) error {
	if namespace == "" || cert == "" || key == "" {
		return errors.New("namespace, tls-cert-file and tls-private-key-file are required")
	}
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return fmt.Errorf("load gateway TLS: %w", err)
	}
	cfg, err := config.GetConfig()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	gw, cards, err := gateway.New(ctx, cfg, namespace)
	if err != nil {
		return err
	}
	watchDone := make(chan error, 1)
	go func() {
		watchDone <- cards.Start(ctx)
		cancel()
	}()
	if !cards.WaitForCacheSync(ctx) {
		return <-watchDone
	}

	routes := http.NewServeMux()
	routes.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	routes.Handle("/", gw.Handler())
	server := &http.Server{
		Addr: address, Handler: routes, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 15 * time.Second, WriteTimeout: 40 * time.Second, IdleTimeout: 60 * time.Second,
		MaxHeaderBytes: 32 << 10,
		TLSConfig:      &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}},
	}
	serving := make(chan error, 1)
	go func() { serving <- server.ListenAndServeTLS("", "") }()
	slog.Info("Gateway catalog synchronized", "namespace", namespace, "address", address)
	select {
	case err := <-serving:
		return err
	case <-ctx.Done():
		shutdown, stop := context.WithTimeout(context.Background(), 25*time.Second)
		defer stop()
		return errors.Join(server.Shutdown(shutdown), <-watchDone)
	}
}
