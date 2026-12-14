package storage

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
)

func newPruneContext(t *testing.T, out io.Writer, args ...string) *cli.Context {
	t.Helper()

	set := flag.NewFlagSet("test", 0)
	set.String("age", "", "doc")
	set.String("keyprefix", "", "doc")
	set.String("backupext", ".bak", "doc")
	set.Bool("dry-run", false, "doc")
	require.NoError(t, set.Parse(args))

	return cli.NewContext(&cli.App{Writer: out}, set, nil)
}

func oldFileInfo() *FileInfo {
	return &FileInfo{LastModified: time.Now().Add(-48 * time.Hour)}
}

func TestPrune(t *testing.T) {
	mockUploader := new(MockUploader)
	mockLogger := NewMockLogger()

	mockUploader.On("List", mock.Anything, "").Return([]string{"old1.bak", "old2.bak"}, nil)
	mockUploader.On("GetFileInfo", mock.Anything, mock.Anything).Return(oldFileInfo(), nil)
	mockUploader.On("Delete", mock.Anything, mock.Anything).Return(nil)
	mockLogger.On("Info", mock.Anything, mock.Anything).Return()

	err := Prune(newPruneContext(t, io.Discard, "--age", "24h"), mockUploader, mockLogger)

	assert.NoError(t, err)
	mockUploader.AssertNumberOfCalls(t, "Delete", 2)
	mockLogger.AssertExpectations(t)
}

func TestPrune_RejectsNonPositiveAge(t *testing.T) {
	for _, age := range []string{"0s", "-1h"} {
		t.Run(age, func(t *testing.T) {
			mockUploader := new(MockUploader)

			err := Prune(newPruneContext(t, io.Discard, "--age", age), mockUploader, NewMockLogger())

			assert.Error(t, err)
			mockUploader.AssertNotCalled(t, "List", mock.Anything, mock.Anything)
		})
	}
}

func TestPrune_RejectsEmptyBackupExtension(t *testing.T) {
	mockUploader := new(MockUploader)

	err := Prune(newPruneContext(t, io.Discard, "--age", "24h", "--backupext", ""), mockUploader, NewMockLogger())

	assert.Error(t, err)
	mockUploader.AssertNotCalled(t, "List", mock.Anything, mock.Anything)
}

func TestPrune_TreatsKeyPrefixAsFolder(t *testing.T) {
	prefixes := map[string]string{
		"db":        "db/",
		"/backups/": "backups/",
		"a//b":      "a/b/",
	}

	for keyPrefix, listedPrefix := range prefixes {
		t.Run(keyPrefix, func(t *testing.T) {
			mockUploader := new(MockUploader)
			mockLogger := NewMockLogger()
			mockUploader.On("List", mock.Anything, listedPrefix).Return([]string{}, nil)

			err := Prune(newPruneContext(t, io.Discard, "--age", "24h", "--keyprefix", keyPrefix), mockUploader, mockLogger)

			assert.NoError(t, err)
			mockUploader.AssertExpectations(t)
		})
	}
}

func TestPrune_OnlyDeletesBackupFiles(t *testing.T) {
	mockUploader := new(MockUploader)
	mockLogger := NewMockLogger()

	keys := []string{"db/a.bak", "db/a.zip", "db/notes.txt", "db/b.bak.partial", "db/c.sql"}
	mockUploader.On("List", mock.Anything, "db/").Return(keys, nil)
	mockUploader.On("GetFileInfo", mock.Anything, mock.Anything).Return(oldFileInfo(), nil)
	mockUploader.On("Delete", mock.Anything, mock.Anything).Return(nil)
	mockLogger.On("Info", mock.Anything, mock.Anything).Return()

	err := Prune(newPruneContext(t, io.Discard, "--age", "24h", "--keyprefix", "db"), mockUploader, mockLogger)

	assert.NoError(t, err)
	mockUploader.AssertNumberOfCalls(t, "Delete", 2)
	mockUploader.AssertCalled(t, "Delete", mock.Anything, "db/a.bak")
	mockUploader.AssertCalled(t, "Delete", mock.Anything, "db/a.zip")
}

