package storage

import (
	"archive/zip"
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
	"github.com/schollz/progressbar/v3"
	"github.com/urfave/cli/v2"
)

// isCompressedFile returns true if the file extension indicates an already-compressed format.
func isCompressedFile(filename string) bool {
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".gz", ".gzip", ".zip", ".bz2", ".xz", ".lz", ".lz4", ".zst", ".zstd",
		".7z", ".rar", ".cab", ".lzma", ".br",
		".jpg", ".jpeg", ".png", ".gif", ".webp", ".avif",
		".mp3", ".mp4", ".mkv", ".avi", ".mov", ".flac", ".ogg", ".aac",
		".woff", ".woff2":
		return true
	}
	return false
}

// streamingZipCompress pipes zip compression directly to the returned reader,
// avoiding buffering the entire archive in memory. Callers must close the
// returned reader if they stop reading early, or the compression goroutine
// blocks forever.
func streamingZipCompress(file *os.File, filename string) *io.PipeReader {
	pr, pw := io.Pipe()

	go func() {
		zw := zip.NewWriter(pw)

		header := &zip.FileHeader{
			Name:   filepath.Base(filename),
			Method: zip.Deflate,
		}

		writer, err := zw.CreateHeader(header)
		if err != nil {
			pw.CloseWithError(err)
			return
		}

		if _, err := io.Copy(writer, file); err != nil {
			pw.CloseWithError(err)
			return
		}

		if err := zw.Close(); err != nil {
			pw.CloseWithError(err)
			return
		}

		pw.Close()
	}()

	return pr
}

type Uploader interface {
	Upload(ctx context.Context, key string, reader io.Reader, size int64) error
	Download(ctx context.Context, key string, writer io.Writer) error
	List(ctx context.Context, prefix string) ([]string, error)
	Delete(ctx context.Context, key string) error
	FileExists(ctx context.Context, key string) (bool, error)
	GetFileInfo(ctx context.Context, key string) (*FileInfo, error)
}

func constructKey(rootDir, keyPrefix, path string) (string, error) {
	// Get the relative path
	relPath, err := filepath.Rel(rootDir, path)
	if err != nil {
		return "", err
	}

	// When the root is the file itself, Rel returns "."; key it by its name.
	if relPath == "." {
		relPath = filepath.Base(path)
	}

	// Remove volume name if present (for Windows compatibility)
	relPath = relPath[len(filepath.VolumeName(relPath)):]

	// Convert to forward slashes
	relPath = filepath.ToSlash(relPath)

	// Combine with key prefix
	key := strings.TrimPrefix(filepath.ToSlash(filepath.Join(keyPrefix, relPath)), "/")

	return key, nil
}

func Upload(c *cli.Context, uploader Uploader, log logger.Logger) error {
	rootDir := c.Args().First()
	if rootDir == "" {
		return cli.Exit("No root directory specified", 1)
	}

	backupExt := normalizeExt(c.String("backupext"))
	if backupExt == "" {
		return cli.Exit("Backup extension must not be empty", 1)
	}

	compress := c.Bool("compress")
	keyPrefix := c.String("keyprefix")
	nonInteractive := c.Bool("non-interactive")

	return filepath.Walk(rootDir, func(path string, info os.FileInfo, err error) error {
		// Check for context cancellation
		select {
		case <-c.Context.Done():
			return c.Context.Err()
		default:
		}

		if err != nil {
			return err
		}

		if info.IsDir() || !hasExt(path, backupExt) {
			return nil
		}

		originalKey, err := constructKey(rootDir, keyPrefix, path)
		if err != nil {
			log.Error("Error constructing key", "path", path, "error", err)
			return err
		}

		shouldCompress := compress && !isCompressedFile(path)
		compressedKey := strings.TrimSuffix(originalKey, filepath.Ext(originalKey)) + ".zip"
		uploadKey := originalKey
		if shouldCompress {
			uploadKey = compressedKey
		}

		eligible, err := fileUploadEligible(c.Context, uploader, uploadKey, info, shouldCompress, log)
		if err != nil {
			log.Error("Error checking file eligibility", "file", path, "error", err)
			return err
		}

		if !eligible {
			log.Info("Skipping file (already uploaded or not modified)", "file", path)
			return nil
		}

		file, err := os.Open(path)
		if err != nil {
			log.Error("Failed to open file", "file", path, "error", err)
			return err
		}
		defer file.Close()

		var reader io.Reader
		var uploadSize int64

		if shouldCompress {
			compressed := streamingZipCompress(file, path)
			defer compressed.Close()
			reader = compressed
			uploadSize = -1 // Unknown compressed size
		} else {
			if compress && isCompressedFile(path) {
				log.Info("Skipping compression for already-compressed file", "file", path)
			}
			reader = file
			uploadSize = info.Size()
		}

		if !nonInteractive {
			bar := progressbar.DefaultBytes(
				uploadSize,
				"Uploading "+filepath.Base(path),
			)
			reader = withProgress(reader, bar)
		}

		err = uploader.Upload(c.Context, uploadKey, reader, uploadSize)
		if err != nil {
			log.Error("Failed to upload file", "file", path, "error", err)
			return err
		}

		log.Info("File uploaded successfully", "file", path, "key", uploadKey)
		return nil
	})
}

