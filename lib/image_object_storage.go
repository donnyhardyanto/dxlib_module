package lib

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	_ "golang.org/x/image/webp"

	"github.com/HugoSmits86/nativewebp"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/errors"
	"github.com/donnyhardyanto/dxlib/object_storage"
	"golang.org/x/image/draw"
)

type ProcessedImageObjectStorage struct {
	ObjectStorageNameId string
	Width               int
	Height              int
	// PathPrefix (opsional): sub-folder yang disisipkan SEBELUM nama file pada key
	// processed image, mis. "thumb" → "sk/2026/06/thumb/sk_x.webp". Kosong = perilaku
	// lama (key sama dengan source). Backward-compatible: pemanggil yang tidak menyetel
	// field ini tidak berubah perilakunya. Dipakai upload & download agar simetris.
	PathPrefix string
}

// injectPathPrefix menyisipkan sub-folder `prefix` sebelum nama file pada `key`,
// mempertahankan direktori di depannya:
//
//	("sk/2026/06/sk_x.webp", "thumb") → "sk/2026/06/thumb/sk_x.webp"
//	("sk_x.webp", "thumb")            → "thumb/sk_x.webp"
//	(key, "")                         → key   (tak berubah)
func injectPathPrefix(key, prefix string) string {
	prefix = strings.Trim(prefix, "/")
	if prefix == "" {
		return key
	}
	if i := strings.LastIndex(key, "/"); i >= 0 {
		return key[:i+1] + prefix + "/" + key[i+1:]
	}
	return prefix + "/" + key
}

type ImageObjectStorage struct {
	ObjectStorageSourceNameId     string
	MaxRequestSize                int64
	MaxPixelWidth                 int64
	MaxPixelHeight                int64
	MaxBytesPerPixel              int64
	MaxPixels                     int64
	MaxImageProcessLimitInSeconds int64
	ProcessedImages               map[string]ProcessedImageObjectStorage
}

func NewImageObjectStorage(objectStorageSourceNameId string,
	maxRequestSize int64, maxPixelWidth int64, maxPixelHeight int64, maxBytesPerPixel int64, maxPixels int64,
	imageProcessLimitInSeconds int64,
	processedImages map[string]ProcessedImageObjectStorage) *ImageObjectStorage {
	return &ImageObjectStorage{
		ObjectStorageSourceNameId:     objectStorageSourceNameId,
		MaxRequestSize:                maxRequestSize,
		MaxPixelWidth:                 maxPixelWidth,
		MaxPixelHeight:                maxPixelHeight,
		MaxBytesPerPixel:              maxBytesPerPixel,
		MaxPixels:                     maxPixels,
		MaxImageProcessLimitInSeconds: imageProcessLimitInSeconds,
		ProcessedImages:               processedImages,
	}
}

var errRequestTooLarge = errors.New("REQUEST_ENTITY_TOO_LARGE")

// readBodyWithLimit copies r into buf and fails with errRequestTooLarge once
// more than maxSize bytes arrive, without reading the rest.
func readBodyWithLimit(buf *bytes.Buffer, r io.Reader, maxSize int64) error {
	n, err := io.Copy(buf, io.LimitReader(r, maxSize+1))
	if err != nil {
		return err
	}
	if n > maxSize {
		return errRequestTooLarge
	}
	return nil
}

func calculateAspectRatioHeight(originalWidth, originalHeight, targetWidth int) int {
	ratio := float64(originalHeight) / float64(originalWidth)
	return int(float64(targetWidth) * ratio)
}

