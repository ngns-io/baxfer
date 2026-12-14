package storage

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
)

// MockLogger is a mock implementation of the logger.Logger interface
type MockLogger struct {
	mock.Mock
}

func NewMockLogger() *MockLogger {
	return &MockLogger{}
}

func (m *MockLogger) Info(msg string, keysAndValues ...interface{}) {
	m.Called(msg, keysAndValues)
}

func (m *MockLogger) Error(msg string, keysAndValues ...interface{}) {
	m.Called(msg, keysAndValues)
}

func (m *MockLogger) Warn(msg string, keysAndValues ...interface{}) {
	m.Called(msg, keysAndValues)
}

func (m *MockLogger) Debug(msg string, keysAndValues ...interface{}) {
	m.Called(msg, keysAndValues)
}

func (m *MockLogger) Fatal(msg string, keysAndValues ...interface{}) {
	m.Called(msg, keysAndValues)
}

func (m *MockLogger) Close() error {
	args := m.Called()
	return args.Error(0)
}

// MockUploader is a mock implementation of the Uploader interface
type MockUploader struct {
	mock.Mock
	UploadedData       bytes.Buffer
	ReaderWasStreaming bool
}

func (m *MockUploader) Upload(ctx context.Context, key string, reader io.Reader, size int64) error {
	_, m.ReaderWasStreaming = reader.(readSeekerAt)

	// Drain the reader before calling m.Called so testify never holds a
	// reference to a live io.PipeReader, which would cause a data race
	// when AssertExpectations inspects arguments via reflection.
	m.UploadedData.Reset()
	_, _ = io.Copy(&m.UploadedData, reader)
	args := m.Called(ctx, key, size)
	return args.Error(0)
}

func (m *MockUploader) Download(ctx context.Context, key string, writer io.Writer) error {
	args := m.Called(ctx, key, writer)
	return args.Error(0)
}

func (m *MockUploader) List(ctx context.Context, prefix string) ([]string, error) {
	args := m.Called(ctx, prefix)
	return args.Get(0).([]string), args.Error(1)
}

func (m *MockUploader) Delete(ctx context.Context, key string) error {
	args := m.Called(ctx, key)
	return args.Error(0)
}

func (m *MockUploader) FileExists(ctx context.Context, key string) (bool, error) {
	args := m.Called(ctx, key)
	return args.Bool(0), args.Error(1)
}

func (m *MockUploader) GetFileInfo(ctx context.Context, key string) (*FileInfo, error) {
	args := m.Called(ctx, key)
	return args.Get(0).(*FileInfo), args.Error(1)
}

func TestUpload(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "baxfer-test")
	assert.NoError(t, err)
	defer os.RemoveAll(tempDir)

	testFile := filepath.Join(tempDir, "test.bak")
	err = os.WriteFile(testFile, []byte("test data"), 0644)
	assert.NoError(t, err)

	tests := []struct {
		name        string
		compress    bool
		expectedKey string
	}{
		{"Uncompressed", false, "test.bak"},
		{"Compressed", true, "test.zip"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockUploader := new(MockUploader)
			mockLogger := NewMockLogger()

			mockUploader.On("FileExists", mock.Anything, tt.expectedKey).Return(false, nil)
			mockUploader.On("Upload",
				mock.Anything,
				tt.expectedKey,
				mock.AnythingOfType("int64"),
			).Return(nil)

			mockLogger.On("Info", mock.Anything, mock.Anything).Return()

			app := &cli.App{}
			set := flag.NewFlagSet("test", 0)
			set.String("backupext", ".bak", "doc")
			set.Bool("compress", tt.compress, "doc")
			set.Bool("non-interactive", true, "doc")
			ctx := cli.NewContext(app, set, nil)

			err := set.Parse([]string{tempDir})
			assert.NoError(t, err)

			err = Upload(ctx, mockUploader, mockLogger)
			assert.NoError(t, err)

			if tt.compress {
				reader := bytes.NewReader(mockUploader.UploadedData.Bytes())
				zipReader, err := zip.NewReader(reader, int64(mockUploader.UploadedData.Len()))
				assert.NoError(t, err)
				assert.Len(t, zipReader.File, 1)
			} else {
				assert.Equal(t, "test data", mockUploader.UploadedData.String())
			}

			mockUploader.AssertExpectations(t)
			mockLogger.AssertExpectations(t)
		})
	}
}

