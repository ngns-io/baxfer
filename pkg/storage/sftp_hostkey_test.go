package storage

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/pkg/sftp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func newEd25519HostKey(t *testing.T) ssh.Signer {
	t.Helper()

	_, private, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)

	signer, err := ssh.NewSignerFromKey(private)
	require.NoError(t, err)

	return signer
}

func newECDSAHostKey(t *testing.T) ssh.Signer {
	t.Helper()

	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	signer, err := ssh.NewSignerFromKey(private)
	require.NoError(t, err)

	return signer
}

func newRSAHostKey(t *testing.T) ssh.Signer {
	t.Helper()

	private, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	signer, err := ssh.NewSignerFromKey(private)
	require.NoError(t, err)

	return signer
}

// startSFTPServer runs an SSH server with an in-memory SFTP subsystem that
// accepts any password, and returns its host and port.
func startSFTPServer(t *testing.T, hostKeys ...ssh.Signer) (string, int) {
	t.Helper()

	config := &ssh.ServerConfig{
		PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) { return nil, nil },
	}
	for _, hostKey := range hostKeys {
		config.AddHostKey(hostKey)
	}

	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			go serveSFTP(conn, config)
		}
	}()

	address := listener.Addr().(*net.TCPAddr)

	return address.IP.String(), address.Port
}

func serveSFTP(conn net.Conn, config *ssh.ServerConfig) {
	_, channels, requests, err := ssh.NewServerConn(conn, config)
	if err != nil {
		_ = conn.Close()
		return
	}

	go ssh.DiscardRequests(requests)

	for newChannel := range channels {
		if newChannel.ChannelType() != "session" {
			_ = newChannel.Reject(ssh.UnknownChannelType, "only sessions are supported")
			continue
		}

		channel, channelRequests, err := newChannel.Accept()
		if err != nil {
			continue
		}

		go func() {
			for request := range channelRequests {
				isSFTP := request.Type == "subsystem" && strings.HasSuffix(string(request.Payload), "sftp")
				_ = request.Reply(isSFTP, nil)

				if isSFTP {
					go func() {
						server := sftp.NewRequestServer(channel, sftp.InMemHandler())
						_ = server.Serve()
						_ = server.Close()
					}()
				}
			}
		}()
	}
}

func writeKnownHosts(t *testing.T, host string, port int, keys ...ssh.PublicKey) string {
	t.Helper()

	address := knownhosts.Normalize(net.JoinHostPort(host, strconv.Itoa(port)))

	var lines []string
	for _, key := range keys {
		lines = append(lines, knownhosts.Line([]string{address}, key))
	}

	file := filepath.Join(t.TempDir(), "known_hosts")
	require.NoError(t, os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o600))

	return file
}

func connectSFTP(t *testing.T, host string, port int, hostKeys SFTPHostKeyPolicy) (*SFTPUploader, error) {
	t.Helper()

	t.Setenv("SFTP_PRIVATE_KEY", "")
	t.Setenv("SFTP_PASSWORD", "password")

	uploader, err := NewSFTPUploader(host, port, "user", "/backups", hostKeys, nopLogger{})
	if err == nil {
		t.Cleanup(func() { _ = uploader.Close() })
	}

	return uploader, err
}

func TestSFTPHostKeys_AcceptsAServerListedInKnownHosts(t *testing.T) {
	hostKey := newEd25519HostKey(t)
	host, port := startSFTPServer(t, hostKey)

	_, err := connectSFTP(t, host, port, SFTPHostKeyPolicy{KnownHostsFile: writeKnownHosts(t, host, port, hostKey.PublicKey())})

	assert.NoError(t, err)
}

func TestSFTPHostKeys_AcceptsAServerWithSeveralKeysWhenOnlyOneIsKnown(t *testing.T) {
	ed25519Key := newEd25519HostKey(t)
	host, port := startSFTPServer(t, newECDSAHostKey(t), ed25519Key)

	_, err := connectSFTP(t, host, port, SFTPHostKeyPolicy{KnownHostsFile: writeKnownHosts(t, host, port, ed25519Key.PublicKey())})

	assert.NoError(t, err)
}

func TestSFTPHostKeys_AcceptsAServerWhoseKnownKeyIsRSA(t *testing.T) {
	rsaKey := newRSAHostKey(t)
	host, port := startSFTPServer(t, newEd25519HostKey(t), rsaKey)

	_, err := connectSFTP(t, host, port, SFTPHostKeyPolicy{KnownHostsFile: writeKnownHosts(t, host, port, rsaKey.PublicKey())})

	assert.NoError(t, err)
}

func TestSFTPHostKeys_RejectsAnUnknownServer(t *testing.T) {
	host, port := startSFTPServer(t, newEd25519HostKey(t))
	otherHostKeys := writeKnownHosts(t, "192.0.2.1", 22, newEd25519HostKey(t).PublicKey())

	_, err := connectSFTP(t, host, port, SFTPHostKeyPolicy{KnownHostsFile: otherHostKeys})

	assert.ErrorContains(t, err, "is not in "+otherHostKeys)
	assert.ErrorContains(t, err, "ssh-keyscan")
}

func TestSFTPHostKeys_RejectsAChangedHostKey(t *testing.T) {
	host, port := startSFTPServer(t, newEd25519HostKey(t))
	staleKnownHosts := writeKnownHosts(t, host, port, newEd25519HostKey(t).PublicKey())

	_, err := connectSFTP(t, host, port, SFTPHostKeyPolicy{KnownHostsFile: staleKnownHosts})

	assert.ErrorContains(t, err, "does not match")
}

func TestSFTPHostKeys_RejectsAMissingKnownHostsFile(t *testing.T) {
	host, port := startSFTPServer(t, newEd25519HostKey(t))
	missing := filepath.Join(t.TempDir(), "known_hosts")

	_, err := connectSFTP(t, host, port, SFTPHostKeyPolicy{KnownHostsFile: missing})

	assert.ErrorContains(t, err, missing)
}

func TestSFTPHostKeys_InsecureModeAcceptsAnyServer(t *testing.T) {
	host, port := startSFTPServer(t, newEd25519HostKey(t))

	_, err := connectSFTP(t, host, port, SFTPHostKeyPolicy{InsecureIgnoreHostKey: true})

	assert.NoError(t, err)
}
