package storage

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// SFTPHostKeyPolicy says how to verify the SFTP server's identity.
type SFTPHostKeyPolicy struct {
	// KnownHostsFile lists the trusted server keys, in OpenSSH known_hosts
	// format. Empty means ~/.ssh/known_hosts.
	KnownHostsFile string

	// InsecureIgnoreHostKey accepts any server key, which lets anyone who can
	// intercept the connection capture credentials and backups.
	InsecureIgnoreHostKey bool
}

// apply sets config's host key checking for a connection to address.
func (p SFTPHostKeyPolicy) apply(config *ssh.ClientConfig, address string) error {
	if p.InsecureIgnoreHostKey {
		config.HostKeyCallback = ssh.InsecureIgnoreHostKey()
		return nil
	}

	knownHostsFile, err := p.knownHostsFile()
	if err != nil {
		return err
	}

	checkKnownHosts, err := knownhosts.New(knownHostsFile)
	if err != nil {
		return fmt.Errorf("cannot read SFTP known hosts file: %w", err)
	}

	config.HostKeyCallback = explainHostKeyErrors(checkKnownHosts, knownHostsFile)
	config.HostKeyAlgorithms = knownHostKeyAlgorithms(checkKnownHosts, address)

	return nil
}

// knownHostKeyAlgorithms lists the key types known_hosts has for address. A
// server usually has several host keys, and Go's SSH client may pick a type
// (such as ECDSA) other than the one OpenSSH recorded (usually ed25519); that
// would be reported as a key mismatch. Offering only the known types avoids
// it. knownhosts has no lookup function, so the known keys are read from the
// KeyError that checking a throwaway key produces.
func knownHostKeyAlgorithms(checkKnownHosts ssh.HostKeyCallback, address string) []string {
	_, throwaway, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil
	}

	throwawaySigner, err := ssh.NewSignerFromKey(throwaway)
	if err != nil {
		return nil
	}

	var keyErr *knownhosts.KeyError
	if !errors.As(checkKnownHosts(address, &net.TCPAddr{IP: net.IPv4zero}, throwawaySigner.PublicKey()), &keyErr) {
		return nil
	}

	var algorithms []string
	for _, known := range keyErr.Want {
		keyType := known.Key.Type()
		if keyType == ssh.KeyAlgoRSA {
			// An RSA key can be used with any of the RSA signature algorithms.
			algorithms = append(algorithms, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256)
		}

		algorithms = append(algorithms, keyType)
	}

	return algorithms
}

func (p SFTPHostKeyPolicy) knownHostsFile() (string, error) {
	if p.KnownHostsFile != "" {
		return p.KnownHostsFile, nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot locate ~/.ssh/known_hosts; pass a known hosts file instead: %w", err)
	}

	return filepath.Join(home, ".ssh", "known_hosts"), nil
}

// explainHostKeyErrors turns knownhosts' terse errors into ones that say what
// to do about them.
func explainHostKeyErrors(checkKnownHosts ssh.HostKeyCallback, knownHostsFile string) ssh.HostKeyCallback {
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		err := checkKnownHosts(hostname, remote, key)

		var keyErr *knownhosts.KeyError
		if !errors.As(err, &keyErr) {
			return err
		}

		if len(keyErr.Want) == 0 {
			return fmt.Errorf("the SFTP server %s is not in %s; confirm its %s key fingerprint %s with the server's administrator, then add it with ssh-keyscan (or disable checking with --sftp-insecure-ignore-host-key): %w",
				hostname, knownHostsFile, key.Type(), ssh.FingerprintSHA256(key), err)
		}

		return fmt.Errorf("the SFTP server %s presented a host key that does not match %s; the server may have been reinstalled, or the connection may be intercepted: %w",
			hostname, knownHostsFile, err)
	}
}
