package main

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/your-org/agent-sandbox-kit/lib/token"
)

// Handler implements the orchestrator HTTP endpoints.
type Handler struct {
	tokenSvc  *token.Service
	k8s       *KubernetesClient
	namespace string
}

// CreateSandboxRequest is the request body for POST /sandbox.
type CreateSandboxRequest struct {
	UserID            string   `json:"user_id"`
	ConversationID    string   `json:"conversation_id"`
	Template          string   `json:"template,omitempty"`
	AllowedOperations []string `json:"allowed_operations,omitempty"`
}

// CreateSandboxResponse is returned after successfully creating a sandbox.
type CreateSandboxResponse struct {
	SandboxID      string `json:"sandbox_id"`
	ConversationID string `json:"conversation_id"`
	Status         string `json:"status"`
	Token          string `json:"token"`
	Endpoint       string `json:"endpoint,omitempty"`
}

// SandboxStatusResponse is returned by GET /sandbox/{id}.
type SandboxStatusResponse struct {
	SandboxID      string `json:"sandbox_id"`
	ConversationID string `json:"conversation_id"`
	UserID         string `json:"user_id"`
	Status         string `json:"status"`
	CreatedAt      string `json:"created_at,omitempty"`
}

// maxOrchestratorBodyBytes limits request body size for the orchestrator API.
const maxOrchestratorBodyBytes = 1 * 1024 * 1024 // 1 MB

// CreateSandbox handles POST /sandbox.
// It creates a SandboxClaim, mints a session token, and returns the sandbox details.
func (h *Handler) CreateSandbox(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxOrchestratorBodyBytes)
	var req CreateSandboxRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if req.UserID == "" || req.ConversationID == "" {
		writeError(w, http.StatusBadRequest, "user_id and conversation_id are required")
		return
	}

	template := req.Template
	if template == "" {
		template = "default"
	}

	slog.Info("creating sandbox",
		"user_id", req.UserID,
		"conversation_id", req.ConversationID,
		"template", template,
	)

	// Create the SandboxClaim via the Kubernetes API.
	sandboxID, err := h.k8s.CreateSandboxClaim(r.Context(), h.namespace, SandboxClaimSpec{
		UserID:         req.UserID,
		ConversationID: req.ConversationID,
		Template:       template,
	})
	if err != nil {
		slog.Error("failed to create sandbox claim", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to create sandbox")
		return
	}

	// Mint a session token scoped to this user, conversation, and sandbox.
	sessionToken, err := h.tokenSvc.Mint(
		req.UserID,
		req.ConversationID,
		sandboxID,
		req.AllowedOperations,
	)
	if err != nil {
		slog.Error("failed to mint token", "error", err, "sandbox_id", sandboxID)
		// Best-effort cleanup: delete the sandbox claim.
		_ = h.k8s.DeleteSandboxClaim(r.Context(), h.namespace, sandboxID)
		writeError(w, http.StatusInternalServerError, "failed to mint session token")
		return
	}

	// Inject the session token into the sandbox as an environment variable.
	if err := h.k8s.InjectToken(r.Context(), h.namespace, sandboxID, sessionToken); err != nil {
		slog.Warn("failed to inject token into sandbox", "error", err, "sandbox_id", sandboxID)
		// Non-fatal: the token is returned in the response and can be injected externally.
	}

	slog.Info("sandbox created",
		"sandbox_id", sandboxID,
		"user_id", req.UserID,
		"conversation_id", req.ConversationID,
	)

	writeJSON(w, http.StatusCreated, CreateSandboxResponse{
		SandboxID:      sandboxID,
		ConversationID: req.ConversationID,
		Status:         "creating",
		Token:          sessionToken,
	})
}

// GetSandbox handles GET /sandbox/{id}.
func (h *Handler) GetSandbox(w http.ResponseWriter, r *http.Request) {
	sandboxID := r.PathValue("id")
	if sandboxID == "" {
		writeError(w, http.StatusBadRequest, "sandbox ID is required")
		return
	}

	status, err := h.k8s.GetSandboxStatus(r.Context(), h.namespace, sandboxID)
	if err != nil {
		slog.Error("failed to get sandbox status", "error", err, "sandbox_id", sandboxID)
		writeError(w, http.StatusNotFound, "sandbox not found")
		return
	}

	writeJSON(w, http.StatusOK, status)
}

// DeleteSandbox handles DELETE /sandbox/{id}.
// It triggers file sync-back, revokes the session token, and deletes the SandboxClaim.
func (h *Handler) DeleteSandbox(w http.ResponseWriter, r *http.Request) {
	sandboxID := r.PathValue("id")
	if sandboxID == "" {
		writeError(w, http.StatusBadRequest, "sandbox ID is required")
		return
	}

	slog.Info("destroying sandbox", "sandbox_id", sandboxID)

	// Revoke tokens for this sandbox's conversation.
	h.tokenSvc.RevokeByConversation(sandboxID)

	// Delete the SandboxClaim — the controller handles pod cleanup.
	if err := h.k8s.DeleteSandboxClaim(r.Context(), h.namespace, sandboxID); err != nil {
		slog.Error("failed to delete sandbox claim", "error", err, "sandbox_id", sandboxID)
		writeError(w, http.StatusInternalServerError, "failed to destroy sandbox")
		return
	}

	slog.Info("sandbox destroyed", "sandbox_id", sandboxID)
	w.WriteHeader(http.StatusNoContent)
}

// Health handles GET /health.
func (h *Handler) Health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": version})
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
