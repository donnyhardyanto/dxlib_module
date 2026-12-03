package external_system

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/log"
)

// A create handler whose parameters the endpoint does not declare, or declares
// optional and the request leaves out, answers 400 naming the parameter; before
// BUG-027 it dereferenced a nil parameter entry.
func TestCreateWithoutParametersIsABadRequest(t *testing.T) {
	w := &DxmExternalSystem{}
	cases := map[string]func(*api.DXAPIEndPointRequest) error{"ExternalSystemCreate": w.ExternalSystemCreate}
	for name, handler := range cases {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			var rw http.ResponseWriter = rec
			aepr := &api.DXAPIEndPointRequest{
				Context:         context.Background(),
				EndPoint:        &api.DXAPIEndPoint{Method: http.MethodPost, EndPointType: api.EndPointTypeHTTPJSON},
				Request:         httptest.NewRequest(http.MethodPost, "/create", bytes.NewReader(nil)),
				ResponseWriter:  &rw,
				Log:             log.NewLog(nil, context.Background(), "test"),
				ParameterValues: map[string]*api.DXAPIEndPointRequestParameterValue{},
			}
			var err error
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("panicked: %v", r)
					}
				}()
				err = handler(aepr)
			}()
			if err == nil {
				t.Fatal("a create without parameters was accepted")
			}
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status %d, want 400 (%s)", rec.Code, rec.Body.String())
			}
		})
	}
}
