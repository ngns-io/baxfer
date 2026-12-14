package storage

import (
	"bytes"
	"context"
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