func TestPrune_KeepsFilesNewerThanAge(t *testing.T) {
	mockUploader := new(MockUploader)
	mockLogger := NewMockLogger()

	mockUploader.On("List", mock.Anything, "").Return([]string{"recent.bak"}, nil)
	mockUploader.On("GetFileInfo", mock.Anything, "recent.bak").Return(&FileInfo{LastModified: time.Now()}, nil)
	mockLogger.On("Info", mock.Anything, mock.Anything).Return()

	err := Prune(newPruneContext(t, io.Discard, "--age", "24h"), mockUploader, mockLogger)

	assert.NoError(t, err)
	mockUploader.AssertNotCalled(t, "Delete", mock.Anything, mock.Anything)
}

func TestPrune_DryRunDeletesNothing(t *testing.T) {
	mockUploader := new(MockUploader)
	mockLogger := NewMockLogger()

	mockUploader.On("List", mock.Anything, "").Return([]string{"old1.bak", "old2.zip"}, nil)
	mockUploader.On("GetFileInfo", mock.Anything, mock.Anything).Return(oldFileInfo(), nil)
	mockLogger.On("Info", mock.Anything, mock.Anything).Return()

	var out bytes.Buffer
	err := Prune(newPruneContext(t, &out, "--age", "24h", "--dry-run"), mockUploader, mockLogger)

	assert.NoError(t, err)
	mockUploader.AssertNotCalled(t, "Delete", mock.Anything, mock.Anything)
	assert.Contains(t, out.String(), "Would delete old1.bak")
	assert.Contains(t, out.String(), "Would delete old2.zip")
}

func TestPrune_ListError(t *testing.T) {
	mockUploader := new(MockUploader)
	mockLogger := NewMockLogger()

	expectedErr := errors.New("list failed")
	mockUploader.On("List", mock.Anything, "").Return([]string{}, expectedErr)
	mockLogger.On("Error", mock.Anything, mock.Anything).Return()

	err := Prune(newPruneContext(t, io.Discard, "--age", "24h"), mockUploader, mockLogger)

	assert.ErrorIs(t, err, expectedErr)
	mockUploader.AssertExpectations(t)
}

func TestPrune_ContinuesPastFailuresButReturnsThem(t *testing.T) {
	mockUploader := new(MockUploader)
	mockLogger := NewMockLogger()

	infoErr := errors.New("head failed")
	deleteErr := errors.New("delete failed")
	mockUploader.On("List", mock.Anything, "").Return([]string{"a.bak", "b.bak", "c.bak"}, nil)
	mockUploader.On("GetFileInfo", mock.Anything, "a.bak").Return((*FileInfo)(nil), infoErr)
	mockUploader.On("GetFileInfo", mock.Anything, mock.Anything).Return(oldFileInfo(), nil)
	mockUploader.On("Delete", mock.Anything, "b.bak").Return(deleteErr)
	mockUploader.On("Delete", mock.Anything, "c.bak").Return(nil)
	mockLogger.On("Error", mock.Anything, mock.Anything).Return()
	mockLogger.On("Info", mock.Anything, mock.Anything).Return()

	err := Prune(newPruneContext(t, io.Discard, "--age", "24h"), mockUploader, mockLogger)

	assert.ErrorIs(t, err, infoErr)
	assert.ErrorIs(t, err, deleteErr)
	mockUploader.AssertCalled(t, "Delete", mock.Anything, "c.bak")
}

func TestPrune_MatchesBackupExtensionWithoutDotAndIgnoringCase(t *testing.T) {
	mockUploader := new(MockUploader)
	mockLogger := NewMockLogger()

	mockUploader.On("List", mock.Anything, "").Return([]string{"a.bak", "B.BAK", "c.ZIP", "notes.txt", "dbak"}, nil)
	mockUploader.On("GetFileInfo", mock.Anything, mock.Anything).Return(oldFileInfo(), nil)
	mockUploader.On("Delete", mock.Anything, mock.Anything).Return(nil)
	mockLogger.On("Info", mock.Anything, mock.Anything).Return()

	err := Prune(newPruneContext(t, io.Discard, "--age", "24h", "--backupext", "bak"), mockUploader, mockLogger)

	assert.NoError(t, err)
	mockUploader.AssertNumberOfCalls(t, "Delete", 3)
	mockUploader.AssertNotCalled(t, "Delete", mock.Anything, "notes.txt")
	mockUploader.AssertNotCalled(t, "Delete", mock.Anything, "dbak")
}
