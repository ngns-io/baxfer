package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/ngns-io/baxfer/pkg/logger"
)

type B2S3Uploader struct {
	*S3CompatibleUploader
}

func NewB2S3Uploader(region, bucket string, log logger.Logger) (*B2S3Uploader, error) {
	keyID := os.Getenv("B2_KEY_ID")
	appKey := os.Getenv("B2_APP_KEY")

	if keyID == "" || appKey == "" {
		return nil, errors.New("missing B2 credentials: set B2_KEY_ID and B2_APP_KEY")
	}

	region = b2s3Region(region)
	endpoint := fmt.Sprintf("https://s3.%s.backblazeb2.com", region)

	client, err := newB2S3Client(context.Background(), region, endpoint, keyID, appKey)
	if err != nil {
		return nil, err
	}

	uploader := &B2S3Uploader{
		S3CompatibleUploader: NewS3CompatibleUploader(
			client,
			bucket,
			"b2s3",
			log,
			100*1024*1024, // 100MB part size
			5,             // concurrency
		),
	}

	log.Info("Initialized storage provider",
		"provider", "Backblaze B2 S3",
		"region", region,
		"bucket", bucket)

	return uploader, nil
}

// b2s3Region picks the region from the --region flag, then B2_REGION, then
// AWS_REGION (still honored for existing setups), then defaults to
// us-west-002.
func b2s3Region(flagRegion string) string {
	for _, region := range []string{flagRegion, os.Getenv("B2_REGION"), os.Getenv("AWS_REGION")} {
		if region != "" {
			return region
		}
	}

	return "us-west-002"
}

func newB2S3Client(ctx context.Context, region, endpoint, keyID, appKey string, optFns ...func(*s3.Options)) (*s3.Client, error) {
	// The region must reach the SDK as well as the endpoint URL: requests are
	// signed with it, and without one every request fails.
	cfg, err := config.LoadDefaultConfig(ctx,
		config.WithRegion(region),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(keyID, appKey, "")),
	)
	if err != nil {
		return nil, err
	}

	endpointOptions := func(o *s3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = true
	}

	return s3.NewFromConfig(cfg, append([]func(*s3.Options){endpointOptions}, optFns...)...), nil
}

func (u *B2S3Uploader) Upload(ctx context.Context, key string, reader io.Reader, size int64) error {
	input := &s3.PutObjectInput{
		Bucket:            &u.Bucket,
		Key:               &key,
		Body:              reader,
		ContentLength:     aws.Int64(size),
		ChecksumAlgorithm: types.ChecksumAlgorithmCrc32,
	}

	_, err := u.Uploader.Upload(ctx, input)
	return err
}
