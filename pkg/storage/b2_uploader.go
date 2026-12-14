package storage

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/Backblaze/blazer/b2"
	"github.com/ngns-io/baxfer/pkg/logger"
)

type B2Uploader struct {
	client *b2.Client
	bucket string
	log    logger.Logger
}

func NewB2Uploader(bucket string, log logger.Logger) (*B2Uploader, error) {
	ctx := context.Background()
	client, err := b2.NewClient(ctx, os.Getenv("B2_KEY_ID"), os.Getenv("B2_APP_KEY"))
	if err != nil {
		return nil, err
	}

	uploader := &B2Uploader{
		client: client,
		bucket: bucket,
		log:    log,
	}

	// Log the provider initialization
	log.Info("Initialized storage provider",
		"provider", "Backblaze B2",
		"bucket", bucket)

	return uploader, nil
}

func (u *B2Uploader) Upload(ctx context.Context, key string, reader io.Reader, size int64) error {
	bucket, err := u.client.Bucket(ctx, u.bucket)
	if err != nil {
		return err
	}

	openWriter := func(writeCtx context.Context) io.WriteCloser {
		w := bucket.Object(key).NewWriter(writeCtx)
		w.ConcurrentUploads = 5

		return w
	}

	if err := writeAndCommit(ctx, openWriter, reader); err != nil {
		u.cancelUnfinishedUploads(ctx, bucket, key)

		return fmt.Errorf("failed to upload %s: %w", key, err)
	}

	return nil
}

// writeAndCommit copies reader into a writer and commits it by closing it.
// Blazer's Writer.Close saves whatever has been written so far unless the
// writer's context is already cancelled, so after a failed copy the context
// is cancelled first: a partial upload must never be saved as the backup.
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
// even if ctx was cancelled, and failures are only logged.
func (u *B2Uploader) cancelUnfinishedUploads(ctx context.Context, bucket *b2.Bucket, key string) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()

	unfinished := bucket.List(cleanupCtx, b2.ListUnfinished(), b2.ListPrefix(key))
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
	b, err := u.client.Bucket(ctx, u.bucket)
	if err != nil {
		return formatDownloadError("b2", key, err)
	}

	r := b.Object(key).NewReader(ctx)
	defer r.Close()

	// B2 reader automatically handles concurrent downloads
	_, err = io.Copy(writer, r)
	if err != nil {
		return &UserError{
			Message: fmt.Sprintf("Error reading file content: %s", key),
			Cause:   err,
		}
	}
	return nil
}

func (u *B2Uploader) List(ctx context.Context, prefix string) ([]string, error) {
	b, err := u.client.Bucket(ctx, u.bucket)
	if err != nil {
		return nil, err
	}

	var keys []string
	iter := b.List(ctx, b2.ListPrefix(prefix))
	for iter.Next() {
		keys = append(keys, iter.Object().Name())
	}
	return keys, iter.Err()
}

func (u *B2Uploader) Delete(ctx context.Context, key string) error {
	b, err := u.client.Bucket(ctx, u.bucket)
	if err != nil {
		return err
	}

	obj := b.Object(key)
	return obj.Delete(ctx)
}

func (u *B2Uploader) FileExists(ctx context.Context, key string) (bool, error) {
	b, err := u.client.Bucket(ctx, u.bucket)
	if err != nil {
		return false, err
	}

	obj := b.Object(key)
	_, err = obj.Attrs(ctx)
	if err != nil {
		// Check for 404 status in error message
		if strings.Contains(err.Error(), "404") {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (u *B2Uploader) GetFileInfo(ctx context.Context, key string) (*FileInfo, error) {
	b, err := u.client.Bucket(ctx, u.bucket)
	if err != nil {
		return nil, err
	}

	obj := b.Object(key)
	attrs, err := obj.Attrs(ctx)
	if err != nil {
		return nil, err
	}

	return &FileInfo{
		LastModified: attrs.UploadTimestamp,
		Size:         attrs.Size,
	}, nil
}
