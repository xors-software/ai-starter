// The orchestrator is the primary control plane for sandbox lifecycle management.
// It exposes a REST API that your application calls to create and destroy sandboxes.
//
// Endpoints:
//   POST   /sandbox      — Create a new sandbox for a user conversation
//   GET    /sandbox/{id}  — Get sandbox status
//   DELETE /sandbox/{id}  — Destroy a sandbox and sync files back
//   GET    /health        — Health check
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

	slog.Info("starting orchestrator", "version", version)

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

	k8sClient, err := newKubernetesClient()
	if err != nil {
		slog.Error("failed to create Kubernetes client", "error", err)
		os.Exit(1)
	}

	handler := &Handler{
		tokenSvc:  tokenSvc,
		k8s:       k8sClient,
		namespace: envOrDefault("SANDBOX_NAMESPACE", "sandbox-system"),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /sandbox", handler.CreateSandbox)
	mux.HandleFunc("GET /sandbox/{id}", handler.GetSandbox)
	mux.HandleFunc("DELETE /sandbox/{id}", handler.DeleteSandbox)
	mux.HandleFunc("GET /health", handler.Health)

	server := &http.Server{
		Addr:         ":" + envOrDefault("PORT", "8080"),
		Handler:      withLogging(mux),
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	// Graceful shutdown
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		slog.Info("listening", "addr", server.Addr)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server error", "error", err)
			os.Exit(1)
		}
	}()

	// Periodically clean up expired token revocations
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				tokenSvc.CleanupExpired()
			case <-ctx.Done():
				return
			}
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

func withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		wrapped := &statusRecorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(wrapped, r)
		slog.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", wrapped.status,
			"duration_ms", time.Since(start).Milliseconds(),
			"remote", r.RemoteAddr,
		)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}
