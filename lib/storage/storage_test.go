package storage

import (
	"strings"
	"testing"
)

func TestNewFromEnv_RequiresBucket(t *testing.T) {
	t.Setenv("STORAGE_BUCKET", "")
	t.Setenv("STORAGE_BACKEND", "")

	_, err := NewFromEnv(t.Context())
	if err == nil {
		t.Fatal("expected error when STORAGE_BUCKET is not set")
	}
	if !strings.Contains(err.Error(), "STORAGE_BUCKET") {
		t.Errorf("error should mention STORAGE_BUCKET, got: %v", err)
	}
}

func TestNewFromEnv_RequiresAzureAccount(t *testing.T) {
	t.Setenv("STORAGE_BACKEND", "azure")
	t.Setenv("STORAGE_BUCKET", "test-container")
	t.Setenv("AZURE_STORAGE_ACCOUNT", "")

	_, err := NewFromEnv(t.Context())
	if err == nil {
		t.Fatal("expected error when AZURE_STORAGE_ACCOUNT is not set for azure backend")
	}
	if !strings.Contains(err.Error(), "AZURE_STORAGE_ACCOUNT") {
		t.Errorf("error should mention AZURE_STORAGE_ACCOUNT, got: %v", err)
	}
}

func TestNewFromEnv_RejectsUnknownBackend(t *testing.T) {
	t.Setenv("STORAGE_BACKEND", "s3")
	t.Setenv("STORAGE_BUCKET", "test-bucket")

	_, err := NewFromEnv(t.Context())
	if err == nil {
		t.Fatal("expected error for unsupported backend 's3'")
	}
	if !strings.Contains(err.Error(), "unsupported") {
		t.Errorf("error should mention 'unsupported', got: %v", err)
	}
}

func TestNewFromEnv_DefaultsToGCS(t *testing.T) {
	t.Setenv("STORAGE_BUCKET", "my-bucket")
	t.Setenv("STORAGE_BACKEND", "")

	// Whether or not GCS credentials are available, the factory should
	// take the "gcs" path (not reject the backend). We verify by checking
	// that the error, if any, is NOT about an unsupported backend.
	backend, err := NewFromEnv(t.Context())
	if err != nil {
		if strings.Contains(err.Error(), "unsupported") {
			t.Fatal("empty STORAGE_BACKEND should default to GCS, not fail as unsupported")
		}
		// GCS client creation error is fine — means we took the right path.
		return
	}
	// If it succeeded, it should be a *GCSBackend.
	if _, ok := backend.(*GCSBackend); !ok {
		t.Fatalf("expected *GCSBackend, got %T", backend)
	}
}

func TestNewFromEnv_ExplicitGCS(t *testing.T) {
	t.Setenv("STORAGE_BACKEND", "gcs")
	t.Setenv("STORAGE_BUCKET", "my-bucket")

	backend, err := NewFromEnv(t.Context())
	if err != nil {
		if strings.Contains(err.Error(), "unsupported") {
			t.Fatal("explicit 'gcs' should not fail as unsupported")
		}
		return
	}
	if _, ok := backend.(*GCSBackend); !ok {
		t.Fatalf("expected *GCSBackend, got %T", backend)
	}
}

func TestFileInfo_Fields(t *testing.T) {
	fi := FileInfo{
		Key:         "users/alice/data.csv",
		Size:        1024,
		ContentHash: "abc123",
	}
	if fi.Key != "users/alice/data.csv" {
		t.Errorf("Key = %q, want %q", fi.Key, "users/alice/data.csv")
	}
	if fi.Size != 1024 {
		t.Errorf("Size = %d, want 1024", fi.Size)
	}
}