func Download(c *cli.Context, uploader Uploader, log logger.Logger) error {
	key := c.Args().First()
	if key == "" {
		return cli.Exit("No key specified", 1)
	}

	outFile := filepath.Base(key)
	if c.String("output") != "" {
		outFile = c.String("output")
	}

	// Download into a temporary file next to outFile and only rename it into
	// place on success, so a failed download never destroys an existing file.
	file, err := os.CreateTemp(filepath.Dir(outFile), "."+filepath.Base(outFile)+".*"+partialSuffix)
	if err != nil {
		log.Error("Failed to create output file", "file", outFile, "error", err)
		return err
	}

	tempPath := file.Name()

	nonInteractive := c.Bool("non-interactive")
	var writer io.Writer = file

	if !nonInteractive {
		bar := progressbar.DefaultBytes(
			-1,
			"Downloading "+filepath.Base(key),
		)
		writer = io.MultiWriter(file, bar)
	}

	downloadErr := uploader.Download(c.Context, key, writer)
	closeErr := file.Close()

	if downloadErr != nil {
		discardTempFile(tempPath, log)
		log.Error("Failed to download file", "key", key, "error", downloadErr)
		return downloadErr
	}

	if closeErr != nil {
		discardTempFile(tempPath, log)
		log.Error("Failed to write output file", "file", outFile, "error", closeErr)
		return closeErr
	}

	if err := os.Rename(tempPath, outFile); err != nil {
		discardTempFile(tempPath, log)
		log.Error("Failed to replace output file", "file", outFile, "error", err)
		return err
	}

	log.Info("File downloaded successfully", "file", outFile)
	return nil
}

func discardTempFile(path string, log logger.Logger) {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		log.Warn("Failed to remove temporary download file", "file", path, "error", err)
	}
}

func Prune(c *cli.Context, uploader Uploader, log logger.Logger) error {
	age := c.Duration("age")
	if age <= 0 {
		return cli.Exit("Prune age must be a positive duration (e.g., 720h for 30 days)", 1)
	}

	backupExt := normalizeExt(c.String("backupext"))
	if backupExt == "" {
		return cli.Exit("Backup extension must not be empty", 1)
	}

	prefix := normalizePrefix(c.String("keyprefix"))
	dryRun := c.Bool("dry-run")
	out := outputWriter(c)
	cutoff := time.Now().Add(-age)

	keys, err := uploader.List(c.Context, prefix)
	if err != nil {
		log.Error("Failed to list files", "prefix", prefix, "error", err)
		return err
	}

	var failures []error
	skipped := 0

	for _, key := range keys {
		if err := c.Context.Err(); err != nil {
			return err
		}

		if !isBackupKey(key, backupExt) {
			skipped++
			continue
		}

		info, err := uploader.GetFileInfo(c.Context, key)
		if err != nil {
			log.Error("Failed to get file info", "key", key, "error", err)
			failures = append(failures, fmt.Errorf("%s: %w", key, err))
			continue
		}

		if !info.LastModified.Before(cutoff) {
			continue
		}

		if dryRun {
			fmt.Fprintf(out, "Would delete %s\n", key)
			log.Info("Would delete old file (dry run)", "key", key)
			continue
		}

		if err := uploader.Delete(c.Context, key); err != nil {
			log.Error("Failed to delete file", "key", key, "error", err)
			failures = append(failures, fmt.Errorf("%s: %w", key, err))
			continue
		}

		log.Info("Deleted old file", "key", key)
	}

	if skipped > 0 {
		log.Info("Skipped files without the backup extension", "count", skipped, "backupext", backupExt)
	}

	if len(failures) > 0 {
		return fmt.Errorf("prune failed for %d file(s): %w", len(failures), errors.Join(failures...))
	}

	return nil
}

