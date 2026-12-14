package storage

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const minimumPartSize = 5 * 1024 * 1024

func newTestR2Uploader(fake *fakeS3) *R2Uploader {
	return &R2Uploader{NewS3CompatibleUploader(fake.Client("auto"), "bucket", "r2", nopLogger{}, minimumPartSize, 2)}
}

// streamOf returns a reader of unknown length, like the --compress pipe.
func streamOf(data []byte) io.Reader {
	reader, writer := io.Pipe()
	go func() {
		_, err := writer.Write(data)
		writer.CloseWithError(err)
	}()

	return reader
}

func countRequests(requests []recordedS3Request, method, queryContains string) int {
	count := 0
	for _, request := range requests {
		if request.Method == method && strings.Contains(request.Query, queryContains) {
			count++
		}
	}

	return count
}

func TestR2Uploader_UploadOfUnknownSizeDeclaresContentLength(t *testing.T) {
	fake := newFakeS3(t)

	err := newTestR2Uploader(fake).Upload(context.Background(), "db/x.zip", streamOf(bytes.Repeat([]byte("x"), 1024)), -1)

	require.NoError(t, err)
	for _, request := range fake.Requests() {
		if request.Method != http.MethodPut {
			continue
		}

		assert.GreaterOrEqual(t, request.ContentLength, int64(0), "PUT %s must declare its length", request.Path)
		assert.Empty(t, request.TransferEncoding, "PUT %s must not be chunked", request.Path)
	}
}

func TestR2Uploader_LargeUploadUsesMultipart(t *testing.T) {
	fake := newFakeS3(t)
	data := bytes.Repeat([]byte("x"), 2*minimumPartSize+1)
	unseekable := struct{ io.Reader }{bytes.NewReader(data)}

	err := newTestR2Uploader(fake).Upload(context.Background(), "db/x.bak", unseekable, int64(len(data)))

	require.NoError(t, err)
	requests := fake.Requests()
	assert.Equal(t, 1, countRequests(requests, http.MethodPost, "uploads"), "create multipart upload")
	assert.Equal(t, 3, countRequests(requests, http.MethodPut, "partNumber="), "upload parts")
	assert.Equal(t, 1, countRequests(requests, http.MethodPost, "uploadId="), "complete multipart upload")
}

func TestNewR2Uploader_RequiresCredentials(t *testing.T) {
	t.Setenv("CF_ACCOUNT_ID", "")
	t.Setenv("CF_ACCESS_KEY_ID", "")
	t.Setenv("CF_ACCESS_KEY_SECRET", "")

	_, err := NewR2Uploader("bucket", nopLogger{})

	assert.ErrorContains(t, err, "CF_ACCOUNT_ID")
	assert.ErrorContains(t, err, "CF_ACCESS_KEY_ID")
	assert.ErrorContains(t, err, "CF_ACCESS_KEY_SECRET")
}
