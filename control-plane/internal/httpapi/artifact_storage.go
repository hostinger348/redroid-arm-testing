package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"os"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

type s3Artifacts struct {
	client *minio.Client
	bucket string
}

// An unset endpoint allows the local single-instance control plane to store
// reports in PostgreSQL. Deployed systems configure a tenant-scoped S3 bucket.
func configuredArtifactStore() (*s3Artifacts, error) {
	endpoint := os.Getenv("ZELODROID_ARTIFACT_S3_ENDPOINT")
	if endpoint == "" {
		return nil, nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Path != "" && u.Path != "/" {
		return nil, fmt.Errorf("invalid S3 artifact endpoint")
	}
	if u.Scheme == "http" && u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost" && u.Hostname() != "::1" {
		return nil, fmt.Errorf("remote S3 artifact endpoint requires HTTPS")
	}
	bucket := os.Getenv("ZELODROID_ARTIFACT_S3_BUCKET")
	access, secret := os.Getenv("ZELODROID_ARTIFACT_S3_ACCESS_KEY"), os.Getenv("ZELODROID_ARTIFACT_S3_SECRET_KEY")
	if bucket == "" || access == "" || secret == "" {
		return nil, fmt.Errorf("artifact S3 configuration incomplete")
	}
	client, err := minio.New(u.Host, &minio.Options{Creds: credentials.NewStaticV4(access, secret, ""), Secure: u.Scheme == "https"})
	if err != nil {
		return nil, err
	}
	return &s3Artifacts{client: client, bucket: bucket}, nil
}
func (s *s3Artifacts) put(ctx context.Context, key, kind string, data []byte) error {
	_, err := s.client.PutObject(ctx, s.bucket, key, bytes.NewReader(data), int64(len(data)), minio.PutObjectOptions{ContentType: kind})
	return err
}
func (s *s3Artifacts) get(ctx context.Context, key, digest string) ([]byte, error) {
	object, err := s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}
	defer object.Close()
	data, err := io.ReadAll(io.LimitReader(object, (100<<20)+1))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	if len(data) > 100<<20 || hex.EncodeToString(sum[:]) != digest {
		return nil, fmt.Errorf("artifact integrity verification failed")
	}
	return data, nil
}