func TestIsCompressedFile(t *testing.T) {
	compressed := []string{".gz", ".zip", ".bz2", ".xz", ".7z", ".rar", ".jpg", ".png", ".mp4", ".zst", ".woff2"}
	for _, ext := range compressed {
		assert.True(t, isCompressedFile("file"+ext), "expected %s to be detected as compressed", ext)
	}

	uncompressed := []string{".bak", ".sql", ".txt", ".csv", ".xml", ".log"}
	for _, ext := range uncompressed {
		assert.False(t, isCompressedFile("file"+ext), "expected %s to not be detected as compressed", ext)
	}
}

func TestUpload_SkipsCompressionForCompressedFile(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "baxfer-test")
	assert.NoError(t, err)
	defer os.RemoveAll(tempDir)

	// Create a file with a compressed extension
	testFile := filepath.Join(tempDir, "backup.gz")
	err = os.WriteFile(testFile, []byte("already compressed data"), 0644)
	assert.NoError(t, err)

	mockUploader := new(MockUploader)
	mockLogger := NewMockLogger()

	// Key should remain .gz (not .zip) since compression is skipped
	mockUploader.On("FileExists", mock.Anything, "backup.gz").Return(false, nil)
	mockUploader.On("Upload",
		mock.Anything,
		"backup.gz",
		mock.AnythingOfType("int64"),
	).Return(nil)

	mockLogger.On("Info", mock.Anything, mock.Anything).Return()

	app := &cli.App{}
	set := flag.NewFlagSet("test", 0)
	set.String("backupext", ".gz", "doc")
	set.Bool("compress", true, "doc")
	set.Bool("non-interactive", true, "doc")
	ctx := cli.NewContext(app, set, nil)

	err = set.Parse([]string{tempDir})
	assert.NoError(t, err)

	err = Upload(ctx, mockUploader, mockLogger)
	assert.NoError(t, err)

	// Should be raw data, not wrapped in a zip
	assert.Equal(t, "already compressed data", mockUploader.UploadedData.String())

	mockUploader.AssertExpectations(t)
	mockLogger.AssertExpectations(t)
}

func TestFileUploadEligible(t *testing.T) {
	mockUploader := new(MockUploader)
	mockLogger := NewMockLogger()

	tests := []struct {
		name           string
		key            string
		compressed     bool
		fileExists     bool
		localModTime   time.Time
		remoteModTime  time.Time
		localSize      int64
		remoteSize     int64
		expectedResult bool
		expectInfoLog  bool
	}{
		{
			name:           "Uncompressed file doesn't exist remotely",
			key:            "test.bak",
			compressed:     false,
			fileExists:     false,
			expectedResult: true,
			expectInfoLog:  false,
		},
		{
			name:           "Compressed file doesn't exist remotely",
			key:            "test.zip",
			compressed:     true,
			fileExists:     false,
			expectedResult: true,
			expectInfoLog:  false,
		},
		{
			name:           "Uncompressed file exists, local is newer",
			key:            "test.bak",
			compressed:     false,
			fileExists:     true,
			localModTime:   time.Now(),
			remoteModTime:  time.Now().Add(-1 * time.Hour),
			localSize:      100,
			remoteSize:     100,
			expectedResult: true,
			expectInfoLog:  true,
		},
		{
			name:           "Compressed file exists, same mod time, different size - should skip",
			key:            "test.zip",
			compressed:     true,
			fileExists:     true,
			localModTime:   time.Now(),
			remoteModTime:  time.Now(),
			localSize:      100,
			remoteSize:     50, // compressed size differs
			expectedResult: false,
			expectInfoLog:  false,
		},
		{
			name:           "Uncompressed file exists, same mod time, different size - should upload",
			key:            "test.bak",
			compressed:     false,
			fileExists:     true,
			localModTime:   time.Now(),
			remoteModTime:  time.Now(),
			localSize:      100,
			remoteSize:     200,
			expectedResult: true,
			expectInfoLog:  true,
		},
		{
			name:           "Uncompressed file exists, same mod time and size",
			key:            "test.bak",
			compressed:     false,
			fileExists:     true,
			localModTime:   time.Now(),
			remoteModTime:  time.Now(),
			localSize:      100,
			remoteSize:     100,
			expectedResult: false,
			expectInfoLog:  false,
		},
		{
			name:           "Compressed file exists, local is newer - should upload",
			key:            "test.zip",
			compressed:     true,
			fileExists:     true,
			localModTime:   time.Now(),
			remoteModTime:  time.Now().Add(-1 * time.Hour),
			localSize:      100,
			remoteSize:     50,
			expectedResult: true,
			expectInfoLog:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockUploader.On("FileExists", mock.Anything, tt.key).Return(tt.fileExists, nil).Once()
			if tt.fileExists {
				mockUploader.On("GetFileInfo", mock.Anything, tt.key).Return(&FileInfo{LastModified: tt.remoteModTime, Size: tt.remoteSize}, nil).Once()
			}
			if tt.expectInfoLog {
				mockLogger.On("Info", mock.Anything, mock.Anything).Return()
			}

			eligible, err := fileUploadEligible(context.Background(), mockUploader, tt.key, &mockFileInfo{modTime: tt.localModTime, size: tt.localSize}, tt.compressed, mockLogger)
			assert.NoError(t, err)
			assert.Equal(t, tt.expectedResult, eligible)

			mockUploader.AssertExpectations(t)
			mockLogger.AssertExpectations(t)
		})
	}
}

