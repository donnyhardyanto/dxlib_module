package user_photo

import (
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib_module/v2/module/credentials"
)

// A negative S3Config.Timeout gave every request an already expired context while the http client had no bound
// at all; it is refused when the store is made.
func TestNewS3StoreRefusesANegativeTimeout(t *testing.T) {
	cfg := S3Config{Endpoint: "127.0.0.1:1", Bucket: "photos", CredentialName: "s3/photos", Timeout: -time.Second}
	if _, err := NewS3Store(cfg, credentials.NewFixed(nil)); err == nil {
		t.Fatal("a negative Timeout was accepted")
	}
	cfg.Timeout = 0
	s, err := NewS3Store(cfg, credentials.NewFixed(nil))
	if err != nil {
		t.Fatal(err)
	}
	if s.cfg.Timeout != 30*time.Second {
		t.Fatalf("default timeout %s, want 30s", s.cfg.Timeout)
	}
}
