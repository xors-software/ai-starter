package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/your-org/agent-sandbox-kit/lib/token"
)

// maxRequestBodyBytes limits the size of request bodies the gateway will read
// into memory for sanitization. 10 MB should cover any reasonable API call.
const maxRequestBodyBytes = 10 * 1024 * 1024

// Proxy validates tokens, rate-limits, and forwards requests to the backend.
type Proxy struct {
	tokenSvc     *token.Service
	reverseProxy *httputil.ReverseProxy
	rateLimiter  *SessionRateLimiter
}

// NewProxy creates a new auth gateway proxy.
func NewProxy(backendURL string, tokenSvc *token.Service, rpsLimit int) *Proxy {
	target, err := url.Parse(backendURL)
	if err != nil {
		panic(fmt.Sprintf("invalid backend URL %q: %v", backendURL, err))
	}

	reverseProxy := httputil.NewSingleHostReverseProxy(target)
	reverseProxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		slog.Error("proxy error", "error", err, "path", r.URL.Path)
		http.Error(w, `{"error":"backend unavailable"}`, http.StatusBadGateway)
	}

	return &Proxy{
		tokenSvc:     tokenSvc,
		reverseProxy: reverseProxy,
		rateLimiter:  newSessionRateLimiter(rpsLimit),
	}
}

// Handle is the main gateway handler. It:
// 1. Extracts and validates the session token from the Authorization header
// 2. Checks rate limits for the session
// 3. Sanitizes the request (removes user_id from body, injects from token)
// 4. Proxies to the backend
func (p *Proxy) Handle(w http.ResponseWriter, r *http.Request) {
	// Skip auth for health checks.
	if r.URL.Path == "/health" {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok"}`))
		return
	}

	// Extract token from Authorization header.
	authHeader := r.Header.Get("Authorization")
	if authHeader == "" {
		writeGatewayError(w, http.StatusUnauthorized, "missing Authorization header")
		return
	}

	tokenString := strings.TrimPrefix(authHeader, "Bearer ")
	if tokenString == authHeader {
		writeGatewayError(w, http.StatusUnauthorized, "invalid Authorization format, expected 'Bearer <token>'")
		return
	}

	// Validate token.
	claims, err := p.tokenSvc.Validate(tokenString)
	if err != nil {
		slog.Warn("token validation failed", "error", err, "remote", r.RemoteAddr)
		writeGatewayError(w, http.StatusForbidden, "invalid or expired token")
		return
	}

	// Rate limit per session.
	if !p.rateLimiter.Allow(claims.SandboxID) {
		slog.Warn("rate limit exceeded", "sandbox_id", claims.SandboxID, "user_id", claims.UserID)
		writeGatewayError(w, http.StatusTooManyRequests, "rate limit exceeded")
		return
	}

	// For POST/PUT/PATCH requests, sanitize the body: strip any user_id from the
	// request and inject the authenticated user_id from the token claims.
	if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
			body, err := io.ReadAll(r.Body)
			if err != nil {
				writeGatewayError(w, http.StatusRequestEntityTooLarge, "request body too large")
				return
			}
			r.Body.Close()

			var payload map[string]interface{}
			if err := json.Unmarshal(body, &payload); err == nil {
				// Replace any user_id in the payload with the authenticated identity.
				// This prevents sandbox code from impersonating other users.
				payload["user_id"] = claims.UserID
				payload["conversation_id"] = claims.ConversationID
				payload["sandbox_id"] = claims.SandboxID

				sanitized, _ := json.Marshal(payload)
				r.Body = io.NopCloser(strings.NewReader(string(sanitized)))
				r.ContentLength = int64(len(sanitized))
			} else {
				r.Body = io.NopCloser(strings.NewReader(string(body)))
				r.ContentLength = int64(len(body))
			}
		}
	}

	// Set trusted headers for the backend.
	r.Header.Set("X-Sandbox-User-ID", claims.UserID)
	r.Header.Set("X-Sandbox-Conversation-ID", claims.ConversationID)
	r.Header.Set("X-Sandbox-ID", claims.SandboxID)
	r.Header.Del("Authorization") // Don't forward the sandbox token to the backend.

	p.reverseProxy.ServeHTTP(w, r)
}

func writeGatewayError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": message})
}

// SessionRateLimiter implements a simple token-bucket rate limiter per session.
// Stale sessions are evicted periodically to prevent unbounded memory growth.
type SessionRateLimiter struct {
	mu       sync.Mutex
	sessions map[string]*rateBucket
	limit    int
	stop     chan struct{}
}

type rateBucket struct {
	tokens    int
	lastReset time.Time
}

// newSessionRateLimiter creates a rate limiter allowing `limit` requests per second per session.
// It starts a background goroutine that evicts stale sessions every 60 seconds.
// Call Close() to stop the background goroutine.
func newSessionRateLimiter(limit int) *SessionRateLimiter {
	rl := &SessionRateLimiter{
		sessions: make(map[string]*rateBucket),
		limit:    limit,
		stop:     make(chan struct{}),
	}
	go rl.evictLoop()
	return rl
}

// Close stops the background eviction goroutine.
func (rl *SessionRateLimiter) Close() {
	select {
	case <-rl.stop:
		// already closed
	default:
		close(rl.stop)
	}
}

// Allow returns true if the session is within its rate limit.
func (rl *SessionRateLimiter) Allow(sessionID string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	bucket, exists := rl.sessions[sessionID]

	if !exists || now.Sub(bucket.lastReset) > time.Second {
		rl.sessions[sessionID] = &rateBucket{tokens: rl.limit - 1, lastReset: now}
		return true
	}

	if bucket.tokens <= 0 {
		return false
	}

	bucket.tokens--
	return true
}

// evictLoop removes sessions that haven't been seen in over 5 minutes.
func (rl *SessionRateLimiter) evictLoop() {
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			rl.mu.Lock()
			cutoff := time.Now().Add(-5 * time.Minute)
			for id, bucket := range rl.sessions {
				if bucket.lastReset.Before(cutoff) {
					delete(rl.sessions, id)
				}
			}
			rl.mu.Unlock()
		case <-rl.stop:
			return
		}
	}
}