func TestDownload(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "baxfer-test")
	assert.NoError(t, err)
	defer os.RemoveAll(tempDir)

	mockUploader := new(MockUploader)
	mockLogger := NewMockLogger()

	app := &cli.App{}
	set := flag.NewFlagSet("test", 0)
	set.String("output", filepath.Join(tempDir, "downloaded.bak"), "doc")
	ctx := cli.NewContext(app, set, nil)
	ctx.Set("output", filepath.Join(tempDir, "downloaded.bak"))

	mockUploader.On("Download", mock.Anything, "test.bak", mock.Anything).Return(nil)
	mockLogger.On("Info", mock.Anything, mock.Anything).Return()

	err = set.Parse([]string{"test.bak"})
	assert.NoError(t, err)

	err = Download(ctx, mockUploader, mockLogger)
	assert.NoError(t, err)

	mockUploader.AssertExpectations(t)
	mockLogger.AssertExpectations(t)
}

// mockFileInfo is a mock implementation of os.FileInfo for testing
type mockFileInfo struct {
	name    string
	size    int64
	mode    os.FileMode
	modTime time.Time
	isDir   bool
	sys     interface{}
}

func (m *mockFileInfo) Name() string       { return m.name }
func (m *mockFileInfo) Size() int64        { return m.size }
func (m *mockFileInfo) Mode() os.FileMode  { return m.mode }
func (m *mockFileInfo) ModTime() time.Time { return m.modTime }
func (m *mockFileInfo) IsDir() bool        { return m.isDir }
func (m *mockFileInfo) Sys() interface{}   { return m.sys }

// Error path tests

func TestFileUploadEligible_FileExistsError(t *testing.T) {
	mockUploader := new(MockUploader)
	mockLogger := NewMockLogger()

	expectedErr := errors.New("network error")
	mockUploader.On("FileExists", mock.Anything, "test.bak").Return(false, expectedErr)
	mockLogger.On("Error", mock.Anything, mock.Anything).Return()

	eligible, err := fileUploadEligible(context.Background(), mockUploader, "test.bak", &mockFileInfo{}, false, mockLogger)
	assert.Error(t, err)
	assert.False(t, eligible)
	assert.Equal(t, expectedErr, err)

	mockUploader.AssertExpectations(t)
}

func TestFileUploadEligible_GetFileInfoError(t *testing.T) {
	mockUploader := new(MockUploader)
	mockLogger := NewMockLogger()

	expectedErr := errors.New("permission denied")
	mockUploader.On("FileExists", mock.Anything, "test.bak").Return(true, nil)
	mockUploader.On("GetFileInfo", mock.Anything, "test.bak").Return((*FileInfo)(nil), expectedErr)
	mockLogger.On("Error", mock.Anything, mock.Anything).Return()

	eligible, err := fileUploadEligible(context.Background(), mockUploader, "test.bak", &mockFileInfo{}, false, mockLogger)
	assert.Error(t, err)
	assert.False(t, eligible)
	assert.Equal(t, expectedErr, err)

	mockUploader.AssertExpectations(t)
}

