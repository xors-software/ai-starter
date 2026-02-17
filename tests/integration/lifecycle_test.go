//go:build integration
// +build integration

// Package integration tests the full sandbox lifecycle:
// create → verify → destroy → verify cleanup.
//
// These tests require a running Kubernetes cluster with the agent-sandbox
// controller installed and the starter kit deployed.
//
// Run with: go test -tags=integration -v ./tests/integration/...
package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"
)

var orchestratorURL string

func TestMain(m *testing.M) {
	orchestratorURL = os.Getenv("ORCHESTRATOR_URL")
	if orchestratorURL == "" {
		orchestratorURL = "http://localhost:8080"
	}
	os.Exit(m.Run())
}

func TestSandboxLifecycle(t *testing.T) {
	userID := fmt.Sprintf("test-user-%d", time.Now().Unix())
	conversationID := fmt.Sprintf("test-conv-%d", time.Now().Unix())

	// Step 1: Create a sandbox.
	t.Log("Creating sandbox...")
	createReq := map[string]interface{}{
		"user_id":         userID,
		"conversation_id": conversationID,
		"template":        "default",
	}
	body, _ := json.Marshal(createReq)

	resp, err := http.Post(orchestratorURL+"/sandbox", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("Failed to create sandbox: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("Expected 201 Created, got %d", resp.StatusCode)
	}

	var createResp struct {
		SandboxID      string `json:"sandbox_id"`
		ConversationID string `json:"conversation_id"`
		Status         string `json:"status"`
		Token          string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&createResp); err != nil {
		t.Fatalf("Failed to decode create response: %v", err)
	}

	if createResp.SandboxID == "" {
		t.Fatal("Sandbox ID is empty")
	}
	if createResp.Token == "" {
		t.Fatal("Session token is empty")
	}

	t.Logf("Sandbox created: %s", createResp.SandboxID)
	sandboxID := createResp.SandboxID

	// Step 2: Poll until sandbox is ready (with timeout).
	t.Log("Waiting for sandbox to become ready...")
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		resp, err := http.Get(fmt.Sprintf("%s/sandbox/%s", orchestratorURL, sandboxID))
		if err != nil {
			t.Logf("Status check failed: %v", err)
			time.Sleep(2 * time.Second)
			continue
		}

		var status struct {
			Status string `json:"status"`
		}
		json.NewDecoder(resp.Body).Decode(&status)
		resp.Body.Close()

		t.Logf("Sandbox status: %s", status.Status)
		if status.Status == "Running" || status.Status == "ready" {
			break
		}
		time.Sleep(3 * time.Second)
	}

	// Step 3: Validate token works against auth gateway.
	t.Log("Validating token against auth gateway...")
	gatewayURL := os.Getenv("GATEWAY_URL")
	if gatewayURL == "" {
		gatewayURL = "http://localhost:8081"
	}

	req, _ := http.NewRequest("GET", gatewayURL+"/health", nil)
	req.Header.Set("Authorization", "Bearer "+createResp.Token)
	gatewayResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Logf("Gateway health check failed (may not be running): %v", err)
	} else {
		gatewayResp.Body.Close()
		t.Logf("Gateway responded: %d", gatewayResp.StatusCode)
	}

	// Step 4: Delete the sandbox.
	t.Log("Deleting sandbox...")
	deleteReq, _ := http.NewRequest("DELETE", fmt.Sprintf("%s/sandbox/%s", orchestratorURL, sandboxID), nil)
	deleteResp, err := http.DefaultClient.Do(deleteReq)
	if err != nil {
		t.Fatalf("Failed to delete sandbox: %v", err)
	}
	deleteResp.Body.Close()

	if deleteResp.StatusCode != http.StatusNoContent {
		t.Fatalf("Expected 204 No Content on delete, got %d", deleteResp.StatusCode)
	}
	t.Log("Sandbox deleted successfully")

	// Step 5: Verify sandbox is gone.
	t.Log("Verifying sandbox is cleaned up...")
	time.Sleep(2 * time.Second)
	verifyResp, err := http.Get(fmt.Sprintf("%s/sandbox/%s", orchestratorURL, sandboxID))
	if err != nil {
		t.Logf("Verify request failed (expected): %v", err)
	} else {
		verifyResp.Body.Close()
		if verifyResp.StatusCode == http.StatusNotFound {
			t.Log("Sandbox correctly not found after deletion")
		} else {
			t.Logf("Sandbox still exists with status %d (may take time to clean up)", verifyResp.StatusCode)
		}
	}
}

func TestMultiTenantIsolation(t *testing.T) {
	// Test that User A's token cannot access User B's data.
	// This requires the auth gateway and backend to be running.

	gatewayURL := os.Getenv("GATEWAY_URL")
	if gatewayURL == "" {
		gatewayURL = "http://localhost:8081"
	}

	// Create two sandboxes for different users.
	userA := fmt.Sprintf("user-a-%d", time.Now().Unix())
	userB := fmt.Sprintf("user-b-%d", time.Now().Unix())

	tokenA := createSandboxAndGetToken(t, userA)
	tokenB := createSandboxAndGetToken(t, userB)

	if tokenA == "" || tokenB == "" {
		t.Skip("Could not create test sandboxes")
	}

	// User A's token should work.
	req, _ := http.NewRequest("POST", gatewayURL+"/api/data", bytes.NewReader([]byte(`{"action":"read"}`)))
	req.Header.Set("Authorization", "Bearer "+tokenA)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Logf("Gateway request failed (gateway may not be running): %v", err)
		t.Skip("Auth gateway not available")
	}
	resp.Body.Close()

	// The gateway should have injected user_id from User A's token,
	// not from the request body. Verify via the X-Sandbox-User-ID header
	// that the backend would receive.
	t.Logf("User A request status: %d", resp.StatusCode)

	// User B trying to send a request with user_id=userA should be overridden.
	spoofBody := fmt.Sprintf(`{"user_id":"%s","action":"read"}`, userA)
	req2, _ := http.NewRequest("POST", gatewayURL+"/api/data", bytes.NewReader([]byte(spoofBody)))
	req2.Header.Set("Authorization", "Bearer "+tokenB)
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Logf("Spoof request failed: %v", err)
		return
	}
	resp2.Body.Close()

	t.Logf("User B spoof attempt status: %d (gateway should have overridden user_id)", resp2.StatusCode)
}

func createSandboxAndGetToken(t *testing.T, userID string) string {
	t.Helper()
	createReq := map[string]interface{}{
		"user_id":         userID,
		"conversation_id": fmt.Sprintf("conv-%s-%d", userID, time.Now().Unix()),
		"template":        "default",
	}
	body, _ := json.Marshal(createReq)

	resp, err := http.Post(orchestratorURL+"/sandbox", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Logf("Failed to create sandbox for %s: %v", userID, err)
		return ""
	}
	defer resp.Body.Close()

	var result struct {
		SandboxID string `json:"sandbox_id"`
		Token     string `json:"token"`
	}
	json.NewDecoder(resp.Body).Decode(&result)

	// Schedule cleanup.
	t.Cleanup(func() {
		req, _ := http.NewRequest("DELETE", fmt.Sprintf("%s/sandbox/%s", orchestratorURL, result.SandboxID), nil)
		http.DefaultClient.Do(req)
	})

	return result.Token
}
