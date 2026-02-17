package storage

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/sas"
)

// AzureBlobBackend implements Backend using Azure Blob Storage.
type AzureBlobBackend struct {
	client    *azblob.Client
	container string
}

// NewAzureBlobBackend creates an Azure Blob-backed storage backend.
// Uses DefaultAzureCredential for authentication (supports managed identity, CLI, env vars).
func NewAzureBlobBackend(ctx context.Context, accountName, container string) (*AzureBlobBackend, error) {
	cred, err := azidentity.NewDefaultAzureCredential(nil)
	if err != nil {
		return nil, fmt.Errorf("creating Azure credential: %w", err)
	}

	serviceURL := fmt.Sprintf("https://%s.blob.core.windows.net", accountName)
	client, err := azblob.NewClient(serviceURL, cred, nil)
	if err != nil {
		return nil, fmt.Errorf("creating Azure Blob client: %w", err)
	}

	return &AzureBlobBackend{client: client, container: container}, nil
}

func (a *AzureBlobBackend) Put(ctx context.Context, key string, reader io.Reader, contentType string) error {
	body, err := io.ReadAll(reader)
	if err != nil {
		return fmt.Errorf("reading upload body: %w", err)
	}

	_, err = a.client.UploadBuffer(ctx, a.container, key, body, &azblob.UploadBufferOptions{
		HTTPHeaders: &blob.HTTPHeaders{BlobContentType: &contentType},
	})
	if err != nil {
		return fmt.Errorf("uploading to azure://%s/%s: %w", a.container, key, err)
	}
	return nil
}

func (a *AzureBlobBackend) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	resp, err := a.client.DownloadStream(ctx, a.container, key, nil)
	if err != nil {
		return nil, fmt.Errorf("downloading azure://%s/%s: %w", a.container, key, err)
	}
	return resp.Body, nil
}

func (a *AzureBlobBackend) List(ctx context.Context, prefix string) ([]FileInfo, error) {
	var files []FileInfo
	pager := a.client.NewListBlobsFlatPager(a.container, &azblob.ListBlobsFlatOptions{
		Prefix: &prefix,
	})

	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing azure://%s/%s: %w", a.container, prefix, err)
		}
		for _, item := range page.Segment.BlobItems {
			fi := FileInfo{
				Key: *item.Name,
			}
			if item.Properties != nil {
				if item.Properties.ContentLength != nil {
					fi.Size = *item.Properties.ContentLength
				}
				if item.Properties.ContentMD5 != nil {
					fi.ContentHash = hex.EncodeToString(item.Properties.ContentMD5)
				}
				if item.Properties.LastModified != nil {
					fi.UpdatedAt = *item.Properties.LastModified
				}
			}
			files = append(files, fi)
		}
	}
	return files, nil
}

func (a *AzureBlobBackend) Delete(ctx context.Context, key string) error {
	_, err := a.client.DeleteBlob(ctx, a.container, key, nil)
	if err != nil {
		return fmt.Errorf("deleting azure://%s/%s: %w", a.container, key, err)
	}
	return nil
}

// ErrPresignNotImplemented is returned when Azure presigned URL generation
// has not been configured. See docs/architecture.md for setup instructions.
var ErrPresignNotImplemented = fmt.Errorf("Azure presigned URL generation requires UserDelegationCredential setup — see docs/architecture.md")

func (a *AzureBlobBackend) PresignUpload(ctx context.Context, key string, contentType string, expiry time.Duration) (string, error) {
	// Azure uses User Delegation SAS tokens for presigned URLs.
	// This requires the storage account to have the "Storage Blob Delegator" role assigned.
	//
	// Production implementation:
	//   1. Call a.client.ServiceClient().GetUserDelegationCredential() to get a delegation key
	//   2. Use sas.BlobSignatureValues to build the SAS token
	//   3. Sign with the delegation credential
	//
	// The scaffolding below shows the SAS shape; uncomment and complete when
	// your storage account has the delegation role assigned.

	perms := sas.BlobPermissions{Create: true, Write: true}
	_ = sas.BlobSignatureValues{
		Protocol:      sas.ProtocolHTTPS,
		StartTime:     time.Now().UTC(),
		ExpiryTime:    time.Now().UTC().Add(expiry),
		Permissions:   perms.String(),
		ContainerName: a.container,
		BlobName:      key,
		ContentType:   contentType,
	}

	return "", ErrPresignNotImplemented
}