func TestUpload_ContextCancellation(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "baxfer-test")
	assert.NoError(t, err)
	defer os.RemoveAll(tempDir)

	// Create multiple test files
	for i := 0; i < 3; i++ {
		testFile := filepath.Join(tempDir, "test"+string(rune('0'+i))+".bak")
		err = os.WriteFile(testFile, []byte("test data"), 0644)
		assert.NoError(t, err)
	}

	mockUploader := new(MockUploader)
	mockLogger := NewMockLogger()

	// Setup canceled context
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Cancel immediately

	app := &cli.App{}
	set := flag.NewFlagSet("test", 0)
	set.String("backupext", ".bak", "doc")
	set.Bool("compress", false, "doc")
	set.Bool("non-interactive", true, "doc")
	cliCtx := cli.NewContext(app, set, nil)

	// Override context
	cliCtx.Context = ctx

	err = set.Parse([]string{tempDir})
	assert.NoError(t, err)

	err = Upload(cliCtx, mockUploader, mockLogger)
	assert.Error(t, err)
	assert.Equal(t, context.Canceled, err)
}

func newDownloadContext(t *testing.T, key, outFile string) *cli.Context {
	t.Helper()

	set := flag.NewFlagSet("test", 0)
	set.String("output", outFile, "doc")
	set.Bool("non-interactive", true, "doc")
	assert.NoError(t, set.Parse([]string{key}))

	return cli.NewContext(&cli.App{}, set, nil)
}

func assertOnlyFiles(t *testing.T, dir string, expected ...string) {
	t.Helper()

	entries, err := os.ReadDir(dir)
	assert.NoError(t, err)

	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}

	assert.ElementsMatch(t, expected, names)
}

func TestDownload_FailureKeepsExistingFile(t *testing.T) {
	dir := t.TempDir()
	outFile := filepath.Join(dir, "db.bak")
	assert.NoError(t, os.WriteFile(outFile, []byte("precious local backup"), 0o644))

	mockUploader := new(MockUploader)
	mockLogger := NewMockLogger()
	mockUploader.On("Download", mock.Anything, "db.bak", mock.Anything).Return(&UserError{Message: "File not found: db.bak"})
	mockLogger.On("Error", mock.Anything, mock.Anything).Return()

	err := Download(newDownloadContext(t, "db.bak", outFile), mockUploader, mockLogger)

	assert.Error(t, err)
	contents, readErr := os.ReadFile(outFile)
	assert.NoError(t, readErr)
	assert.Equal(t, "precious local backup", string(contents))
	assertOnlyFiles(t, dir, "db.bak")
}

func TestDownload_SuccessReplacesExistingFile(t *testing.T) {
	dir := t.TempDir()
	outFile := filepath.Join(dir, "db.bak")
	assert.NoError(t, os.WriteFile(outFile, []byte("old"), 0o644))

	mockUploader := new(MockUploader)
	mockLogger := NewMockLogger()
	mockUploader.On("Download", mock.Anything, "db.bak", mock.Anything).
		Run(func(args mock.Arguments) {
			_, _ = args.Get(2).(io.Writer).Write([]byte("fresh download"))
		}).
		Return(nil)
	mockLogger.On("Info", mock.Anything, mock.Anything).Return()

	err := Download(newDownloadContext(t, "db.bak", outFile), mockUploader, mockLogger)

	assert.NoError(t, err)
	contents, readErr := os.ReadFile(outFile)
	assert.NoError(t, readErr)
	assert.Equal(t, "fresh download", string(contents))
	assertOnlyFiles(t, dir, "db.bak")
}

func newUploadContext(t *testing.T, args ...string) *cli.Context {
	t.Helper()

	set := flag.NewFlagSet("test", 0)
	set.String("backupext", ".bak", "doc")
	set.String("keyprefix", "", "doc")
	set.Bool("compress", false, "doc")
	set.Bool("non-interactive", true, "doc")
	assert.NoError(t, set.Parse(args))

	return cli.NewContext(&cli.App{}, set, nil)
}

