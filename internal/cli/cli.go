package cli

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/ngns-io/baxfer/pkg/logger"
	"github.com/ngns-io/baxfer/pkg/storage"
	"github.com/urfave/cli/v2"
)

var version = "dev" // Will be overwritten by build flag

func NewApp() *cli.App {
	app := &cli.App{
		Name:      "baxfer",
		Usage:     "CLI to help manage storage for database backups",
		Version:   version,
		Compiled:  time.Now(),
		Authors:   []*cli.Author{{Name: "Doug Evenhouse", Email: "doug@evenhouseconsulting.com"}},
		Copyright: "(c) 2026 Evenhouse Consulting, Inc.",
		// Logging flags are defined on the app and on every command, so they
		// work before or after the subcommand; see loggingConfig.
		Flags: loggingFlags(),
		Commands: []*cli.Command{
			newUploadCommand(),
			newDownloadCommand(),
			newPruneCommand(),
		},
	}
	return app
}

func newUploadCommand() *cli.Command {
	cmd := &cli.Command{
		Name:      "upload",
		Aliases:   []string{"u"},
		Usage:     "Upload backup files to cloud storage",
		ArgsUsage: "[root directory]",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "non-interactive",
				Usage: "Run in non-interactive mode (no progress bars)",
			},
			&cli.StringFlag{
				Name:    "provider",
				Aliases: []string{"p"},
				Usage:   "Storage provider (s3, b2, b2s3, r2, or sftp)",
				Value:   "s3",
			},
			&cli.StringFlag{
				Name:    "region",
				Aliases: []string{"r"},
				Usage:   "AWS region (for S3 and b2s3 only)",
			},
			&cli.StringFlag{
				Name:    "bucket",
				Aliases: []string{"b"},
				Usage:   "Storage bucket name (required for s3, b2, b2s3, r2)",
			},
			&cli.StringFlag{
				Name:    "keyprefix",
				Aliases: []string{"k"},
				Usage:   "Prefix for storage keys",
			},
			&cli.StringFlag{
				Name:    "backupext",
				Aliases: []string{"x"},
				Usage:   "File extension for backup files",
				Value:   ".bak",
			},
			&cli.BoolFlag{
				Name:    "compress",
				Aliases: []string{"c"},
				Usage:   "Compress files before uploading",
			},
		},
		Action: func(c *cli.Context) error {
			log, err := initLogger(c)
			if err != nil {
				return cli.Exit(err.Error(), 1)
			}
			defer log.Close()

			uploader, err := getUploader(c, log)
			if err != nil {
				return cli.Exit(err.Error(), 1)
			}
			defer closeUploader(uploader, log)
			return storage.Upload(c, uploader, log)
		},
	}
	cmd.Flags = append(cmd.Flags, sftpFlags()...)
	cmd.Flags = append(cmd.Flags, loggingFlags()...)
	return cmd
}

func newDownloadCommand() *cli.Command {
	cmd := &cli.Command{
		Name:      "download",
		Aliases:   []string{"d"},
		Usage:     "Download backup files from cloud storage",
		ArgsUsage: "[key]",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:    "provider",
				Aliases: []string{"p"},
				Usage:   "Storage provider (s3, b2, b2s3, r2, or sftp)",
				Value:   "s3",
			},
			&cli.StringFlag{
				Name:    "region",
				Aliases: []string{"r"},
				Usage:   "AWS region (for S3 and b2s3 only)",
			},
			&cli.StringFlag{
				Name:    "bucket",
				Aliases: []string{"b"},
				Usage:   "Storage bucket name (required for s3, b2, b2s3, r2)",
			},
			&cli.StringFlag{
				Name:    "output",
				Aliases: []string{"o"},
				Usage:   "Output file name",
			},
			&cli.BoolFlag{
				Name:  "non-interactive",
				Usage: "Run in non-interactive mode (no progress bars)",
			},
		},
		Action: func(c *cli.Context) error {
			log, err := initLogger(c)
			if err != nil {
				return cli.Exit(err.Error(), 1)
			}
			defer log.Close()

			uploader, err := getUploader(c, log)
			if err != nil {
				return cli.Exit(err.Error(), 1)
			}
			defer closeUploader(uploader, log)

			err = storage.Download(c, uploader, log)
			if err != nil {
				// If it's our user error, just show the message
				var userErr *storage.UserError
				if errors.As(err, &userErr) {
					return cli.Exit(userErr.Message, 1)
				}
				return cli.Exit(fmt.Sprintf("Download failed: %v", err), 1)
			}
			return nil
		},
	}
	cmd.Flags = append(cmd.Flags, sftpFlags()...)
	cmd.Flags = append(cmd.Flags, loggingFlags()...)
	return cmd
}

