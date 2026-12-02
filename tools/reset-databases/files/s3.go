package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/minio/minio-go/v7"
	miniocreds "github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/donnyhardyanto/dxlib_module/v2/module/credentials"
)

// S3Config names a bucket of an S3-compatible store (tested against SeaweedFS). The keys come from a
// credentials.Provider, never from here.
type S3Config struct {
	// Endpoint is host:port of the S3 API.
	Endpoint string
	// Secure uses HTTPS.
	Secure bool
	// Region defaults to us-east-1.
	Region string
	// Bucket must exist; it is never created here.
	Bucket string
	// CredentialName is asked of the provider: Username is the access key id, Password the secret key.
	CredentialName string
	// Transport defaults to http.DefaultTransport.
	Transport http.RoundTripper
}

var bucketPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.\-]{1,61}[a-z0-9]$`)

// S3 is a Store on one bucket.
type S3 struct {
	cfg    S3Config
	client *minio.Client
}

var _ Store = (*S3)(nil)

// NewS3 returns a store on the bucket; it sends nothing.
func NewS3(cfg S3Config, provider credentials.Provider) (*S3, error) {
	if provider == nil || cfg.Endpoint == "" || cfg.CredentialName == "" {
		return nil, errors.New("files: NewS3 needs a credentials.Provider, S3Config.Endpoint and S3Config.CredentialName")
	}
	if !bucketPattern.MatchString(cfg.Bucket) {
		return nil, fmt.Errorf("files: S3Config.Bucket %q is not a bucket name", cfg.Bucket)
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	if cfg.Transport == nil {
		cfg.Transport = http.DefaultTransport
	}
	client, err := minio.New(cfg.Endpoint, &minio.Options{Creds: miniocreds.New(&providerCreds{provider: provider, name: cfg.CredentialName}),
		Secure: cfg.Secure, Region: cfg.Region, Transport: cfg.Transport, BucketLookup: minio.BucketLookupPath})
	if err != nil {
		return nil, fmt.Errorf("files: S3 client for %s: %w", cfg.Endpoint, err)
	}
	return &S3{cfg: cfg, client: client}, nil
}

type providerCreds struct {
	provider credentials.Provider
	name     string
	mu       sync.Mutex
	expires  time.Time
}

func (p *providerCreds) RetrieveWithCredContext(cc *miniocreds.CredContext) (miniocreds.Value, error) {
	ctx := context.Background()
	if cc != nil && cc.Context != nil {
		ctx = cc.Context
	}
	c, err := p.provider.Credential(ctx, p.name)
	if err != nil {
		return miniocreds.Value{}, fmt.Errorf("files: credential %q from the provider: %w", p.name, err)
	}
	if c.Username == "" || c.Password == "" {
		return miniocreds.Value{}, fmt.Errorf("files: credential %q has no access key or no secret key", p.name)
	}
	p.mu.Lock()
	p.expires = c.ExpiresAt
	p.mu.Unlock()
	return miniocreds.Value{AccessKeyID: c.Username, SecretAccessKey: c.Password, Expiration: c.ExpiresAt, SignerType: miniocreds.SignatureV4}, nil
}

func (p *providerCreds) Retrieve() (miniocreds.Value, error) { return p.RetrieveWithCredContext(nil) }

func (p *providerCreds) IsExpired() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.expires.IsZero() && time.Now().Add(30*time.Second).After(p.expires)
}

// Describe names the bucket and the endpoint.
func (s *S3) Describe() string {
	return fmt.Sprintf("S3 bucket %s at %s", s.cfg.Bucket, s.cfg.Endpoint)
}

func (s *S3) fail(op, key string, err error) error {
	if r := minio.ToErrorResponse(err); r.Code != "" {
		return fmt.Errorf("S3 %s of %s/%s at %s refused: HTTP %d %s: %s", op, s.cfg.Bucket, key, s.cfg.Endpoint, r.StatusCode, r.Code, r.Message)
	}
	return fmt.Errorf("S3 %s of %s/%s at %s: %w", op, s.cfg.Bucket, key, s.cfg.Endpoint, err)
}

// List returns every object under the prefix.
func (s *S3) List(ctx context.Context, prefix string) ([]Object, error) {
	var out []Object
	for o := range s.client.ListObjects(ctx, s.cfg.Bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if o.Err != nil {
			return nil, s.fail("listing", prefix, o.Err)
		}
		out = append(out, Object{Key: o.Key, Size: o.Size, ETag: o.ETag, LastModified: o.LastModified})
	}
	return out, nil
}

// Open reads an object.
func (s *S3) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	o, err := s.client.GetObject(ctx, s.cfg.Bucket, key, minio.GetObjectOptions{})
	if err == nil {
		_, err = o.Stat()
	}
	if err != nil {
		return nil, s.fail("read", key, err)
	}
	return o, nil
}

// Put stores e.Size bytes with the entry's content type and metadata, and the sha256 as metadata.
func (s *S3) Put(ctx context.Context, key string, r io.Reader, e Entry) error {
	meta := map[string]string{}
	for k, v := range e.Metadata {
		meta[k] = v
	}
	if e.SHA256 != "" {
		meta["sha256"] = e.SHA256
	}
	_, err := s.client.PutObject(ctx, s.cfg.Bucket, key, r, e.Size, minio.PutObjectOptions{ContentType: e.ContentType, UserMetadata: meta})
	if err != nil {
		return s.fail("put", key, err)
	}
	return nil
}

// Delete removes an object.
func (s *S3) Delete(ctx context.Context, key string) error {
	if err := s.client.RemoveObject(ctx, s.cfg.Bucket, key, minio.RemoveObjectOptions{}); err != nil {
		return s.fail("delete", key, err)
	}
	return nil
}
