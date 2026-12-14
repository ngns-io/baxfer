package storage

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestB2S3Region_Precedence(t *testing.T) {
	isolateAWSConfig(t)
	assert.Equal(t, "us-west-002", b2s3Region(""))

	t.Setenv("AWS_REGION", "us-west-001")
	assert.Equal(t, "us-west-001", b2s3Region(""))

	t.Setenv("B2_REGION", "eu-central-003")
	assert.Equal(t, "eu-central-003", b2s3Region(""))

	assert.Equal(t, "us-east-005", b2s3Region("us-east-005"))
}

func TestB2S3Client_SignsWithItsRegionWhenNoAWSRegionIsConfigured(t *testing.T) {
	isolateAWSConfig(t)
	fake := newFakeS3(t)

	client, err := newB2S3Client(context.Background(), "us-west-002", fake.URL(), "key-id", "app-key",
		func(o *s3.Options) { o.HTTPClient = fake.HTTPClient() })
	require.NoError(t, err)

	uploader := &B2S3Uploader{NewS3CompatibleUploader(client, "bucket", "b2s3", nopLogger{}, 5*1024*1024, 1)}

	exists, err := uploader.FileExists(context.Background(), "x.bak")

	require.NoError(t, err)
	assert.False(t, exists)
	require.Len(t, fake.Requests(), 1)
	assert.Equal(t, "us-west-002", fake.Requests()[0].SigningRegion)
}

func TestNewB2S3Uploader_RequiresCredentials(t *testing.T) {
	t.Setenv("B2_KEY_ID", "")
	t.Setenv("B2_APP_KEY", "")

	_, err := NewB2S3Uploader("", "bucket", nopLogger{})

	assert.ErrorContains(t, err, "B2_KEY_ID")
	assert.ErrorContains(t, err, "B2_APP_KEY")
}
