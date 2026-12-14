package storage

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func useAWSProfileRegion(t *testing.T, region string) {
	t.Helper()

	configFile := filepath.Join(t.TempDir(), "config")
	require.NoError(t, os.WriteFile(configFile, []byte("[default]\nregion = "+region+"\n"), 0o600))
	t.Setenv("AWS_CONFIG_FILE", configFile)
}

func s3RegionFor(t *testing.T, flagRegion string) string {
	t.Helper()

	cfg, err := newS3Config(context.Background(), flagRegion)
	require.NoError(t, err)

	return cfg.Region
}

func TestNewS3Config_DefaultsToUSEast1WhenNothingIsConfigured(t *testing.T) {
	isolateAWSConfig(t)

	assert.Equal(t, "us-east-1", s3RegionFor(t, ""))
}

func TestNewS3Config_UsesTheAWSProfileRegion(t *testing.T) {
	isolateAWSConfig(t)
	useAWSProfileRegion(t, "eu-west-1")

	assert.Equal(t, "eu-west-1", s3RegionFor(t, ""))
}

func TestNewS3Config_AWSRegionOverridesTheProfile(t *testing.T) {
	isolateAWSConfig(t)
	useAWSProfileRegion(t, "eu-west-1")
	t.Setenv("AWS_REGION", "us-west-2")

	assert.Equal(t, "us-west-2", s3RegionFor(t, ""))
}

func TestNewS3Config_FlagOverridesEverything(t *testing.T) {
	isolateAWSConfig(t)
	useAWSProfileRegion(t, "eu-west-1")
	t.Setenv("AWS_REGION", "us-west-2")

	assert.Equal(t, "ap-south-1", s3RegionFor(t, "ap-south-1"))
}
