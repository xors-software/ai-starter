package storage

import (
	"context"
	"fmt"
	"io"
	"time"

	gcs "cloud.google.com/go/storage"
	"google.golang.org/api/iterator"
)

// GCSBackend implements Backend using Google Cloud Storage.
type GCSBackend struct {
	client *gcs.Client
	bucket string
}

// NewGCSBackend creates a GCS-backed storage backend.
// Uses Application Default Credentials (ADC) for authentication.
func NewGCSBackend(ctx context.Context, bucket string) (*GCSBackend, error) {
	client, err := gcs.NewClient(ctx)
	if err != nil {
		return nil, fmt.Errorf("creating GCS client: %w", err)
	}
	return &GCSBackend{client: client, bucket: bucket}, nil
}

func (g *GCSBackend) Put(ctx context.Context, key string, reader io.Reader, contentType string) error {
	obj := g.client.Bucket(g.bucket).Object(key)
	w := obj.NewWriter(ctx)
	w.ContentType = contentType

	if _, err := io.Copy(w, reader); err != nil {
		w.Close()
		return fmt.Errorf("uploading to gs://%s/%s: %w", g.bucket, key, err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("finalizing upload to gs://%s/%s: %w", g.bucket, key, err)
	}
	return nil
}

func (g *GCSBackend) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	obj := g.client.Bucket(g.bucket).Object(key)
	reader, err := obj.NewReader(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading gs://%s/%s: %w", g.bucket, key, err)
	}
	return reader, nil
}

func (g *GCSBackend) List(ctx context.Context, prefix string) ([]FileInfo, error) {
	it := g.client.Bucket(g.bucket).Objects(ctx, &gcs.Query{Prefix: prefix})
	var files []FileInfo

	for {
		attrs, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return files, fmt.Errorf("listing gs://%s/%s: %w", g.bucket, prefix, err)
		}
		files = append(files, FileInfo{
			Key:         attrs.Name,
			Size:        attrs.Size,
			ContentHash: fmt.Sprintf("%x", attrs.MD5),
			UpdatedAt:   attrs.Updated,
		})
	}
	return files, nil
}

func (g *GCSBackend) Delete(ctx context.Context, key string) error {
	obj := g.client.Bucket(g.bucket).Object(key)
	if err := obj.Delete(ctx); err != nil {
		return fmt.Errorf("deleting gs://%s/%s: %w", g.bucket, key, err)
	}
	return nil
}

func (g *GCSBackend) PresignUpload(ctx context.Context, key string, contentType string, expiry time.Duration) (string, error) {
	opts := &gcs.SignedURLOptions{
		Scheme:      gcs.SigningSchemeV4,
		Method:      "PUT",
		ContentType: contentType,
		Expires:     time.Now().Add(expiry),
	}
	url, err := g.client.Bucket(g.bucket).SignedURL(key, opts)
	if err != nil {
		return "", fmt.Errorf("generating presigned URL for gs://%s/%s: %w", g.bucket, key, err)
	}
	return url, nil
}