// normalizePrefix turns a --keyprefix value into the folder prefix that
// constructKey puts in front of every uploaded key: slash-separated, with no
// leading slash and one trailing slash, so "db" never matches "dbarchive/".
func normalizePrefix(prefix string) string {
	prefix = strings.TrimPrefix(path.Clean("/"+filepath.ToSlash(prefix)), "/")
	if prefix == "" {
		return ""
	}

	return prefix + "/"
}

// isBackupKey reports whether key is a backup that baxfer uploads: one with
// the backup extension, or the .zip that --compress produces from it.
func isBackupKey(key, backupExt string) bool {
	return hasExt(key, backupExt) || hasExt(key, ".zip")
}

// normalizeExt lets the backup extension be given with or without its dot.
func normalizeExt(ext string) string {
	if ext == "" || strings.HasPrefix(ext, ".") {
		return ext
	}

	return "." + ext
}

// hasExt reports whether name ends in ext, ignoring case (backups made on
// Windows are often .BAK). Matching the whole suffix rather than
// filepath.Ext also supports multi-part extensions such as .tar.gz.
func hasExt(name, ext string) bool {
	return len(name) >= len(ext) && strings.EqualFold(name[len(name)-len(ext):], ext)
}

func outputWriter(c *cli.Context) io.Writer {
	if c.App != nil && c.App.Writer != nil {
		return c.App.Writer
	}

	return os.Stdout
}

func fileUploadEligible(ctx context.Context, uploader Uploader, key string, info os.FileInfo, compressed bool, log logger.Logger) (bool, error) {
	exists, err := uploader.FileExists(ctx, key)
	if err != nil {
		log.Error("Error checking if file exists", "key", key, "error", err)
		return false, err
	}

	if !exists {
		return true, nil
	}

	remoteInfo, err := uploader.GetFileInfo(ctx, key)
	if err != nil {
		log.Error("Error getting remote file info", "key", key, "error", err)
		return false, err
	}

	if info.ModTime().After(remoteInfo.LastModified) {
		log.Info("Local file is newer", "key", key)
		return true, nil
	}

	// Skip size comparison when compression is enabled since local (uncompressed)
	// and remote (compressed) sizes will naturally differ
	if !compressed && info.Size() != remoteInfo.Size {
		log.Info("File sizes differ", "key", key, "local_size", info.Size(), "remote_size", remoteInfo.Size)
		return true, nil
	}

	return false, nil
}

type readSeekerAt interface {
	io.Reader
	io.ReaderAt
	io.Seeker
}

// withProgress reports the bytes read from reader to progress. When reader is
// a file, the result keeps its ReadAt and Seek methods: the S3 upload manager
// and blazer read such files part by part, but buffer every part in memory
// (100 MB × (concurrency + 1) for S3) for a plain stream like io.TeeReader.
func withProgress(reader io.Reader, progress io.Writer) io.Reader {
	file, ok := reader.(readSeekerAt)
	if !ok {
		return io.TeeReader(reader, progress)
	}

	return &progressFile{file: file, progress: progress}
}

// progressFile is safe for concurrent ReadAt calls as long as the progress
// writer is (progressbar's is).
type progressFile struct {
	file     readSeekerAt
	progress io.Writer
}

func (p *progressFile) Read(b []byte) (int, error) {
	n, err := p.file.Read(b)

	return p.report(b, n, err)
}

func (p *progressFile) ReadAt(b []byte, offset int64) (int, error) {
	n, err := p.file.ReadAt(b, offset)

	return p.report(b, n, err)
}

func (p *progressFile) Seek(offset int64, whence int) (int64, error) {
	return p.file.Seek(offset, whence)
}

// report mirrors io.TeeReader: a progress write error is returned in place
// of the read's own error.
func (p *progressFile) report(b []byte, n int, readErr error) (int, error) {
	if n > 0 {
		if _, err := p.progress.Write(b[:n]); err != nil {
			return n, err
		}
	}

	return n, readErr
}