func TestUpload_SingleFileRootIsKeyedByItsName(t *testing.T) {
	file := filepath.Join(t.TempDir(), "db.bak")
	assert.NoError(t, os.WriteFile(file, []byte("test data"), 0o644))

	expectedKeys := map[string]string{
		"":        "db.bak",
		"backups": "backups/db.bak",
	}

	for keyPrefix, expectedKey := range expectedKeys {
		t.Run(expectedKey, func(t *testing.T) {
			mockUploader := new(MockUploader)
			mockLogger := NewMockLogger()
			mockUploader.On("FileExists", mock.Anything, expectedKey).Return(false, nil)
			mockUploader.On("Upload", mock.Anything, expectedKey, mock.Anything).Return(nil)
			mockLogger.On("Info", mock.Anything, mock.Anything).Return()

			err := Upload(newUploadContext(t, "--keyprefix", keyPrefix, file), mockUploader, mockLogger)

			assert.NoError(t, err)
			mockUploader.AssertExpectations(t)
		})
	}
}

func TestUpload_MatchesBackupExtensionWithoutDotAndIgnoringCase(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a.bak", "b.BAK", "c.sql", "dbak"} {
		assert.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("data"), 0o644))
	}

	mockUploader := new(MockUploader)
	mockLogger := NewMockLogger()
	mockUploader.On("FileExists", mock.Anything, mock.Anything).Return(false, nil)
	mockUploader.On("Upload", mock.Anything, mock.Anything, mock.Anything).Return(nil)
	mockLogger.On("Info", mock.Anything, mock.Anything).Return()

	err := Upload(newUploadContext(t, "--backupext", "bak", dir), mockUploader, mockLogger)

	assert.NoError(t, err)
	mockUploader.AssertNumberOfCalls(t, "Upload", 2)
	mockUploader.AssertCalled(t, "Upload", mock.Anything, "a.bak", mock.Anything)
	mockUploader.AssertCalled(t, "Upload", mock.Anything, "b.BAK", mock.Anything)
}

func TestUpload_RejectsEmptyBackupExtension(t *testing.T) {
	mockUploader := new(MockUploader)

	err := Upload(newUploadContext(t, "--backupext", "", t.TempDir()), mockUploader, NewMockLogger())

	assert.Error(t, err)
	mockUploader.AssertNotCalled(t, "Upload", mock.Anything, mock.Anything, mock.Anything)
}

func TestUpload_ProgressBarKeepsTheFileSeekable(t *testing.T) {
	dir := t.TempDir()
	assert.NoError(t, os.WriteFile(filepath.Join(dir, "db.bak"), []byte("test data"), 0o644))

	mockUploader := new(MockUploader)
	mockLogger := NewMockLogger()
	mockUploader.On("FileExists", mock.Anything, "db.bak").Return(false, nil)
	mockUploader.On("Upload", mock.Anything, "db.bak", mock.Anything).Return(nil)
	mockLogger.On("Info", mock.Anything, mock.Anything).Return()

	err := Upload(newUploadContext(t, "--non-interactive=false", dir), mockUploader, mockLogger)

	assert.NoError(t, err)
	assert.True(t, mockUploader.ReaderWasStreaming, "uploaders must still be able to read the file in parts")
	assert.Equal(t, "test data", mockUploader.UploadedData.String())
}

func TestWithProgress_ReportsBytesReadAnyWay(t *testing.T) {
	file, err := os.Open(writeTempFile(t, "0123456789"))
	assert.NoError(t, err)
	defer file.Close()

	var progress bytes.Buffer
	reader := withProgress(file, &progress)

	streaming, ok := reader.(readSeekerAt)
	require.True(t, ok)

	part := make([]byte, 4)
	_, err = streaming.ReadAt(part, 6)
	assert.NoError(t, err)
	assert.Equal(t, "6789", string(part))

	_, err = streaming.Read(part)
	assert.NoError(t, err)
	assert.Equal(t, 8, progress.Len())
}

func writeTempFile(t *testing.T, contents string) string {
	t.Helper()

	name := filepath.Join(t.TempDir(), "file")
	assert.NoError(t, os.WriteFile(name, []byte(contents), 0o644))

	return name
}
