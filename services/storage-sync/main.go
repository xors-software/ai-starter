// The storage-sync service runs as an init container (hydrate mode) or sidecar
// (sync-back mode) alongside sandbox pods. It synchronizes files between
// cloud object storage and the sandbox's NFS mount.
//
// Modes:
//   hydrate    — Download user files from object storage to NFS (init container)
//   sync-back  — Upload modified files from NFS to object storage (shutdown hook)
//   watch      — Continuously sync changes (sidecar mode, optional)
package main

import (
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	_ "github.com/lib/pq"
	"github.com/your-org/agent-sandbox-kit/lib/storage"
)

var version = "dev"

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	mode := envOrDefault("SYNC_MODE", "hydrate")
	userID := os.Getenv("USER_ID")
	localPath := envOrDefault("LOCAL_PATH", "/data/user")

	if userID == "" {
		slog.Error("USER_ID environment variable is required")
		os.Exit(1)
	}

	slog.Info("starting storage-sync",
		"version", version,
		"mode", mode,
		"user_id", userID,
		"local_path", localPath,
	)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	store, err := storage.NewFromEnv(ctx)
	if err != nil {
		slog.Error("failed to create storage backend", "error", err)
		os.Exit(1)
	}

	db, err := connectDB()
	if err != nil {
		slog.Warn("metadata DB not available, running without metadata tracking", "error", err)
	}

	syncer := &Syncer{
		store:     store,
		db:        db,
		userID:    userID,
		localPath: localPath,
		prefix:    fmt.Sprintf("users/%s/", userID),
	}

	switch mode {
	case "hydrate":
		if err := syncer.Hydrate(ctx); err != nil {
			slog.Error("hydration failed", "error", err)
			os.Exit(1)
		}
		slog.Info("hydration complete")

	case "sync-back":
		if err := syncer.SyncBack(ctx); err != nil {
			slog.Error("sync-back failed", "error", err)
			os.Exit(1)
		}
		slog.Info("sync-back complete")

	case "watch":
		slog.Info("starting watch mode, syncing every 30s")
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := syncer.SyncBack(ctx); err != nil {
					slog.Warn("periodic sync failed", "error", err)
				}
			case <-ctx.Done():
				slog.Info("watch mode stopped, performing final sync")
				finalCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				syncer.SyncBack(finalCtx)
				cancel()
				return
			}
		}

	default:
		slog.Error("unknown sync mode", "mode", mode)
		os.Exit(1)
	}
}

// Syncer handles file synchronization between object storage and local NFS.
type Syncer struct {
	store     storage.Backend
	db        *sql.DB
	userID    string
	localPath string
	prefix    string
}

// Hydrate downloads all user files from object storage to the local NFS mount.
func (s *Syncer) Hydrate(ctx context.Context) error {
	files, err := s.store.List(ctx, s.prefix)
	if err != nil {
		return fmt.Errorf("listing remote files: %w", err)
	}

	slog.Info("hydrating files", "count", len(files), "prefix", s.prefix)

	for _, f := range files {
		relPath := strings.TrimPrefix(f.Key, s.prefix)
		localFile := filepath.Join(s.localPath, relPath)

		if err := os.MkdirAll(filepath.Dir(localFile), 0755); err != nil {
			return fmt.Errorf("creating directory for %s: %w", localFile, err)
		}

		reader, err := s.store.Get(ctx, f.Key)
		if err != nil {
			slog.Warn("failed to download file, skipping", "key", f.Key, "error", err)
			continue
		}

		out, err := os.Create(localFile)
		if err != nil {
			reader.Close()
			return fmt.Errorf("creating local file %s: %w", localFile, err)
		}

		if _, err := io.Copy(out, reader); err != nil {
			out.Close()
			reader.Close()
			return fmt.Errorf("writing file %s: %w", localFile, err)
		}

		out.Close()
		reader.Close()
		slog.Debug("hydrated file", "path", relPath, "size", f.Size)
	}

	return nil
}

// SyncBack uploads modified local files back to object storage and updates metadata.
func (s *Syncer) SyncBack(ctx context.Context) error {
	var syncCount int

	err := filepath.Walk(s.localPath, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}

		relPath, _ := filepath.Rel(s.localPath, path)
		remoteKey := s.prefix + relPath

		f, err := os.Open(path)
		if err != nil {
			slog.Warn("failed to open file for sync", "path", path, "error", err)
			return nil
		}
		defer f.Close()

		contentHash, size, err := hashFile(path)
		if err != nil {
			slog.Warn("failed to hash file", "path", path, "error", err)
			return nil
		}

		contentType := detectContentType(relPath)

		if err := s.store.Put(ctx, remoteKey, f, contentType); err != nil {
			slog.Warn("failed to upload file", "key", remoteKey, "error", err)
			return nil
		}

		if s.db != nil {
			s.updateMetadata(ctx, relPath, remoteKey, size, contentHash)
		}

		syncCount++
		slog.Debug("synced file", "path", relPath, "size", size)
		return nil
	})

	if err != nil {
		return fmt.Errorf("walking local path: %w", err)
	}

	slog.Info("sync-back complete", "files_synced", syncCount)
	return nil
}

func (s *Syncer) updateMetadata(ctx context.Context, filePath, storageKey string, size int64, hash string) {
	if s.db == nil {
		return
	}

	backend := envOrDefault("STORAGE_BACKEND", "gcs")
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO file_metadata (user_id, file_path, storage_backend, storage_key, size_bytes, content_hash, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, NOW(), NOW())
		ON CONFLICT (user_id, file_path)
		DO UPDATE SET storage_key = $4, size_bytes = $5, content_hash = $6, updated_at = NOW()
	`, s.userID, filePath, backend, storageKey, size, hash)

	if err != nil {
		slog.Warn("failed to update metadata", "path", filePath, "error", err)
	}
}

func connectDB() (*sql.DB, error) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return nil, fmt.Errorf("DATABASE_URL not set")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(5)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(5 * time.Minute)
	return db, db.Ping()
}

func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()

	h := md5.New()
	size, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), size, nil
}

func detectContentType(path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	types := map[string]string{
		".json": "application/json",
		".csv":  "text/csv",
		".txt":  "text/plain",
		".py":   "text/x-python",
		".js":   "application/javascript",
		".yaml": "application/x-yaml",
		".yml":  "application/x-yaml",
		".pdf":  "application/pdf",
		".png":  "image/png",
		".jpg":  "image/jpeg",
	}
	if ct, ok := types[ext]; ok {
		return ct
	}
	return "application/octet-stream"
}

func envOrDefault(key, defaultVal string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return defaultVal
}
