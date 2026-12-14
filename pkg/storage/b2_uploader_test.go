package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeB2Writer mimics blazer's Writer: Close saves whatever was written,
// unless the writer's context has already been canceled.
type fakeB2Writer struct {
	ctx       context.Context
	buffer    bytes.Buffer
	committed *string
}

func (w *fakeB2Writer) Write(p []byte) (int, error) {
	return w.buffer.Write(p)
}

func (w *fakeB2Writer) Close() error {
	if err := w.ctx.Err(); err != nil {
		return err
	}

	*w.committed = w.buffer.String()

	return nil
}

func fakeB2Opener(committed *string) func(context.Context) io.WriteCloser {
	return func(ctx context.Context) io.WriteCloser {
		return &fakeB2Writer{ctx: ctx, committed: committed}
	}
}

func TestWriteAndCommit_FailedReadSavesNothing(t *testing.T) {
	committed := new(string)
	*committed = "<nothing saved>"

	reader := &failingReader{data: []byte("first half"), err: errors.New("disk read failed")}
	err := writeAndCommit(context.Background(), fakeB2Opener(committed), reader)

	assert.ErrorContains(t, err, "disk read failed")
	assert.Equal(t, "<nothing saved>", *committed)
}

func TestWriteAndCommit_SuccessfulReadSavesEverything(t *testing.T) {
	committed := new(string)

	err := writeAndCommit(context.Background(), fakeB2Opener(committed), strings.NewReader("whole backup"))

	require.NoError(t, err)
	assert.Equal(t, "whole backup", *committed)
}

func TestNewB2Uploader_RequiresCredentials(t *testing.T) {
	t.Setenv("B2_KEY_ID", "")
	t.Setenv("B2_APP_KEY", "")

	_, err := NewB2Uploader("bucket", nopLogger{})

	assert.ErrorContains(t, err, "B2_KEY_ID")
}