// ValidateImageDimensions checks for pixel flood attacks by validating image dimensions
func (ios *ImageObjectStorage) ValidateImageDimensions(data []byte) error {
	// Create a context with timeout for image processing
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(ios.MaxImageProcessLimitInSeconds)*time.Second)
	defer cancel()

	resultCh := make(chan struct {
		cfg    image.Config
		format string
		err    error
	}, 1)

	// Use a goroutine to process the image with a timeout
	go func() {
		reader := bytes.NewReader(data)
		cfg, format, err := image.DecodeConfig(reader)
		resultCh <- struct {
			cfg    image.Config
			format string
			err    error
		}{cfg, format, err}
	}()

	select {
	case <-ctx.Done():
		return errors.New("IMAGE_PROCESSING_TIMEOUT:POSSIBLE_DECOMPRESSION_BOMP")
	case result := <-resultCh:
		if result.err != nil {
			return errors.Errorf("FAILED_TO_DECODE_IMAGE_CONFIG:%v", result.err)
		}

		// Validate image format
		if result.format == "" {
			return errors.New("UNKNOWN_IMAGE_FORMAT")
		}

		// Check dimensions against limits
		if result.cfg.Width <= 0 || result.cfg.Height <= 0 {
			return errors.New("INVALID_IMAGE_DIMENSIONS:dimensions_cannot_be_zero_or_negative")
		}

		if int64(result.cfg.Width) > ios.MaxPixelWidth {
			return errors.Errorf("IMAGE_WIDTH_EXCEEDS_LIMIT:max=%d", ios.MaxPixelWidth)
		}

		if int64(result.cfg.Height) > ios.MaxPixelHeight {
			return errors.Errorf("IMAGE_HEIGHT_EXCEEDS_LIMIT:max=%d", ios.MaxPixelHeight)
		}

		// Check total pixels
		totalPixels := int64(result.cfg.Width) * int64(result.cfg.Height)
		if totalPixels > ios.MaxPixels {
			return errors.Errorf("TOTAL_PIXELS_EXCEEDS_LIMIT:max=%d", ios.MaxPixels)
		}

		// Check pixels-per-byte ratio to detect compression bombs
		fileSize := int64(len(data))
		if fileSize == 0 {
			return errors.New("INVALID_FILE_SIZE:size_is_zero")
		}

		pixelsPerByte := float64(totalPixels) / float64(fileSize)
		if pixelsPerByte > float64(ios.MaxBytesPerPixel) {
			return errors.Errorf("SUSPICIOUS_FILESIZE_TO_PIXELS_RATIO:ratio=%.2f", pixelsPerByte)
		}

		return nil
	}
}

// DecodeImageWithTimeout decodes an image with a timeout to prevent DoS attacks
func (ios *ImageObjectStorage) DecodeImageWithTimeout(data []byte) (image.Image, string, error) {
	// Create a context with timeout for image processing
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(ios.MaxImageProcessLimitInSeconds)*time.Second)
	defer cancel()

	resultCh := make(chan struct {
		img    image.Image
		format string
		err    error
	}, 1)

	// Use a goroutine to process the image with a timeout
	go func() {
		img, format, err := image.Decode(bytes.NewReader(data))
		resultCh <- struct {
			img    image.Image
			format string
			err    error
		}{img, format, err}
	}()

	// Wait for either the result or timeout
	select {
	case <-ctx.Done():
		return nil, "", errors.New("IMAGE_DECODE_TIMEOUT:POSSIBLE_DECOMPRESSION_BOMP")
	case result := <-resultCh:
		return result.img, result.format, result.err
	}
}

