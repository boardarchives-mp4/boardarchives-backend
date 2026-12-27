// Package storage keeps files in an S3-compatible bucket such as Cloudflare R2.
package storage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"time"

	"boardarchives-backend/internal/domain"
	"boardarchives-backend/internal/usecase"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
)

type Config struct {
	Endpoint        string // called by this backend
	PublicEndpoint  string // put in signed URLs; defaults to Endpoint
	Region          string
	Bucket          string
	AccessKeyID     string
	SecretAccessKey string
}

type S3 struct {
	client  *s3.Client
	presign *s3.PresignClient
	bucket  string
}

var _ usecase.Storage = (*S3)(nil)

func New(c Config) *S3 {
	client := func(endpoint string) *s3.Client {
		return s3.New(s3.Options{
			BaseEndpoint: aws.String(endpoint),
			Region:       c.Region,
			Credentials:  credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.SecretAccessKey, ""),
			UsePathStyle: true,
			// By default the SDK signs a checksum that browsers would not send.
			RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
			ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
		})
	}
	public := c.PublicEndpoint
	if public == "" {
		public = c.Endpoint
	}
	return &S3{client(c.Endpoint), s3.NewPresignClient(client(public)), c.Bucket}
}

// PresignPut signs the content type and the exact size: a file that differs
// from what was declared is refused by the bucket.
func (s *S3) PresignPut(ctx context.Context, key, contentType string, size int64, ttl time.Duration) (usecase.PresignedPut, error) {
	expires := time.Now().Add(ttl)
	r, err := s.presign.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket: &s.bucket, Key: &key, ContentType: &contentType, ContentLength: &size,
	}, s3.WithPresignExpires(ttl))
	if err != nil {
		return usecase.PresignedPut{}, err
	}
	return usecase.PresignedPut{URL: r.URL, Headers: map[string]string{"Content-Type": contentType}, ExpiresAt: expires}, nil
}

func (s *S3) PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error) {
	r, err := s.presign.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &key}, s3.WithPresignExpires(ttl))
	if err != nil {
		return "", err
	}
	return r.URL, nil
}

func (s *S3) Size(ctx context.Context, key string) (int64, error) {
	out, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.bucket, Key: &key})
	if err != nil {
		return 0, missing(err)
	}
	return aws.ToInt64(out.ContentLength), nil
}

func (s *S3) Download(ctx context.Context, key, path string) error {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &key})
	if err != nil {
		return missing(err)
	}
	defer out.Body.Close()
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, out.Body)
	return errors.Join(err, f.Close())
}

func (s *S3) Upload(ctx context.Context, key, path, contentType string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = s.client.PutObject(ctx, &s3.PutObjectInput{Bucket: &s.bucket, Key: &key, Body: f, ContentType: &contentType})
	return err
}

func (s *S3) Delete(ctx context.Context, keys ...string) error {
	for _, key := range keys {
		if _, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.bucket, Key: &key}); err != nil && missing(err) != domain.ErrFileMissing {
			return err
		}
	}
	return nil
}

// CreateBucket is for local development.
func (s *S3) CreateBucket(ctx context.Context) error {
	_, err := s.client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &s.bucket})
	var e smithy.APIError
	if errors.As(err, &e) && (e.ErrorCode() == "BucketAlreadyOwnedByYou" || e.ErrorCode() == "BucketAlreadyExists") {
		return nil
	}
	return err
}

func missing(err error) error {
	var status interface{ HTTPStatusCode() int }
	var api smithy.APIError
	if errors.As(err, &api) && api.ErrorCode() == "NoSuchBucket" {
		return err // a configuration mistake, not a missing file
	}
	if errors.As(err, &status) && status.HTTPStatusCode() == http.StatusNotFound {
		return domain.ErrFileMissing
	}
	return err
}
