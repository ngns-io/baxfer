package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/ngns-io/baxfer/pkg/logger"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

type SFTPUploader struct {
	client    *sftp.Client
	sshClient *ssh.Client
	basePath  string
	log       logger.Logger
}

func NewSFTPUploader(host string, port int, username, basePath string, log logger.Logger) (*SFTPUploader, error) {
	// Get authentication method from environment
	var authMethod ssh.AuthMethod

	privateKeyPath := os.Getenv("SFTP_PRIVATE_KEY")
	password := os.Getenv("SFTP_PASSWORD")

	if privateKeyPath != "" {
		key, err := os.ReadFile(privateKeyPath)
		if err != nil {
			return nil, fmt.Errorf("unable to read private key: %w", err)
		}

		signer, err := ssh.ParsePrivateKey(key)
		if err != nil {
			return nil, fmt.Errorf("unable to parse private key: %w", err)
		}

		authMethod = ssh.PublicKeys(signer)
	} else if password != "" {
		authMethod = ssh.Password(password)
	} else {
		return nil, fmt.Errorf("no authentication method provided: set either SFTP_PRIVATE_KEY or SFTP_PASSWORD")
	}

	config := &ssh.ClientConfig{
		User: username,
		Auth: []ssh.AuthMethod{
			authMethod,
		},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), // TODO: Consider implementing proper host key verification
		Timeout:         30 * time.Second,
	}

	// Connect to SSH server
	sshClient, err := ssh.Dial("tcp", fmt.Sprintf("%s:%d", host, port), config)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to SSH server: %w", err)
	}

	// Create SFTP client
	sftpClient, err := sftp.NewClient(sshClient)
	if err != nil {
		sshClient.Close()
		return nil, fmt.Errorf("failed to create SFTP client: %w", err)
	}

	uploader, err := newSFTPUploader(sftpClient, sshClient, basePath, log)
	if err != nil {
		return nil, errors.Join(err, sftpClient.Close(), sshClient.Close())
	}

	log.Info("Initialized storage provider",
		"provider", "SFTP",
		"host", host,
		"port", port,
		"username", username,
		"basePath", uploader.basePath)

	return uploader, nil
}

// newSFTPUploader wraps an already-connected SFTP client. sshClient may be nil
// when the SFTP client was created over some other transport.
func newSFTPUploader(client *sftp.Client, sshClient *ssh.Client, basePath string, log logger.Logger) (*SFTPUploader, error) {
	basePath = path.Clean(filepath.ToSlash(basePath))

	if err := client.MkdirAll(basePath); err != nil {
		return nil, fmt.Errorf("failed to create base directory: %w", err)
	}

	return &SFTPUploader{
		client:    client,
		sshClient: sshClient,
		basePath:  basePath,
		log:       log,
	}, nil
}

func (u *SFTPUploader) Upload(ctx context.Context, key string, reader io.Reader, size int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	fullPath := u.remotePath(key)
	dir := path.Dir(fullPath)

	// Ensure directory exists
	if err := u.client.MkdirAll(dir); err != nil {
		return fmt.Errorf("failed to create directory structure: %w", err)
	}

	// Create remote file
	dstFile, err := u.client.Create(fullPath)
	if err != nil {
		return fmt.Errorf("failed to create remote file: %w", err)
	}
	defer dstFile.Close()

	// Copy data
	_, err = io.Copy(dstFile, reader)
	return err
}

func (u *SFTPUploader) Download(ctx context.Context, key string, writer io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	fullPath := u.remotePath(key)

	srcFile, err := u.client.Open(fullPath)
	if err != nil {
		// Log the original error for debugging
		u.log.Error("Failed to open remote file",
			"path", fullPath,
			"error", err)

		// Handle specific SFTP error cases
		if os.IsNotExist(err) {
			return &UserError{
				Message: fmt.Sprintf("File not found: %s", key),
				Cause:   err,
			}
		}
		if os.IsPermission(err) {
			return &UserError{
				Message: fmt.Sprintf("Permission denied accessing file: %s", key),
				Cause:   err,
			}
		}
		return formatSFTPError(key, err)
	}
	defer srcFile.Close()

	_, err = io.Copy(writer, srcFile)
	if err != nil {
		u.log.Error("Failed to copy file content",
			"path", fullPath,
			"error", err)

		return &UserError{
			Message: fmt.Sprintf("Error reading file content: %s", key),
			Cause:   err,
		}
	}

	return nil
}

func (u *SFTPUploader) List(ctx context.Context, prefix string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	searchPath := u.remotePath(prefix)
	var keys []string

	walker := u.client.Walk(searchPath)
	for walker.Step() {
		// Check for context cancellation during walk
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := walker.Err(); err != nil {
			return nil, fmt.Errorf("error walking directory: %w", err)
		}

		if walker.Stat().IsDir() {
			continue
		}

		keys = append(keys, u.keyFromPath(walker.Path()))
	}

	return keys, nil
}

func (u *SFTPUploader) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	fullPath := u.remotePath(key)
	return u.client.Remove(fullPath)
}

func (u *SFTPUploader) FileExists(ctx context.Context, key string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}

	fullPath := u.remotePath(key)
	_, err := u.client.Stat(fullPath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (u *SFTPUploader) GetFileInfo(ctx context.Context, key string) (*FileInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	fullPath := u.remotePath(key)
	stat, err := u.client.Stat(fullPath)
	if err != nil {
		return nil, err
	}

	return &FileInfo{
		LastModified: stat.ModTime(),
		Size:         stat.Size(),
	}, nil
}

func (u *SFTPUploader) Close() error {
	err := u.client.Close()
	if u.sshClient == nil {
		return err
	}

	return errors.Join(err, u.sshClient.Close())
}

// remotePath maps a storage key to its path on the server. SFTP paths are
// always slash-separated, so this uses path rather than filepath.
func (u *SFTPUploader) remotePath(key string) string {
	return path.Join(u.basePath, key)
}

// keyFromPath is the inverse of remotePath for paths returned by Walk.
func (u *SFTPUploader) keyFromPath(fullPath string) string {
	switch u.basePath {
	case ".":
		return fullPath
	case "/":
		return strings.TrimPrefix(fullPath, "/")
	default:
		return strings.TrimPrefix(fullPath, u.basePath+"/")
	}
}