func (ios *ImageObjectStorage) Update(aepr *api.DXAPIEndPointRequest, filename string, fileContentBase64 string) (err error) {

	// Check the request size
	if aepr.Request.ContentLength > ios.MaxRequestSize {
		return aepr.WriteResponseAndNewErrorf(http.StatusRequestEntityTooLarge, "", "REQUEST_ENTITY_TOO_LARGE")
	}

	objectStorage, exists := object_storage.Manager.ObjectStorages[ios.ObjectStorageSourceNameId]
	if !exists {
		return aepr.WriteResponseAndNewErrorf(http.StatusNotFound, "", "OBJECT_STORAGE_NAME_NOT_FOUND:%s", ios.ObjectStorageSourceNameId)
	}

	var buf bytes.Buffer
	var bodyLen int64
	if fileContentBase64 == "" {
		bodyLen = aepr.Request.ContentLength
		aepr.Log.Infof("Request body length: %d", bodyLen)

		// Get the request body stream
		bs := aepr.Request.Body
		if bs == nil {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "", "FAILED_TO_GET_BODY_STREAM:%s", ios.ObjectStorageSourceNameId)
		}

		// Read the body up to MaxRequestSize. Content-Length is only advisory: a
		// chunked upload sends none, so the limit has to hold while reading.
		err = readBodyWithLimit(&buf, bs, ios.MaxRequestSize)
		if err == errRequestTooLarge {
			return aepr.WriteResponseAndNewErrorf(http.StatusRequestEntityTooLarge, "", "REQUEST_ENTITY_TOO_LARGE")
		}
		if err != nil {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "", "FAILED_TO_READ_REQUEST_BODY:%s=%s", ios.ObjectStorageSourceNameId, err.Error())
		}
		bodyLen = int64(buf.Len())
	} else {
		// Decode base64 string to bytes
		decodedBytes, err := base64.StdEncoding.DecodeString(fileContentBase64)
		if err != nil {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "", "FAILED_TO_DECODE_BASE64:%s=%s", ios.ObjectStorageSourceNameId, err.Error())
		}

		// Get the total size of the decoded content
		bodyLen = int64(len(decodedBytes))
		if bodyLen > ios.MaxRequestSize {
			return aepr.WriteResponseAndNewErrorf(http.StatusRequestEntityTooLarge, "", "REQUEST_ENTITY_TOO_LARGE")
		}
		aepr.Log.Infof("Base64 decoded content length: %d", bodyLen)

		// Write decoded bytes to the buffer
		buf.Write(decodedBytes)
	}

	// Validate image dimensions to prevent pixel flood attacks
	err = ios.ValidateImageDimensions(buf.Bytes())
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "", "PIXEL_FLOOD_PROTECTION:%s", err.Error())
	}

	// Decode and render every processed image before anything is written, so a
	// body that only looks like an image, or a processed image that cannot be
	// made, leaves the stored source and its variants as they were (BUG-026).
	img, formatName, err := ios.DecodeImageWithTimeout(buf.Bytes())
	if err != nil {
		if err.Error() == "IMAGE_DECODE_TIMEOUT:POSSIBLE_DECOMPRESSION_BOMP" {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "", "PIXEL_FLOOD_PROTECTION:%s", err.Error())
		}
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "", "FAILED_TO_DECODE_IMAGE:%s=%s", ios.ObjectStorageSourceNameId, err.Error())
	}

	aepr.Log.Infof("Image format (using Image.Decode): %s", formatName)

	bounds := img.Bounds()
	originalWidth := bounds.Dx()
	originalHeight := bounds.Dy()

	type renderedImage struct {
		storage     *object_storage.DXObjectStorage
		storageName string
		key         string
		width       int
		height      int
		data        []byte
	}
	rendered := make([]renderedImage, 0, len(ios.ProcessedImages))

	for processedImageNameId, processedImage := range ios.ProcessedImages {
		processedStorage, ok := object_storage.Manager.ObjectStorages[processedImage.ObjectStorageNameId]
		if !ok {
			return aepr.WriteResponseAndNewErrorf(http.StatusNotFound, "", "OBJECT_STORAGE_NAME_NOT_FOUND:%s", processedImage.ObjectStorageNameId)
		}
		if processedImage.Width <= 0 {
			return aepr.WriteResponseAndNewErrorf(http.StatusInternalServerError, "", "PROCESSED_IMAGE_WIDTH_NOT_POSITIVE:%s=%d", processedImageNameId, processedImage.Width)
		}

		// Set a maximum target height based on an aspect ratio and configured width
		targetHeight := calculateAspectRatioHeight(originalWidth, originalHeight, processedImage.Width)

		// Safeguard against extremely tall images
		if int64(targetHeight) > ios.MaxPixelHeight {
			targetHeight = int(ios.MaxPixelHeight)
		}
		// A very wide image scaled down rounds to 0 rows, which no encoder takes.
		if targetHeight < 1 {
			targetHeight = 1
		}

		// Create a context with timeout for image scaling
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(ios.MaxImageProcessLimitInSeconds)*time.Second)
		resizedImg := image.NewRGBA(image.Rect(0, 0, processedImage.Width, targetHeight))

		// Use a goroutine to scale the image with a timeout
		scaleDone := make(chan bool, 1)

		go func() {
			// Resize the image
			draw.CatmullRom.Scale(resizedImg, resizedImg.Bounds(), img, img.Bounds(), draw.Over, nil)
			scaleDone <- true
		}()

		// Wait for either completion or timeout
		select {
		case <-ctx.Done():
			cancel()
			return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "", "PIXEL_FLOOD_PROTECTION:image_scaling_timeout")
		case <-scaleDone:
			cancel()
		}

		// Encode the resized image to WebP
		var resizedBuf bytes.Buffer
		if err := nativewebp.Encode(&resizedBuf, resizedImg, nil); err != nil {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "", "RESIZED_IMAGE_WEBP_ENCODE_FAILED:(%dx%d) %s", processedImage.Width, targetHeight, err.Error())
		}
		processedWebpName := filename
		ext2 := filepath.Ext(filename)
		if ext2 != "" {
			processedWebpName = strings.TrimSuffix(filename, ext2) + ".webp"
		} else {
			processedWebpName = filename + ".webp"
		}
		// Sisipkan sub-folder PathPrefix (mis. "thumb") bila diset. Simetris dengan
		// DownloadProcessedImage agar key upload == key download.
		processedWebpName = injectPathPrefix(processedWebpName, processedImage.PathPrefix)
		rendered = append(rendered, renderedImage{
			storage:     processedStorage,
			storageName: processedImage.ObjectStorageNameId,
			key:         processedWebpName,
			width:       processedImage.Width,
			height:      targetHeight,
			data:        resizedBuf.Bytes(),
		})
	}

	// Upload the original file
	uploadInfo, err := objectStorage.UploadStream(aepr.Context, bytes.NewReader(buf.Bytes()), filename, filename, "application/octet-stream", false, bodyLen)
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "", "FAILED_TO_UPLOAD_SOURCE_IMAGE_TO_OBJECT_STORAGE:%s=%s", ios.ObjectStorageSourceNameId, err.Error())
	}

	aepr.Log.Infof("Original upload info result: %d", uploadInfo.Size)

	// Upload the resized images. A storage failure here still leaves the
	// variants written so far next to the new source; the error names the one
	// that failed.
	for _, r := range rendered {
		uploadInfo, err := r.storage.UploadStream(aepr.Context, bytes.NewReader(r.data), r.key, r.key, "image/webp", false, int64(len(r.data)))
		if err != nil {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "", "FAILED_TO_UPLOAD_RESIZED_IMAGE_TO_OBJECT_STORAGE:(%s)=%s", r.storageName, err.Error())
		}

		aepr.Log.Infof("Resized WebP (%dx%d) upload info result size: %d", r.width, r.height, uploadInfo.Size)
	}

	return nil
}

func (ios *ImageObjectStorage) DownloadSource(aepr *api.DXAPIEndPointRequest, filename string) (err error) {
	err = object_storage.Manager.FindObjectStorageAndSendObject(aepr, ios.ObjectStorageSourceNameId, filename)
	if err != nil {
		return err
	}

	return nil
}

func (ios *ImageObjectStorage) DownloadProcessedImage(aepr *api.DXAPIEndPointRequest, processedImageNameId string, filename string) (err error) {
	pi := ios.ProcessedImages[processedImageNameId]

	// Bentuk key HARUS identik dengan yang ditulis saat upload processed image:
	// (1) ekstensi dinormalkan ke .webp, (2) sisipkan PathPrefix (mis. "thumb").
	// Tanpa ini, download mencari key yang berbeda dari yang di-upload → 404.
	key := filename
	if ext := filepath.Ext(filename); ext != "" {
		key = strings.TrimSuffix(filename, ext) + ".webp"
	} else {
		key = filename + ".webp"
	}
	key = injectPathPrefix(key, pi.PathPrefix)

	err = object_storage.Manager.FindObjectStorageAndSendObject(aepr, pi.ObjectStorageNameId, key)
	if err != nil {
		return err
	}

	return nil
}
