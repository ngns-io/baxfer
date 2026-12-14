// internal/cli/cli_test.go

package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ngns-io/baxfer/pkg/logger"
	"github.com/ngns-io/baxfer/pkg/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
)

func TestNewApp(t *testing.T) {
	app := NewApp()

	assert.Equal(t, "baxfer", app.Name)
	assert.Equal(t, "CLI to help manage storage for database backups", app.Usage)

	// Test that all expected commands are present
	commandNames := []string{"upload", "download", "prune"}
	for _, name := range commandNames {
		command := findCommand(app.Commands, name)
		assert.NotNil(t, command, "Command %s should exist", name)
	}
}

func TestUploadCommand(t *testing.T) {
	app := NewApp()
	uploadCmd := findCommand(app.Commands, "upload")
	assert.NotNil(t, uploadCmd)

	assert.Equal(t, "upload", uploadCmd.Name)
	assert.Contains(t, uploadCmd.Aliases, "u")

	// Test that all expected flags are present
	flagNames := []string{
		"provider", "region", "bucket", "keyprefix", "backupext",
		"compress", "non-interactive",
		"sftp-host", "sftp-port", "sftp-user", "sftp-path",
		"sftp-known-hosts", "sftp-insecure-ignore-host-key",
	}
	for _, name := range flagNames {
		flag := findFlag(uploadCmd.Flags, name)
		assert.NotNil(t, flag, "Flag %s should exist", name)
	}

	// Test SFTP-specific flag defaults and types
	sftpPortFlag := findFlag(uploadCmd.Flags, "sftp-port").(*cli.IntFlag)
	assert.Equal(t, 22, sftpPortFlag.Value)

	sftpHostFlag := findFlag(uploadCmd.Flags, "sftp-host").(*cli.StringFlag)
	assert.Contains(t, sftpHostFlag.EnvVars, "SFTP_HOST")
}

func TestPruneCommand(t *testing.T) {
	app := NewApp()
	pruneCmd := findCommand(app.Commands, "prune")
	assert.NotNil(t, pruneCmd)

	for _, name := range []string{"provider", "bucket", "keyprefix", "backupext", "age", "dry-run"} {
		assert.NotNil(t, findFlag(pruneCmd.Flags, name), "Flag %s should exist", name)
	}

	backupExtFlag := findFlag(pruneCmd.Flags, "backupext").(*cli.StringFlag)
	assert.Equal(t, ".bak", backupExtFlag.Value)
}

func TestPruneCommand_RejectsNonPositiveAgeBeforeConnecting(t *testing.T) {
	for _, age := range []string{"0s", "-1h"} {
		t.Run(age, func(t *testing.T) {
			app := NewApp()
			exitCode := -1
			cli.OsExiter = func(code int) { exitCode = code }
			t.Cleanup(func() { cli.OsExiter = os.Exit })

			args := []string{"baxfer", "prune", "--provider", "unsupported", "--age", age, "--logfile", filepath.Join(t.TempDir(), "baxfer.log")}
			err := app.Run(args)

			assert.ErrorContains(t, err, "--age must be a positive duration")
			assert.Equal(t, 1, exitCode)
		})
	}
}

func TestProviderFlags(t *testing.T) {
	app := NewApp()
	uploadCmd := findCommand(app.Commands, "upload")
	assert.NotNil(t, uploadCmd)

	providerFlag := findFlag(uploadCmd.Flags, "provider").(*cli.StringFlag)
	assert.Equal(t, "s3", providerFlag.Value)
	assert.Contains(t, providerFlag.Usage, "sftp")
}

// Helper function to find a command by name
func findCommand(commands []*cli.Command, name string) *cli.Command {
	for _, cmd := range commands {
		if cmd.Name == name {
			return cmd
		}
	}
	return nil
}

// Helper function to find a flag by name
func findFlag(flags []cli.Flag, name string) cli.Flag {
	for _, flag := range flags {
		if flag.Names()[0] == name {
			return flag
		}
	}
	return nil
}

