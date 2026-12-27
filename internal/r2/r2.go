// Package r2 uploads and deletes migrated file bytes in Cloudflare R2 via its
// S3-compatible API. The bucket/key namespace used here is entirely owned by
// misskey-files-proxy and is deliberately kept separate from anything Misskey's
// own built-in objectStorage feature might use.
package r2

import (
	"context"
	"fmt"
	"io"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/nananek/misskey-files-proxy/internal/config"
)

// Client uploads and deletes objects in a single R2 bucket under a configured key prefix.
type Client struct {
	s3            *s3.Client
	bucket        string
	keyPrefix     string
	publicBaseURL string
}

// New builds an R2 client from configuration. If cfg.Endpoint is empty, the
// standard per-account R2 S3 API endpoint is derived from cfg.AccountID.
func New(cfg config.R2) (*Client, error) {
	endpoint := cfg.Endpoint
	if endpoint == "" {
		if cfg.AccountID == "" {
			return nil, fmt.Errorf("r2: either endpoint or accountId must be set")
		}
		endpoint = fmt.Sprintf("https://%s.r2.cloudflarestorage.com", cfg.AccountID)
	}
	if cfg.Bucket == "" {
		return nil, fmt.Errorf("r2: bucket must be set")
	}

	client := s3.New(s3.Options{
		Region:       "auto",
		BaseEndpoint: aws.String(endpoint),
		UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider(
			cfg.AccessKeyID, cfg.SecretAccessKey, ""),
	})

	return &Client{
		s3:            client,
		bucket:        cfg.Bucket,
		keyPrefix:     cfg.KeyPrefix,
		publicBaseURL: cfg.PublicBaseURL,
	}, nil
}

// ObjectKey returns the R2 object key this tool uses for a given Misskey access key.
func (c *Client) ObjectKey(accessKey string) string {
	return c.keyPrefix + accessKey
}

// PublicURL returns the public URL an already-migrated object is served from.
func (c *Client) PublicURL(r2Key string) string {
	return c.publicBaseURL + "/" + r2Key
}

// UploadParams describes one object to upload.
type UploadParams struct {
	Key                string
	Body               io.Reader
	ContentType        string
	ContentDisposition string
}

// Upload puts a single object into the bucket, setting the same Content-Type and
// Content-Disposition it should be served with afterwards, plus a long-lived
// Cache-Control matching Misskey's own immutable-file convention, so that once a
// key is migrated the proxy server only ever needs to issue a redirect.
func (c *Client) Upload(ctx context.Context, p UploadParams) error {
	_, err := c.s3.PutObject(ctx, &s3.PutObjectInput{
		Bucket:             aws.String(c.bucket),
		Key:                aws.String(p.Key),
		Body:               p.Body,
		ContentType:        aws.String(p.ContentType),
		ContentDisposition: aws.String(p.ContentDisposition),
		CacheControl:       aws.String("max-age=31536000, immutable"),
	})
	if err != nil {
		return fmt.Errorf("r2: put object %q: %w", p.Key, err)
	}
	return nil
}

// DeleteObject deletes a single object from the bucket. S3-compatible
// DeleteObject is idempotent: deleting a key that is already absent succeeds.
func (c *Client) DeleteObject(ctx context.Context, key string) error {
	_, err := c.s3.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(c.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return fmt.Errorf("r2: delete object %q: %w", key, err)
	}
	return nil
}
