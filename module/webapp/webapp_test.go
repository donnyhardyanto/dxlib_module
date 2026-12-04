package webapp

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/log"
)

// A create handler whose parameters the endpoint does not declare, or declares
// optional and the request leaves out, answers 400 naming the parameter; before
// BUG-027 it dereferenced a nil parameter entry.
func TestCreateWithoutParametersIsABadRequest(t *testing.T) {
	w := &DxmWebapp{}
	cases := map[string]func(*api.DXAPIEndPointRequest) error{"AppCreate": w.AppCreate, "PageCreate": w.PageCreate}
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

// An edit whose request leaves out new, or the row id, answers 400 naming it; before the review's c1 a missing new
// reached DXTable.DoUpdate as a nil map, which panicked writing the audit fields into it.
func TestEditWithoutNewIsABadRequest(t *testing.T) {
	w := &DxmWebapp{}
	w.Init("webapp-edit-unit-test")
	cases := map[string]func(*api.DXAPIEndPointRequest) error{"AppEdit": w.AppEdit, "PageEdit": w.PageEdit}
	for name, handler := range cases {
		for missing, values := range map[string]map[string]*api.DXAPIEndPointRequestParameterValue{
			"new": {"id": {Value: int64(7)}},
			"id":  {"new": {Value: map[string]any{"nameid": "x"}}},
		} {
			t.Run(name+" without "+missing, func(t *testing.T) {
				rec := httptest.NewRecorder()
				var rw http.ResponseWriter = rec
				aepr := &api.DXAPIEndPointRequest{
					Context:         context.Background(),
					EndPoint:        &api.DXAPIEndPoint{Method: http.MethodPost, EndPointType: api.EndPointTypeHTTPJSON},
					Request:         httptest.NewRequest(http.MethodPost, "/edit", bytes.NewReader(nil)),
					ResponseWriter:  &rw,
					Log:             log.NewLog(nil, context.Background(), "test"),
					ParameterValues: values,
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
				if err == nil || !strings.Contains(err.Error(), "REQUEST_FIELD_VALUE_IS_NOT_EXIST:"+missing) {
					t.Fatalf("got %v, want REQUEST_FIELD_VALUE_IS_NOT_EXIST:%s", err, missing)
				}
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("status %d, want 400 (%s)", rec.Code, rec.Body.String())
				}
			})
		}
	}
}