// runApp runs the app with exits captured instead of terminating the test.
func runApp(t *testing.T, app *cli.App, args ...string) (int, error) {
	t.Helper()

	exitCode := 0
	cli.OsExiter = func(code int) { exitCode = code }
	t.Cleanup(func() { cli.OsExiter = os.Exit })

	t.Setenv("AWS_CONFIG_FILE", os.DevNull)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", os.DevNull)

	err := app.Run(append([]string{"baxfer"}, args...))

	return exitCode, err
}

func TestDownloadCommand(t *testing.T) {
	app := NewApp()
	downloadCmd := findCommand(app.Commands, "download")
	assert.NotNil(t, downloadCmd)

	for _, name := range []string{"provider", "region", "bucket", "output", "non-interactive"} {
		assert.NotNil(t, findFlag(downloadCmd.Flags, name), "Flag %s should exist", name)
	}
}

func TestDownloadCommand_ShowsTheUnderlyingError(t *testing.T) {
	dir := t.TempDir()
	missingDir := filepath.Join(dir, "missing")

	exitCode, err := runApp(t, NewApp(), "download",
		"--bucket", "bucket", "--non-interactive",
		"--output", filepath.Join(missingDir, "db.bak"),
		"--logfile", filepath.Join(dir, "baxfer.log"),
		"db.bak")

	assert.Equal(t, 1, exitCode)
	assert.ErrorContains(t, err, missingDir)
}

func captureLoggingConfig(t *testing.T, args ...string) (logger.LogConfig, bool) {
	t.Helper()

	var logConfig logger.LogConfig
	var quiet bool

	app := NewApp()
	findCommand(app.Commands, "upload").Action = func(c *cli.Context) error {
		logConfig, quiet = loggingConfig(c)

		return nil
	}

	_, err := runApp(t, app, args...)
	require.NoError(t, err)

	return logConfig, quiet
}

func TestLoggingFlags_DefaultsWhenNotGiven(t *testing.T) {
	logConfig, quiet := captureLoggingConfig(t, "upload", "dir")

	assert.Equal(t, logger.LogConfig{Filename: "baxfer.log", MaxSize: 10, MaxAge: 30, MaxBackups: 5, Compress: true}, logConfig)
	assert.False(t, quiet)
}

func TestLoggingFlags_WorkBeforeTheSubcommand(t *testing.T) {
	logConfig, quiet := captureLoggingConfig(t,
		"--logfile", "before.log", "--log-max-size", "20", "--log-compress=false", "--log-clear", "--quiet",
		"upload", "dir")

	assert.Equal(t, logger.LogConfig{Filename: "before.log", MaxSize: 20, MaxAge: 30, MaxBackups: 5, Compress: false, ClearOnStart: true}, logConfig)
	assert.True(t, quiet)
}

func TestLoggingFlags_WorkAfterTheSubcommand(t *testing.T) {
	logConfig, quiet := captureLoggingConfig(t,
		"upload", "--logfile", "after.log", "--log-max-age", "7", "-q", "dir")

	assert.Equal(t, "after.log", logConfig.Filename)
	assert.Equal(t, 7, logConfig.MaxAge)
	assert.True(t, quiet)
}

func TestLoggingFlags_AfterTheSubcommandWinsWhenGivenTwice(t *testing.T) {
	logConfig, _ := captureLoggingConfig(t,
		"--logfile", "before.log", "--log-max-size", "20",
		"upload", "--logfile", "after.log", "dir")

	assert.Equal(t, "after.log", logConfig.Filename)
	assert.Equal(t, 20, logConfig.MaxSize)
}

type closingUploader struct {
	storage.Uploader
	closed bool
}

func (u *closingUploader) Close() error {
	u.closed = true

	return nil
}

func TestCloseUploader_ClosesProvidersThatHoldAConnection(t *testing.T) {
	uploader := &closingUploader{}

	closeUploader(uploader, nopLogger{})

	assert.True(t, uploader.closed)
}

type nopLogger struct{}

func (nopLogger) Info(string, ...interface{})  {}
func (nopLogger) Error(string, ...interface{}) {}
func (nopLogger) Warn(string, ...interface{})  {}
func (nopLogger) Debug(string, ...interface{}) {}
func (nopLogger) Fatal(string, ...interface{}) {}
func (nopLogger) Close() error                 { return nil }
