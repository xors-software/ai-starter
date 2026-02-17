package token

import (
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const testSigningKey = "test-secret-key-for-unit-tests-only"

func newTestService(t *testing.T) *Service {
	t.Helper()
	svc, err := NewService(Config{
		SigningKey:  testSigningKey,
		Issuer:     "test-issuer",
		DefaultTTL: 10 * time.Minute,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return svc
}

func TestNewService_RequiresSigningKey(t *testing.T) {
	_, err := NewService(Config{SigningKey: ""})
	if err == nil {
		t.Fatal("expected error for empty signing key")
	}
}

func TestNewService_DefaultsIssuer(t *testing.T) {
	svc, err := NewService(Config{SigningKey: "key"})
	if err != nil {
		t.Fatal(err)
	}
	if svc.issuer != "agent-sandbox-kit" {
		t.Fatalf("expected default issuer 'agent-sandbox-kit', got %q", svc.issuer)
	}
}

func TestNewService_DefaultsTTL(t *testing.T) {
	svc, err := NewService(Config{SigningKey: "key"})
	if err != nil {
		t.Fatal(err)
	}
	if svc.defaultTTL != time.Hour {
		t.Fatalf("expected default TTL 1h, got %v", svc.defaultTTL)
	}
}

func TestMint_ReturnsValidJWT(t *testing.T) {
	svc := newTestService(t)

	tokenStr, err := svc.Mint("user-1", "conv-1", "sandbox-1", []string{"read", "write"})
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}

	if tokenStr == "" {
		t.Fatal("Mint returned empty token")
	}

	// JWT should have 3 parts separated by dots.
	parts := strings.Split(tokenStr, ".")
	if len(parts) != 3 {
		t.Fatalf("expected 3-part JWT, got %d parts", len(parts))
	}
}

func TestMintAndValidate_RoundTrip(t *testing.T) {
	svc := newTestService(t)

	tokenStr, err := svc.Mint("user-42", "conv-99", "sandbox-7", []string{"simulate"})
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}

	claims, err := svc.Validate(tokenStr)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}

	if claims.UserID != "user-42" {
		t.Errorf("UserID = %q, want %q", claims.UserID, "user-42")
	}
	if claims.ConversationID != "conv-99" {
		t.Errorf("ConversationID = %q, want %q", claims.ConversationID, "conv-99")
	}
	if claims.SandboxID != "sandbox-7" {
		t.Errorf("SandboxID = %q, want %q", claims.SandboxID, "sandbox-7")
	}
	if claims.Issuer != "test-issuer" {
		t.Errorf("Issuer = %q, want %q", claims.Issuer, "test-issuer")
	}
	if claims.Subject != "user-42" {
		t.Errorf("Subject = %q, want %q", claims.Subject, "user-42")
	}
	if len(claims.AllowedOperations) != 1 || claims.AllowedOperations[0] != "simulate" {
		t.Errorf("AllowedOperations = %v, want [simulate]", claims.AllowedOperations)
	}
	if claims.ID == "" {
		t.Error("JTI (token ID) should not be empty")
	}
}

func TestValidate_RejectsWrongKey(t *testing.T) {
	svc := newTestService(t)
	tokenStr, _ := svc.Mint("user-1", "conv-1", "sandbox-1", nil)

	wrongKeySvc, _ := NewService(Config{SigningKey: "completely-different-key"})
	_, err := wrongKeySvc.Validate(tokenStr)
	if err == nil {
		t.Fatal("expected error validating token with wrong key")
	}
}

func TestValidate_RejectsExpiredToken(t *testing.T) {
	svc, _ := NewService(Config{
		SigningKey:  testSigningKey,
		DefaultTTL: 1 * time.Millisecond,
	})

	tokenStr, err := svc.Mint("user-1", "conv-1", "sandbox-1", nil)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}

	// Wait for token to expire.
	time.Sleep(10 * time.Millisecond)

	_, err = svc.Validate(tokenStr)
	if err == nil {
		t.Fatal("expected error for expired token")
	}
}

