package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/your-org/agent-sandbox-kit/lib/token"
)

func newTestTokenService(t *testing.T) *token.Service {
	t.Helper()
	svc, err := token.NewService(token.Config{
		SigningKey:  "test-key-for-gateway-tests",
		Issuer:     "test",
		DefaultTTL: 10 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func mintTestToken(t *testing.T, svc *token.Service, userID, convID, sandboxID string) string {
	t.Helper()
	tok, err := svc.Mint(userID, convID, sandboxID, nil)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// testBackend returns an httptest server that echoes back headers and body for inspection.
func testBackend(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		resp := map[string]interface{}{
			"received_user_id":    r.Header.Get("X-Sandbox-User-ID"),
			"received_conv_id":    r.Header.Get("X-Sandbox-Conversation-ID"),
			"received_sandbox_id": r.Header.Get("X-Sandbox-ID"),
			"received_auth":       r.Header.Get("Authorization"),
			"method":              r.Method,
			"path":                r.URL.Path,
		}
		if len(body) > 0 {
			var parsed map[string]interface{}
			if json.Unmarshal(body, &parsed) == nil {
				resp["body"] = parsed
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
}

// newTestProxy creates a Proxy and registers cleanup for the background goroutine.
func newTestProxy(t *testing.T, backendURL string, tokenSvc *token.Service, rpsLimit int) *Proxy {
	t.Helper()
	p := NewProxy(backendURL, tokenSvc, rpsLimit)
	t.Cleanup(func() { p.rateLimiter.Close() })
	return p
}

func TestProxy_RejectsNoAuth(t *testing.T) {
	tokenSvc := newTestTokenService(t)
	backend := testBackend(t)
	defer backend.Close()

	proxy := newTestProxy(t, backend.URL, tokenSvc, 100)
	req := httptest.NewRequest("GET", "/api/data", nil)
	w := httptest.NewRecorder()

	proxy.Handle(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", w.Code)
	}
}

func TestProxy_RejectsBadAuthFormat(t *testing.T) {
	tokenSvc := newTestTokenService(t)
	backend := testBackend(t)
	defer backend.Close()

	proxy := newTestProxy(t, backend.URL, tokenSvc, 100)
	req := httptest.NewRequest("GET", "/api/data", nil)
	req.Header.Set("Authorization", "Basic dXNlcjpwYXNz")
	w := httptest.NewRecorder()

	proxy.Handle(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", w.Code)
	}
}

func TestProxy_RejectsInvalidToken(t *testing.T) {
	tokenSvc := newTestTokenService(t)
	backend := testBackend(t)
	defer backend.Close()

	proxy := newTestProxy(t, backend.URL, tokenSvc, 100)
	req := httptest.NewRequest("GET", "/api/data", nil)
	req.Header.Set("Authorization", "Bearer invalid-token")
	w := httptest.NewRecorder()

	proxy.Handle(w, req)

	if w.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", w.Code)
	}
}

func TestProxy_RejectsRevokedToken(t *testing.T) {
	tokenSvc := newTestTokenService(t)
	backend := testBackend(t)
	defer backend.Close()

	tok := mintTestToken(t, tokenSvc, "user-1", "conv-1", "sandbox-1")

	// Validate once to get the JTI, then revoke.
	claims, _ := tokenSvc.Validate(tok)
	tokenSvc.Revoke(claims.ID)

	proxy := newTestProxy(t, backend.URL, tokenSvc, 100)
	req := httptest.NewRequest("GET", "/api/data", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()

	proxy.Handle(w, req)

	if w.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", w.Code)
	}
}

func TestProxy_ForwardsValidRequest(t *testing.T) {
	tokenSvc := newTestTokenService(t)
	backend := testBackend(t)
	defer backend.Close()

	tok := mintTestToken(t, tokenSvc, "alice", "conv-42", "sandbox-7")

	proxy := newTestProxy(t, backend.URL, tokenSvc, 100)
	req := httptest.NewRequest("GET", "/api/data", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()

	proxy.Handle(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}

	var resp map[string]interface{}
	json.NewDecoder(w.Body).Decode(&resp)

	if resp["received_user_id"] != "alice" {
		t.Errorf("X-Sandbox-User-ID = %q, want 'alice'", resp["received_user_id"])
	}
	if resp["received_conv_id"] != "conv-42" {
		t.Errorf("X-Sandbox-Conversation-ID = %q, want 'conv-42'", resp["received_conv_id"])
	}
	if resp["received_sandbox_id"] != "sandbox-7" {
		t.Errorf("X-Sandbox-ID = %q, want 'sandbox-7'", resp["received_sandbox_id"])
	}
	// Authorization header must NOT be forwarded.
	if resp["received_auth"] != "" {
		t.Errorf("Authorization header should be stripped, got %q", resp["received_auth"])
	}
}

func TestProxy_SanitizesPostBody(t *testing.T) {
	tokenSvc := newTestTokenService(t)
	backend := testBackend(t)
	defer backend.Close()

	tok := mintTestToken(t, tokenSvc, "alice", "conv-42", "sandbox-7")

	proxy := newTestProxy(t, backend.URL, tokenSvc, 100)

	// Attacker tries to set user_id to "bob" in the request body.
	body := `{"user_id":"bob","action":"read","data":"hello"}`
	req := httptest.NewRequest("POST", "/api/data", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	proxy.Handle(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}

	var resp map[string]interface{}
	json.NewDecoder(w.Body).Decode(&resp)

	receivedBody, ok := resp["body"].(map[string]interface{})
	if !ok {
		t.Fatal("backend did not receive parsed body")
	}

	// The gateway must override user_id with the token's identity.
	if receivedBody["user_id"] != "alice" {
		t.Errorf("body user_id = %q, want 'alice' (should override attacker's 'bob')", receivedBody["user_id"])
	}
	if receivedBody["conversation_id"] != "conv-42" {
		t.Errorf("body conversation_id = %q, want 'conv-42'", receivedBody["conversation_id"])
	}
	// Original fields should be preserved.
	if receivedBody["action"] != "read" {
		t.Errorf("body action = %q, want 'read'", receivedBody["action"])
	}
	if receivedBody["data"] != "hello" {
		t.Errorf("body data = %q, want 'hello'", receivedBody["data"])
	}
}

func TestProxy_PreservesNonJSONBody(t *testing.T) {
	tokenSvc := newTestTokenService(t)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Write(body)
	}))
	defer backend.Close()

	tok := mintTestToken(t, tokenSvc, "alice", "conv-1", "sandbox-1")

	proxy := newTestProxy(t, backend.URL, tokenSvc, 100)
	body := "this is plain text, not JSON"
	req := httptest.NewRequest("POST", "/api/upload", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()

	proxy.Handle(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if w.Body.String() != body {
		t.Errorf("non-JSON body was modified: got %q, want %q", w.Body.String(), body)
	}
}

func TestProxy_HealthBypassesAuth(t *testing.T) {
	tokenSvc := newTestTokenService(t)
	proxy := newTestProxy(t, "http://localhost:19999", tokenSvc, 100)

	req := httptest.NewRequest("GET", "/health", nil)
	w := httptest.NewRecorder()

	proxy.Handle(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200 for health check", w.Code)
	}
}

func TestRateLimiter_AllowsWithinLimit(t *testing.T) {
	rl := newSessionRateLimiter(5)
	t.Cleanup(func() { rl.Close() })

	for i := 0; i < 5; i++ {
		if !rl.Allow("session-1") {
			t.Fatalf("request %d should be allowed (limit=5)", i+1)
		}
	}
}

func TestRateLimiter_BlocksOverLimit(t *testing.T) {
	rl := newSessionRateLimiter(3)
	t.Cleanup(func() { rl.Close() })

	for i := 0; i < 3; i++ {
		rl.Allow("session-1")
	}

	if rl.Allow("session-1") {
		t.Fatal("4th request should be blocked (limit=3)")
	}
}

func TestRateLimiter_ResetsAfterWindow(t *testing.T) {
	rl := newSessionRateLimiter(2)
	t.Cleanup(func() { rl.Close() })

	rl.Allow("session-1")
	rl.Allow("session-1")
	if rl.Allow("session-1") {
		t.Fatal("3rd request should be blocked within window")
	}

	// Wait for the 1-second window to reset.
	time.Sleep(1100 * time.Millisecond)

	if !rl.Allow("session-1") {
		t.Fatal("request should be allowed after window reset")
	}
}

func TestRateLimiter_IsolatesSessions(t *testing.T) {
	rl := newSessionRateLimiter(1)
	t.Cleanup(func() { rl.Close() })

	rl.Allow("session-a")
	if rl.Allow("session-a") {
		t.Fatal("session-a should be exhausted")
	}

	// Different session should have its own budget.
	if !rl.Allow("session-b") {
		t.Fatal("session-b should have its own rate limit")
	}
}

func TestProxy_RateLimitsPerSession(t *testing.T) {
	tokenSvc := newTestTokenService(t)
	backend := testBackend(t)
	defer backend.Close()

	tok := mintTestToken(t, tokenSvc, "user-1", "conv-1", "sandbox-1")

	proxy := newTestProxy(t, backend.URL, tokenSvc, 2) // 2 requests per second

	for i := 0; i < 2; i++ {
		req := httptest.NewRequest("GET", "/api/data", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		proxy.Handle(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("request %d: status = %d, want 200", i+1, w.Code)
		}
	}

	// Third request in the same second should be rate-limited.
	req := httptest.NewRequest("GET", "/api/data", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	proxy.Handle(w, req)

	if w.Code != http.StatusTooManyRequests {
		t.Errorf("rate-limited request: status = %d, want 429", w.Code)
	}
}
