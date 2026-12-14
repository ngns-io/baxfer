package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/pkg/sftp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newInMemorySFTPUploader(t *testing.T, basePath string) *SFTPUploader {
	t.Helper()

	clientConn, serverConn := net.Pipe()
	server := sftp.NewRequestServer(serverConn, sftp.InMemHandler())
	go func() { _ = server.Serve() }()

	client, err := sftp.NewClientPipe(clientConn, clientConn)
	require.NoError(t, err)

	t.Cleanup(func() {
		_ = client.Close()
		_ = server.Close()
	})

	uploader, err := newSFTPUploader(client, nil, basePath, nopLogger{})
	require.NoError(t, err)

	return uploader
}

func TestSFTPUploader_KeysRoundTripWithUncleanBasePath(t *testing.T) {
	ctx := context.Background()
	uploader := newInMemorySFTPUploader(t, "./backups/")

	data := "backup contents"
	require.NoError(t, uploader.Upload(ctx, "db/x.bak", strings.NewReader(data), int64(len(data))))

	keys, err := uploader.List(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"db/x.bak"}, keys)

	keys, err = uploader.List(ctx, "db")
	require.NoError(t, err)
	assert.Equal(t, []string{"db/x.bak"}, keys)

	info, err := uploader.GetFileInfo(ctx, keys[0])
	require.NoError(t, err)
	assert.Equal(t, int64(len(data)), info.Size)

	var downloaded bytes.Buffer
	require.NoError(t, uploader.Download(ctx, keys[0], &downloaded))
	assert.Equal(t, data, downloaded.String())

	require.NoError(t, uploader.Delete(ctx, keys[0]))

	exists, err := uploader.FileExists(ctx, keys[0])
	require.NoError(t, err)
	assert.False(t, exists)
}

func TestSFTPUploader_KeysHaveNoLeadingSlashWithRootBasePath(t *testing.T) {
	ctx := context.Background()
	uploader := newInMemorySFTPUploader(t, "/")

	require.NoError(t, uploader.Upload(ctx, "db/x.bak", strings.NewReader("x"), 1))

	keys, err := uploader.List(ctx, "db")
	require.NoError(t, err)
	assert.Equal(t, []string{"db/x.bak"}, keys)
}

func assertSFTPFileAbsent(t *testing.T, uploader *SFTPUploader, key string) {
	t.Helper()

	exists, err := uploader.FileExists(context.Background(), key)
	require.NoError(t, err)
	assert.False(t, exists, "%s should not exist", key)
}

func TestSFTPUploader_FailedUploadLeavesNoFile(t *testing.T) {
	uploader := newInMemorySFTPUploader(t, "/backups")

	reader := &failingReader{data: []byte("first half"), err: errors.New("disk read failed")}
	err := uploader.Upload(context.Background(), "x.bak", reader, -1)

	assert.ErrorContains(t, err, "disk read failed")
	assertSFTPFileAbsent(t, uploader, "x.bak")
	assertSFTPFileAbsent(t, uploader, "x.bak.partial")
}

// cancellingReader cancels the upload's context after handing over its first chunk.
type cancellingReader struct {
	cancel context.CancelFunc
	reads  int
}

func (r *cancellingReader) Read(p []byte) (int, error) {
	r.reads++
	if r.reads == 1 {
		r.cancel()
	}

	if r.reads > 3 {
		return 0, io.EOF
	}

	return copy(p, "chunk"), nil
}

func TestSFTPUploader_CancelledUploadLeavesNoFile(t *testing.T) {
	uploader := newInMemorySFTPUploader(t, "/backups")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := uploader.Upload(ctx, "x.bak", &cancellingReader{cancel: cancel}, -1)

	assert.ErrorIs(t, err, context.Canceled)
	assertSFTPFileAbsent(t, uploader, "x.bak")
	assertSFTPFileAbsent(t, uploader, "x.bak.partial")
}

func TestSFTPUploader_UploadReplacesExistingFile(t *testing.T) {
	ctx := context.Background()
	uploader := newInMemorySFTPUploader(t, "/backups")

	require.NoError(t, uploader.Upload(ctx, "x.bak", strings.NewReader("old backup"), 10))
	require.NoError(t, uploader.Upload(ctx, "x.bak", strings.NewReader("new"), 3))

	var downloaded bytes.Buffer
	require.NoError(t, uploader.Download(ctx, "x.bak", &downloaded))
	assert.Equal(t, "new", downloaded.String())
	assertSFTPFileAbsent(t, uploader, "x.bak.partial")
}
