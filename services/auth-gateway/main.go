// The auth gateway sits between sandbox pods and your backend service.
// It validates session tokens, enforces request schema, rate-limits per session,
// and proxies valid requests to the backend.
//
// All sandbox egress is NetworkPolicy-restricted to this gateway only.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/your-org/agent-sandbox-kit/lib/token"
)

var version = "dev"

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	slog.Info("starting auth gateway", "version", version)

	signingKey := envOrDefault("TOKEN_SIGNING_KEY", "change-me-in-production")
	if signingKey == "change-me-in-production" {
		slog.Warn("TOKEN_SIGNING_KEY is set to the default value — this is insecure. Generate a real key: openssl rand -hex 32")
	}

	tokenSvc, err := token.NewService(token.Config{
		SigningKey:  signingKey,
		Issuer:     "agent-sandbox-kit",
		DefaultTTL: parseDuration(envOrDefault("TOKEN_TTL", "1h")),
	})
	if err != nil {
		slog.Error("failed to create token service", "error", err)
		os.Exit(1)
	}

	backendURL := envOrDefault("BACKEND_URL", "http://backend.default.svc.cluster.local:8080")
	rateLimitRPS := 50 // Requests per second per session

	proxy := NewProxy(backendURL, tokenSvc, rateLimitRPS)

	mux := http.NewServeMux()
	mux.HandleFunc("/", proxy.Handle)
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok"}`))
	})

	server := &http.Server{
		Addr:         ":" + envOrDefault("PORT", "8081"),
		Handler:      withRequestLogging(mux),
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		slog.Info("listening", "addr", server.Addr, "backend", backendURL)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server error", "error", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	slog.Info("shutting down...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		slog.Error("shutdown error", "error", err)
	}
}

func envOrDefault(key, defaultVal string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return defaultVal
}

func parseDuration(s string) time.Duration {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 1 * time.Hour
	}
	return d
}

func withRequestLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		wrapped := &statusWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(wrapped, r)
		slog.Info("gateway_request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", wrapped.status,
			"duration_ms", time.Since(start).Milliseconds(),
			"remote", r.RemoteAddr,
		)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}
