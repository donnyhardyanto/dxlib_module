package files_test

// This test runs against a real S3 API, as tools/test-seaweedfs.sh starts one (SeaweedFS). It makes a bucket of its
// own with the admin identity and works in it with the same identity. Without the variables it is skipped.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	miniocreds "github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/donnyhardyanto/dxlib_module/v2/module/credentials"
	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/files"
	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/marker"
)

func entryOf(name, content string) files.Entry {
	s := sha256.Sum256([]byte(content))
	return files.Entry{Name: name, SHA256: hex.EncodeToString(s[:]), Size: int64(len(content)), ContentType: "text/plain", Metadata: map[string]string{"set": "t"}}
}

func TestS3PlanApplyAndMarker(t *testing.T) {
	addr := os.Getenv("DXLIB_MODULE_TEST_S3")
	if addr == "" {
		t.Skip("DXLIB_MODULE_TEST_S3 is not set; run tools/test-seaweedfs.sh")
	}
	key, secret := os.Getenv("DXLIB_MODULE_TEST_S3_ADMIN_KEY"), os.Getenv("DXLIB_MODULE_TEST_S3_ADMIN_SECRET")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	bucket := "reset-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	admin, err := minio.New(addr, &minio.Options{Creds: miniocreds.NewStaticV4(key, secret, "")})
	if err != nil {
		t.Fatal(err)
	}
	// The volume server registers a little after the gateway answers.
	for i := 0; ; i++ {
		if err = admin.MakeBucket(ctx, bucket, minio.MakeBucketOptions{}); err == nil {
			break
		}
		if i > 50 {
			t.Fatalf("making the bucket %s: %v", bucket, err)
		}
		time.Sleep(200 * time.Millisecond)
	}

	store, err := files.NewS3(files.S3Config{Endpoint: addr, Bucket: bucket, CredentialName: "seed"},
		credentials.NewFixed(map[string]credentials.Credential{"seed": {Username: key, Password: secret}}))
	if err != nil {
		t.Fatal(err)
	}
	mk := &marker.Objects{Store: store}
	if holds, err := mk.HoldsData(ctx); err != nil || holds {
		t.Fatalf("a new bucket holds data: %v %v", holds, err)
	}
	if err := mk.Create(ctx, marker.Marker{Environment: "testing"}); err != nil {
		t.Fatal(err)
	}

	contents := map[string]string{"a.txt": "alpha", "b.txt": "beta"}
	wanted := []files.Entry{entryOf("a.txt", "alpha"), entryOf("b.txt", "beta")}
	open := func(_ context.Context, e files.Entry) (io.ReadCloser, string, error) {
		return io.NopCloser(strings.NewReader(contents[e.Name])), "test", nil
	}
	// An object no seed names, and a damaged one under a wanted key.
	for k, v := range map[string]string{
		files.Key("seed/", entryOf("old", "old").SHA256): "old",
		files.Key("seed/", wanted[1].SHA256):             "BETA",
	} {
		if err := store.Put(ctx, k, bytes.NewReader([]byte(v)), files.Entry{Size: int64(len(v))}); err != nil {
			t.Fatal(err)
		}
	}

	var checked files.Checked
	p, err := files.BuildPlan(ctx, store, "seed/", files.Prune, wanted, &checked)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Upload) != 1 || len(p.Replace) != 1 || len(p.Delete) != 1 {
		t.Fatalf("plan upload %d replace %d delete %d", len(p.Upload), len(p.Replace), len(p.Delete))
	}
	if err := files.Apply(ctx, store, p, open, nil); err != nil {
		t.Fatal(err)
	}
	again, err := files.BuildPlan(ctx, store, "seed/", files.Prune, wanted, &checked)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Keep) != 2 || len(again.Upload)+len(again.Replace)+len(again.Delete) != 0 {
		t.Fatalf("after apply: keep %d upload %d replace %d delete %d", len(again.Keep), len(again.Upload), len(again.Replace), len(again.Delete))
	}
	m, err := mk.Read(ctx)
	if err != nil || m == nil || m.Environment != "testing" {
		t.Fatalf("marker %+v %v", m, err)
	}
	if err := mk.Change(ctx, "development", marker.Marker{Environment: "staging"}); err == nil {
		t.Fatal("a marker change from the wrong environment went through")
	}
	if err := mk.Change(ctx, "testing", marker.Marker{Environment: "staging"}); err != nil {
		t.Fatal(err)
	}
}