func newPruneCommand() *cli.Command {
	cmd := &cli.Command{
		Name:    "prune",
		Aliases: []string{"p"},
		Usage:   "Remove old backup files from cloud storage",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:    "provider",
				Aliases: []string{"p"},
				Usage:   "Storage provider (s3, b2, b2s3, r2, or sftp)",
				Value:   "s3",
			},
			&cli.StringFlag{
				Name:    "region",
				Aliases: []string{"r"},
				Usage:   "AWS region (for S3 and b2s3 only)",
			},
			&cli.StringFlag{
				Name:    "bucket",
				Aliases: []string{"b"},
				Usage:   "Storage bucket name (required for s3, b2, b2s3, r2)",
			},
			&cli.StringFlag{
				Name:    "keyprefix",
				Aliases: []string{"k"},
				Usage:   "Folder prefix of the keys to prune",
			},
			&cli.StringFlag{
				Name:    "backupext",
				Aliases: []string{"x"},
				Usage:   "File extension of the backups to prune (their compressed .zip form is pruned too)",
				Value:   ".bak",
			},
			&cli.DurationFlag{
				Name:     "age",
				Aliases:  []string{"a"},
				Usage:    "Age of files to prune (e.g., 720h for 30 days)",
				Required: true,
			},
			&cli.BoolFlag{
				Name:  "dry-run",
				Usage: "List the files that would be deleted without deleting them",
			},
		},
		Before: func(c *cli.Context) error {
			if c.Duration("age") <= 0 {
				return cli.Exit("--age must be a positive duration (e.g., 720h for 30 days)", 1)
			}

			return nil
		},
		Action: func(c *cli.Context) error {
			log, err := initLogger(c)
			if err != nil {
				return cli.Exit(err.Error(), 1)
			}
			defer log.Close()

			uploader, err := getUploader(c, log)
			if err != nil {
				return cli.Exit(err.Error(), 1)
			}
			defer closeUploader(uploader, log)
			return storage.Prune(c, uploader, log)
		},
	}
	cmd.Flags = append(cmd.Flags, sftpFlags()...)
	cmd.Flags = append(cmd.Flags, loggingFlags()...)
	return cmd
}

func sftpFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:    "sftp-host",
			Usage:   "SFTP server hostname",
			EnvVars: []string{"SFTP_HOST"},
		},
		&cli.IntFlag{
			Name:    "sftp-port",
			Usage:   "SFTP server port",
			Value:   22,
			EnvVars: []string{"SFTP_PORT"},
		},
		&cli.StringFlag{
			Name:    "sftp-user",
			Usage:   "SFTP username",
			EnvVars: []string{"SFTP_USER"},
		},
		&cli.StringFlag{
			Name:    "sftp-path",
			Usage:   "Base path on SFTP server",
			EnvVars: []string{"SFTP_PATH"},
		},
		&cli.StringFlag{
			Name:        "sftp-known-hosts",
			Usage:       "known_hosts file containing the SFTP server's host key",
			DefaultText: "~/.ssh/known_hosts",
			EnvVars:     []string{"SFTP_KNOWN_HOSTS"},
		},
		&cli.BoolFlag{
			Name:  "sftp-insecure-ignore-host-key",
			Usage: "Accept any SFTP server host key (insecure: the connection can be intercepted)",
		},
	}
}

func loggingFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:    "logfile",
			Aliases: []string{"l"},
			Usage:   "Specify the log file location",
			Value:   "baxfer.log",
		},
		&cli.IntFlag{
			Name:  "log-max-size",
			Usage: "Maximum size of log file before rotation (in megabytes)",
			Value: 10,
		},
		&cli.IntFlag{
			Name:  "log-max-age",
			Usage: "Maximum number of days to retain old log files",
			Value: 30,
		},
		&cli.IntFlag{
			Name:  "log-max-backups",
			Usage: "Maximum number of old log files to retain",
			Value: 5,
		},
		&cli.BoolFlag{
			Name:  "log-compress",
			Usage: "Compress rotated log files",
			Value: true,
		},
		&cli.BoolFlag{
			Name:  "log-clear",
			Usage: "Clear log file on start",
			Value: false,
		},
		&cli.BoolFlag{
			Name:    "quiet",
			Aliases: []string{"q"},
			Usage:   "Enable quiet mode (log only errors)",
		},
	}
}

func initLogger(c *cli.Context) (logger.Logger, error) {
	logConfig, quiet := loggingConfig(c)

	return logger.New(logConfig, quiet)
}

// loggingConfig reads the logging flags from wherever they were given. A
// command context only sees its own copy of a flag (and its default), so each
// flag is read from the closest context in which it was actually set.
func loggingConfig(c *cli.Context) (logger.LogConfig, bool) {
	logConfig := logger.LogConfig{
		Filename:     flagContext(c, "logfile").String("logfile"),
		MaxSize:      flagContext(c, "log-max-size").Int("log-max-size"),
		MaxAge:       flagContext(c, "log-max-age").Int("log-max-age"),
		MaxBackups:   flagContext(c, "log-max-backups").Int("log-max-backups"),
		Compress:     flagContext(c, "log-compress").Bool("log-compress"),
		ClearOnStart: flagContext(c, "log-clear").Bool("log-clear"),
	}

	return logConfig, flagContext(c, "quiet").Bool("quiet")
}

// flagContext returns the closest context, starting with c, in which flag
// name was set on the command line, or c if it was set nowhere.
func flagContext(c *cli.Context, name string) *cli.Context {
	for _, ctx := range c.Lineage() {
		if ctx.IsSet(name) {
			return ctx
		}
	}

	return c
}

// closeUploader releases the provider's connection, for providers that hold
// one open (SFTP).
func closeUploader(uploader storage.Uploader, log logger.Logger) {
	closer, ok := uploader.(io.Closer)
	if !ok {
		return
	}

	if err := closer.Close(); err != nil {
		log.Warn("Failed to close storage provider connection", "error", err)
	}
}

func getUploader(c *cli.Context, log logger.Logger) (storage.Uploader, error) {
	provider := c.String("provider")
	bucket := c.String("bucket")

	switch provider {
	case "s3":
		if bucket == "" {
			return nil, fmt.Errorf("bucket is required for s3 provider")
		}
		region := c.String("region")
		return storage.NewS3Uploader(region, bucket, log)
	case "b2":
		if bucket == "" {
			return nil, fmt.Errorf("bucket is required for b2 provider")
		}
		return storage.NewB2Uploader(bucket, log)
	case "b2s3":
		if bucket == "" {
			return nil, fmt.Errorf("bucket is required for b2s3 provider")
		}
		region := c.String("region")
		return storage.NewB2S3Uploader(region, bucket, log)
	case "r2":
		if bucket == "" {
			return nil, fmt.Errorf("bucket is required for r2 provider")
		}
		return storage.NewR2Uploader(bucket, log)
	case "sftp":
		host := c.String("sftp-host")
		port := c.Int("sftp-port")
		user := c.String("sftp-user")
		path := c.String("sftp-path")
		if host == "" || user == "" || path == "" {
			return nil, fmt.Errorf("SFTP provider requires --sftp-host, --sftp-user, and --sftp-path")
		}
		hostKeys := storage.SFTPHostKeyPolicy{
			KnownHostsFile:        c.String("sftp-known-hosts"),
			InsecureIgnoreHostKey: c.Bool("sftp-insecure-ignore-host-key"),
		}

		if hostKeys.InsecureIgnoreHostKey {
			fmt.Fprintln(c.App.ErrWriter, "Warning: SFTP host key checking is disabled; the connection can be intercepted.")
			log.Warn("SFTP host key checking is disabled", "host", host)
		}

		return storage.NewSFTPUploader(host, port, user, path, hostKeys, log)
	default:
		return nil, fmt.Errorf("unsupported storage provider: %s", provider)
	}
}
