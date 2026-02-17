// Package token provides session token management for sandbox-to-backend authentication.
// Tokens are JWTs scoped to a specific user and conversation, with short TTLs.
package token

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Claims defines the JWT claims for a sandbox session token.
type Claims struct {
	jwt.RegisteredClaims
	UserID            string   `json:"user_id"`
	ConversationID    string   `json:"conversation_id"`
	SandboxID         string   `json:"sandbox_id"`
	AllowedOperations []string `json:"allowed_operations,omitempty"`
}

// Service handles minting, validating, and revoking session tokens.
type Service struct {
	signingKey []byte
	issuer     string
	defaultTTL time.Duration

	// Revocation set — in production, back this with Redis or a database.
	mu       sync.RWMutex
	revoked  map[string]time.Time
}

// Config holds configuration for the token service.
type Config struct {
	// SigningKey is the HMAC-SHA256 key used to sign tokens.
	// In production, use an RSA or ECDSA key pair.
	SigningKey string

	// Issuer is the "iss" claim value.
	Issuer string

	// DefaultTTL is the default token lifetime. Defaults to 1 hour.
	DefaultTTL time.Duration
}

// NewService creates a new token service.
func NewService(cfg Config) (*Service, error) {
	if cfg.SigningKey == "" {
		return nil, fmt.Errorf("signing key is required")
	}
	if cfg.Issuer == "" {
		cfg.Issuer = "agent-sandbox-kit"
	}
	if cfg.DefaultTTL == 0 {
		cfg.DefaultTTL = 1 * time.Hour
	}

	return &Service{
		signingKey: []byte(cfg.SigningKey),
		issuer:     cfg.Issuer,
		defaultTTL: cfg.DefaultTTL,
		revoked:    make(map[string]time.Time),
	}, nil
}

// Mint creates a new session token for the given user and conversation.
func (s *Service) Mint(userID, conversationID, sandboxID string, allowedOps []string) (string, error) {
	jti, err := generateJTI()
	if err != nil {
		return "", fmt.Errorf("generating token ID: %w", err)
	}

	now := time.Now()
	claims := Claims{
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        jti,
			Issuer:    s.issuer,
			Subject:   userID,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(s.defaultTTL)),
			NotBefore: jwt.NewNumericDate(now),
		},
		UserID:            userID,
		ConversationID:    conversationID,
		SandboxID:         sandboxID,
		AllowedOperations: allowedOps,
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString(s.signingKey)
	if err != nil {
		return "", fmt.Errorf("signing token: %w", err)
	}
	return signed, nil
}

// Validate parses and validates a session token. Returns the claims if valid.
func (s *Service) Validate(tokenString string) (*Claims, error) {
	token, err := jwt.ParseWithClaims(tokenString, &Claims{}, func(t *jwt.Token) (interface{}, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return s.signingKey, nil
	})
	if err != nil {
		return nil, fmt.Errorf("parsing token: %w", err)
	}

	claims, ok := token.Claims.(*Claims)
	if !ok || !token.Valid {
		return nil, fmt.Errorf("invalid token claims")
	}

	if s.isRevoked(claims.ID) {
		return nil, fmt.Errorf("token has been revoked")
	}

	return claims, nil
}

// Revoke marks a token (by JTI) as revoked. The token will be rejected on subsequent Validate calls.
func (s *Service) Revoke(jti string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revoked[jti] = time.Now()
}

// RevokeByConversation revokes all tokens for a conversation by scanning the revocation set.
// In production, maintain a conversation->JTI index for efficient revocation.
func (s *Service) RevokeByConversation(conversationID string) {
	// This is a no-op in the reference implementation because we don't maintain
	// a conversation-to-JTI index. In production, you'd store this mapping in
	// Redis or Postgres and revoke all JTIs for the conversation.
	_ = conversationID
}

// CleanupExpired removes expired entries from the revocation set.
// Call this periodically (e.g., every 5 minutes) to prevent unbounded growth.
func (s *Service) CleanupExpired() {
	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := time.Now().Add(-s.defaultTTL)
	for jti, revokedAt := range s.revoked {
		if revokedAt.Before(cutoff) {
			delete(s.revoked, jti)
		}
	}
}

func (s *Service) isRevoked(jti string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.revoked[jti]
	return ok
}

func generateJTI() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
