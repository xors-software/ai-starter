// Package storage provides a cloud-agnostic interface for object storage operations.
// It supports GCS and Azure Blob Storage, selected via the STORAGE_BACKEND env var.
package storage

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"
)

// FileInfo describes a file in object storage.
type FileInfo struct {
	Key         string    `json:"key"`
	Size        int64     `json:"size_bytes"`
	ContentHash string    `json:"content_hash"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Backend defines the cloud-agnostic storage interface.
// Implementations exist for GCS and Azure Blob Storage.
type Backend interface {
	// Put uploads data to the given key, overwriting if it exists.
	Put(ctx context.Context, key string, reader io.Reader, contentType string) error

	// Get retrieves the object at the given key.
	Get(ctx context.Context, key string) (io.ReadCloser, error)

	// List returns all objects under the given prefix.
	List(ctx context.Context, prefix string) ([]FileInfo, error)

	// Delete removes the object at the given key.
	Delete(ctx context.Context, key string) error

	// PresignUpload generates a presigned URL for direct client-to-storage upload.
	// The URL is valid for the given duration.
	PresignUpload(ctx context.Context, key string, contentType string, expiry time.Duration) (string, error)
}

// NewFromEnv creates a storage backend based on the STORAGE_BACKEND environment variable.
// Supported values: "gcs", "azure". Defaults to "gcs" if not set.
func NewFromEnv(ctx context.Context) (Backend, error) {
	backend := os.Getenv("STORAGE_BACKEND")
	bucket := os.Getenv("STORAGE_BUCKET")

	if bucket == "" {
		return nil, fmt.Errorf("STORAGE_BUCKET environment variable is required")
	}

	switch backend {
	case "azure":
		accountName := os.Getenv("AZURE_STORAGE_ACCOUNT")
		if accountName == "" {
			return nil, fmt.Errorf("AZURE_STORAGE_ACCOUNT is required when STORAGE_BACKEND=azure")
		}
		return NewAzureBlobBackend(ctx, accountName, bucket)
	case "gcs", "":
		return NewGCSBackend(ctx, bucket)
	default:
		return nil, fmt.Errorf("unsupported STORAGE_BACKEND: %q (supported: gcs, azure)", backend)
	}
}
