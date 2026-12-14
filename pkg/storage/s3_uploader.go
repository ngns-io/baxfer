package storage

import (
	"context"
	"io"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/ngns-io/baxfer/pkg/logger"
)

type S3Uploader struct {
	*S3CompatibleUploader
}

func NewS3Uploader(region, bucket string, log logger.Logger) (*S3Uploader, error) {
	cfg, err := newS3Config(context.Background(), region)
	if err != nil {
		return nil, err
	}

	client := s3.NewFromConfig(cfg)

	uploader := &S3Uploader{
		S3CompatibleUploader: NewS3CompatibleUploader(
			client,
			bucket,
			"s3",
			log,
			100*1024*1024, // 100MB part size
			10,            // concurrency
		),
	}

	log.Info("Initialized storage provider",
		"provider", "AWS S3",
		"region", cfg.Region,
		"bucket", bucket)

	return uploader, nil
}

// newS3Config loads the AWS configuration. The region comes from the --region
// flag if given, otherwise from the SDK's usual sources (AWS_REGION, then the
// AWS profile), and only falls back to us-east-1 when none of them set one.
func newS3Config(ctx context.Context, region string) (aws.Config, error) {
	var options []func(*config.LoadOptions) error
	if region != "" {
		options = append(options, config.WithRegion(region))
	}

	cfg, err := config.LoadDefaultConfig(ctx, options...)
	if err != nil {
		return aws.Config{}, err
	}

	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}

	return cfg, nil
}

func (u *S3Uploader) Upload(ctx context.Context, key string, reader io.Reader, size int64) error {
	_, err := u.Uploader.Upload(ctx, &s3.PutObjectInput{
		Bucket:            &u.Bucket,
		Key:               &key,
		Body:              reader,
		ContentLength:     aws.Int64(size),
		ChecksumAlgorithm: types.ChecksumAlgorithmCrc32,
	})
	return err
}
