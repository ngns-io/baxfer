package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/Backblaze/blazer/b2"
	"github.com/ngns-io/baxfer/pkg/logger"
)

type B2Uploader struct {
	bucket *b2.Bucket
	log    logger.Logger
}

func NewB2Uploader(bucketName string, log logger.Logger) (*B2Uploader, error) {
	keyID := os.Getenv("B2_KEY_ID")
	appKey := os.Getenv("B2_APP_KEY")

	if keyID == "" || appKey == "" {
		return nil, errors.New("missing B2 credentials: set B2_KEY_ID and B2_APP_KEY")
	}

	ctx := context.Background()

	client, err := b2.NewClient(ctx, keyID, appKey)
	if err != nil {
		return nil, fmt.Errorf("failed to authorize with Backblaze B2: %w", err)
	}

	// Looking up a bucket is a network round trip, so do it once here rather
	// than in every operation.
	bucket, err := client.Bucket(ctx, bucketName)
	if err != nil {
		return nil, fmt.Errorf("failed to open B2 bucket %s: %w", bucketName, err)
	}

	log.Info("Initialized storage provider",
		"provider", "Backblaze B2",
		"bucket", bucketName)

	return &B2Uploader{
		bucket: bucket,
		log:    log,
	}, nil
}

func (u *B2Uploader) Upload(ctx context.Context, key string, reader io.Reader, size int64) error {
	openWriter := func(writeCtx context.Context) io.WriteCloser {
		w := u.bucket.Object(key).NewWriter(writeCtx)
		w.ConcurrentUploads = 5

		return w
	}

	if err := writeAndCommit(ctx, openWriter, reader); err != nil {
		u.cancelUnfinishedUploads(ctx, key)

		return fmt.Errorf("failed to upload %s: %w", key, err)
	}

	return nil
}

// writeAndCommit copies reader into a writer and commits it by closing it.
// Blazer's Writer.Close saves whatever has been written so far unless the
// writer's context is already canceled, so after a failed copy the context
// is canceled first: a partial upload must never be saved as the backup.
func writeAndCommit(ctx context.Context, open func(context.Context) io.WriteCloser, reader io.Reader) error {
	writeCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	w := open(writeCtx)

	_, copyErr := io.Copy(w, reader)
	if copyErr != nil {
		cancel()
	}

	closeErr := w.Close()

	if copyErr != nil {
		return copyErr
	}

	return closeErr
}

// cancelUnfinishedUploads removes the parts of an abandoned large-file upload
// for key, which B2 would otherwise keep (and bill for) indefinitely. It runs
// even if ctx was canceled, and failures are only logged.
func (u *B2Uploader) cancelUnfinishedUploads(ctx context.Context, key string) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()

	unfinished := u.bucket.List(cleanupCtx, b2.ListUnfinished(), b2.ListPrefix(key))
	for unfinished.Next() {
		object := unfinished.Object()
		if object.Name() != key {
			continue
		}

		if err := object.Cancel(cleanupCtx); err != nil {
			u.log.Warn("Failed to cancel unfinished B2 upload", "key", key, "error", err)
		}
	}

	if err := unfinished.Err(); err != nil {
		u.log.Warn("Failed to list unfinished B2 uploads", "key", key, "error", err)
	}
}

func (u *B2Uploader) Download(ctx context.Context, key string, writer io.Writer) error {
	reader := u.bucket.Object(key).NewReader(ctx)
	defer reader.Close()

	if _, err := io.Copy(writer, reader); err != nil {
		if b2.IsNotExist(err) {
			return &UserError{
				Message: fmt.Sprintf("File not found: %s", key),
				Cause:   err,
			}
		}

		return formatDownloadError("b2", key, err)
	}

	return nil
}

func (u *B2Uploader) List(ctx context.Context, prefix string) ([]string, error) {
	var keys []string

	objects := u.bucket.List(ctx, b2.ListPrefix(prefix))
	for objects.Next() {
		keys = append(keys, objects.Object().Name())
	}

	return keys, objects.Err()
}

func (u *B2Uploader) Delete(ctx context.Context, key string) error {
	return u.bucket.Object(key).Delete(ctx)
}

func (u *B2Uploader) FileExists(ctx context.Context, key string) (bool, error) {
	_, err := u.bucket.Object(key).Attrs(ctx)
	if err == nil {
		return true, nil
	}

	if b2.IsNotExist(err) {
		return false, nil
	}

	return false, err
}

func (u *B2Uploader) GetFileInfo(ctx context.Context, key string) (*FileInfo, error) {
	attrs, err := u.bucket.Object(key).Attrs(ctx)
	if err != nil {
		return nil, err
	}

	return &FileInfo{
		LastModified: attrs.UploadTimestamp,
		Size:         attrs.Size,
	}, nil
}