func TestValidate_RejectsMalformedToken(t *testing.T) {
	svc := newTestService(t)

	cases := []struct {
		name  string
		token string
	}{
		{"empty string", ""},
		{"garbage", "not-a-jwt"},
		{"two parts", "abc.def"},
		{"valid structure but bad signature", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ0ZXN0In0.invalidsignature"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.Validate(tc.token)
			if err == nil {
				t.Error("expected error for malformed token")
			}
		})
	}
}

func TestValidate_RejectsWrongAlgorithm(t *testing.T) {
	// Forge a token signed with "none" algorithm — must be rejected.
	svc := newTestService(t)
	tok := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{
		"sub": "attacker",
	})
	tokenStr, _ := tok.SignedString(jwt.UnsafeAllowNoneSignatureType)

	_, err := svc.Validate(tokenStr)
	if err == nil {
		t.Fatal("expected error for 'none' algorithm token")
	}
}

func TestRevoke(t *testing.T) {
	svc := newTestService(t)

	tokenStr, _ := svc.Mint("user-1", "conv-1", "sandbox-1", nil)
	claims, _ := svc.Validate(tokenStr)

	// Token should be valid before revocation.
	if _, err := svc.Validate(tokenStr); err != nil {
		t.Fatalf("expected valid token before revoke, got: %v", err)
	}

	// Revoke by JTI.
	svc.Revoke(claims.ID)

	// Token should now be rejected.
	_, err := svc.Validate(tokenStr)
	if err == nil {
		t.Fatal("expected error after revocation")
	}
	if !strings.Contains(err.Error(), "revoked") {
		t.Errorf("error should mention revocation, got: %v", err)
	}
}

func TestCleanupExpired(t *testing.T) {
	svc, _ := NewService(Config{
		SigningKey:  testSigningKey,
		DefaultTTL: 50 * time.Millisecond,
	})

	// Revoke a token.
	svc.Revoke("old-jti")
	if !svc.isRevoked("old-jti") {
		t.Fatal("expected old-jti to be revoked")
	}

	// Wait for TTL to pass, then clean up.
	time.Sleep(60 * time.Millisecond)
	svc.CleanupExpired()

	if svc.isRevoked("old-jti") {
		t.Fatal("expected old-jti to be cleaned up after TTL")
	}
}

func TestMint_UniqueJTIs(t *testing.T) {
	svc := newTestService(t)
	seen := make(map[string]bool)

	for i := 0; i < 100; i++ {
		tokenStr, _ := svc.Mint("user", "conv", "sandbox", nil)
		claims, _ := svc.Validate(tokenStr)
		if seen[claims.ID] {
			t.Fatalf("duplicate JTI generated: %s", claims.ID)
		}
		seen[claims.ID] = true
	}
}

func TestMint_NilAllowedOps(t *testing.T) {
	svc := newTestService(t)

	tokenStr, err := svc.Mint("user-1", "conv-1", "sandbox-1", nil)
	if err != nil {
		t.Fatalf("Mint with nil ops: %v", err)
	}

	claims, err := svc.Validate(tokenStr)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if claims.AllowedOperations != nil {
		t.Errorf("expected nil AllowedOperations, got %v", claims.AllowedOperations)
	}
}

func TestConcurrentMintAndValidate(t *testing.T) {
	svc := newTestService(t)
	done := make(chan struct{})

	for i := 0; i < 50; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			tok, err := svc.Mint("user", "conv", "sandbox", nil)
			if err != nil {
				t.Errorf("Mint: %v", err)
				return
			}
			if _, err := svc.Validate(tok); err != nil {
				t.Errorf("Validate: %v", err)
			}
		}()
	}

	for i := 0; i < 50; i++ {
		<-done
	}
}

func TestConcurrentRevokeAndValidate(t *testing.T) {
	svc := newTestService(t)
	tokenStr, _ := svc.Mint("user", "conv", "sandbox", nil)
	claims, _ := svc.Validate(tokenStr)
	done := make(chan struct{})

	// Concurrent revocations should not race.
	for i := 0; i < 50; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			svc.Revoke(claims.ID)
		}()
	}
	for i := 0; i < 50; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			svc.Validate(tokenStr) // May or may not fail, just shouldn't panic.
		}()
	}

	for i := 0; i < 100; i++ {
		<-done
	}
}
