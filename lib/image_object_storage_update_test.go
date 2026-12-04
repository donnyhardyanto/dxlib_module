package lib

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/object_storage"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// fakeS3 answers the calls UploadStream makes (bucket exists, put object) and
// records the key of every object put.
type fakeS3 struct {
	mu   sync.Mutex
	puts []string
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodHead:
		w.WriteHeader(http.StatusOK)
	case http.MethodPut:
		_, _ = io.Copy(io.Discard, r.Body)
		f.mu.Lock()
		f.puts = append(f.puts, r.URL.Path)
		f.mu.Unlock()
		w.Header().Set("ETag", `"0"`)
		w.WriteHeader(http.StatusOK)
	default:
		w.WriteHeader(http.StatusOK)
	}
}

func (f *fakeS3) putKeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.puts...)
}

func newFakeStorage(t *testing.T, nameIds ...string) *fakeS3 {
	t.Helper()
	fake := &fakeS3{}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	client, err := minio.New(strings.TrimPrefix(srv.URL, "http://"), &minio.Options{
		Creds:  credentials.NewStaticV4("key", "secret", ""),
		Region: "us-east-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	saved := object_storage.Manager.ObjectStorages
	object_storage.Manager.ObjectStorages = map[string]*object_storage.DXObjectStorage{}
	t.Cleanup(func() { object_storage.Manager.ObjectStorages = saved })
	for _, nameId := range nameIds {
		object_storage.Manager.ObjectStorages[nameId] = &object_storage.DXObjectStorage{
			NameId: nameId, BucketName: "bucket", BasePath: nameId, Client: client, Connected: true,
		}
	}
	return fake
}

func newUploadRequest(body []byte) (*api.DXAPIEndPointRequest, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/upload", bytes.NewReader(body))
	var w http.ResponseWriter = rec
	return &api.DXAPIEndPointRequest{
		Context:        context.Background(),
		EndPoint:       &api.DXAPIEndPoint{Method: http.MethodPost, EndPointType: api.EndPointTypeHTTPJSON},
		Request:        req,
		ResponseWriter: &w,
		Log:            log.NewLog(nil, context.Background(), "test"),
	}, rec
}

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 7), uint8(y * 13), uint8(x ^ y), 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func testImageStorage(processed map[string]ProcessedImageObjectStorage) *ImageObjectStorage {
	return NewImageObjectStorage("source", 1<<20, 4000, 4000, 1<<20, 4000*4000, 10, processed)
}

// A body whose header is valid but whose pixel data is cut off passes the
// dimension check and then fails to decode. Update must refuse it before it
// writes anything: before BUG-026 it overwrote the stored source first.
func TestImageUpdateCorruptBodyStoresNothing(t *testing.T) {
	fake := newFakeStorage(t, "source", "thumb")
	full := pngBytes(t, 64, 64)
	corrupt := full[:len(full)/2]
	if _, err := png.DecodeConfig(bytes.NewReader(corrupt)); err != nil {
		t.Fatalf("test body should keep a valid header: %v", err)
	}
	ios := testImageStorage(map[string]ProcessedImageObjectStorage{
		"thumb": {ObjectStorageNameId: "thumb", Width: 16},
	})
	aepr, rec := newUploadRequest(corrupt)
	if err := ios.Update(aepr, "photo.png", ""); err == nil {
		t.Fatal("a corrupt image was accepted")
	}
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d, want 422", rec.Code)
	}
	if puts := fake.putKeys(); len(puts) != 0 {
		t.Fatalf("a refused upload wrote %v", puts)
	}
}

// A processed image whose storage is not configured is a set-up error: it is
// found before the source is written.
func TestImageUpdateUnknownProcessedStorageStoresNothing(t *testing.T) {
	fake := newFakeStorage(t, "source")
	ios := testImageStorage(map[string]ProcessedImageObjectStorage{
		"thumb": {ObjectStorageNameId: "missing", Width: 16},
	})
	aepr, rec := newUploadRequest(pngBytes(t, 32, 32))
	if err := ios.Update(aepr, "photo.png", ""); err == nil {
		t.Fatal("an unknown processed-image storage was accepted")
	}
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
	if puts := fake.putKeys(); len(puts) != 0 {
		t.Fatalf("a refused upload wrote %v", puts)
	}
}

// A processed width of 0 or less is a set-up error, answered 500
// PROCESSED_IMAGE_WIDTH_NOT_POSITIVE before anything is written.
func TestImageUpdateZeroWidthStoresNothing(t *testing.T) {
	for _, width := range []int{0, -8} {
		fake := newFakeStorage(t, "source", "thumb")
		ios := testImageStorage(map[string]ProcessedImageObjectStorage{
			"thumb": {ObjectStorageNameId: "thumb", Width: width},
		})
		aepr, rec := newUploadRequest(pngBytes(t, 32, 32))
		err := ios.Update(aepr, "photo.png", "")
		if err == nil || !strings.Contains(err.Error(), "PROCESSED_IMAGE_WIDTH_NOT_POSITIVE") {
			t.Fatalf("width %d: got %v, want PROCESSED_IMAGE_WIDTH_NOT_POSITIVE", width, err)
		}
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("width %d: status %d, want 500", width, rec.Code)
		}
		if puts := fake.putKeys(); len(puts) != 0 {
			t.Fatalf("width %d: a refused upload wrote %v", width, puts)
		}
	}
}

// A very wide image scaled to a narrow width must still give a processed image
// at least one pixel high, instead of failing after the source was written.
func TestImageUpdateWideImageKeepsOnePixelHeight(t *testing.T) {
	fake := newFakeStorage(t, "source", "thumb")
	ios := testImageStorage(map[string]ProcessedImageObjectStorage{
		"thumb": {ObjectStorageNameId: "thumb", Width: 10, PathPrefix: "t"},
	})
	aepr, rec := newUploadRequest(pngBytes(t, 400, 1))
	if err := ios.Update(aepr, "dir/wide.png", ""); err != nil {
		t.Fatalf("update failed: %v (status %d, body %s)", err, rec.Code, rec.Body.String())
	}
	puts := fake.putKeys()
	want := []string{"/bucket/source/dir/wide.png", "/bucket/thumb/dir/t/wide.webp"}
	if strings.Join(puts, ",") != strings.Join(want, ",") {
		t.Fatalf("puts %v, want %v", puts, want)
	}
}

func TestImageUpdateValidImageStoresSourceThenVariants(t *testing.T) {
	fake := newFakeStorage(t, "source", "thumb", "medium")
	ios := testImageStorage(map[string]ProcessedImageObjectStorage{
		"thumb":  {ObjectStorageNameId: "thumb", Width: 8},
		"medium": {ObjectStorageNameId: "medium", Width: 32},
	})
	aepr, rec := newUploadRequest(pngBytes(t, 64, 48))
	if err := ios.Update(aepr, "photo.png", ""); err != nil {
		t.Fatalf("update failed: %v (status %d, body %s)", err, rec.Code, rec.Body.String())
	}
	puts := fake.putKeys()
	if len(puts) != 3 || puts[0] != "/bucket/source/photo.png" {
		t.Fatalf("puts %v, want the source first then two variants", puts)
	}
	got := map[string]bool{puts[1]: true, puts[2]: true}
	if !got["/bucket/thumb/photo.webp"] || !got["/bucket/medium/photo.webp"] {
		t.Fatalf("puts %v, want both variants", puts)
	}
}
