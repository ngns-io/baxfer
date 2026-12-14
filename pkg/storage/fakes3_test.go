package storage

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type recordedS3Request struct {
	Method               string
	Path                 string
	Query                string
	ContentLength        int64
	TransferEncoding     []string
	DecodedContentLength string
	SigningRegion        string
	BodySize             int64
}

// fakeS3 is a minimal S3 endpoint that records every request. Like real S3,
// it rejects uploads that do not declare a Content-Length.
type fakeS3 struct {
	server   *httptest.Server
	mu       sync.Mutex
	requests []recordedS3Request
}

func newFakeS3(t *testing.T) *fakeS3 {
	t.Helper()

	fake := &fakeS3{}
	fake.server = httptest.NewTLSServer(http.HandlerFunc(fake.handle))
	t.Cleanup(fake.server.Close)

	return fake
}

func (f *fakeS3) handle(w http.ResponseWriter, r *http.Request) {
	bodySize, _ := io.Copy(io.Discard, r.Body)

	f.mu.Lock()
	f.requests = append(f.requests, recordedS3Request{
		Method:               r.Method,
		Path:                 r.URL.Path,
		Query:                r.URL.RawQuery,
		ContentLength:        r.ContentLength,
		TransferEncoding:     r.TransferEncoding,
		DecodedContentLength: r.Header.Get("X-Amz-Decoded-Content-Length"),
		SigningRegion:        signingRegion(r.Header.Get("Authorization")),
		BodySize:             bodySize,
	})
	f.mu.Unlock()

	query := r.URL.Query()

	switch {
	case r.Method == http.MethodHead:
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodPut && r.ContentLength < 0:
		w.WriteHeader(http.StatusLengthRequired)
		_, _ = w.Write([]byte(`<Error><Code>MissingContentLength</Code><Message>You must provide the Content-Length HTTP header.</Message></Error>`))
	case r.Method == http.MethodPost && query.Has("uploads"):
		_, _ = w.Write([]byte(`<InitiateMultipartUploadResult><UploadId>upload-1</UploadId></InitiateMultipartUploadResult>`))
	case r.Method == http.MethodPost && query.Has("uploadId"):
		_, _ = w.Write([]byte(`<CompleteMultipartUploadResult><ETag>"done"</ETag></CompleteMultipartUploadResult>`))
	default:
		w.Header().Set("ETag", `"etag"`)
		w.WriteHeader(http.StatusOK)
	}
}

// signingRegion extracts the region from a SigV4 Authorization header:
// "AWS4-HMAC-SHA256 Credential=<key>/<date>/<region>/s3/aws4_request, ...".
func signingRegion(authorization string) string {
	_, credential, found := strings.Cut(authorization, "Credential=")
	if !found {
		return ""
	}

	parts := strings.Split(credential, "/")
	if len(parts) < 3 {
		return ""
	}

	return parts[2]
}

func (f *fakeS3) Requests() []recordedS3Request {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]recordedS3Request(nil), f.requests...)
}

func (f *fakeS3) URL() string {
	return f.server.URL
}

func (f *fakeS3) HTTPClient() *http.Client {
	return f.server.Client()
}

// Client returns an S3 client that talks to the fake, as an S3-compatible
// provider's client would talk to its custom endpoint.
func (f *fakeS3) Client(region string) *s3.Client {
	return s3.New(s3.Options{
		Region:       region,
		BaseEndpoint: aws.String(f.URL()),
		UsePathStyle: true,
		Credentials:  credentials.NewStaticCredentialsProvider("key-id", "secret", ""),
		HTTPClient:   f.HTTPClient(),
	})
}

// isolateAWSConfig stops tests from picking up the developer's own AWS
// region, profile, or credentials.
func isolateAWSConfig(t *testing.T) {
	t.Helper()

	for _, name := range []string{"AWS_REGION", "AWS_DEFAULT_REGION", "AWS_PROFILE", "B2_REGION"} {
		t.Setenv(name, "")
	}

	t.Setenv("AWS_CONFIG_FILE", os.DevNull)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", os.DevNull)
}
