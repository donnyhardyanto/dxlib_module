package webapp

import (
	"net/http"

	"github.com/donnyhardyanto/dxlib/api"
	dxlibModule "github.com/donnyhardyanto/dxlib/module"
	"github.com/donnyhardyanto/dxlib/tables"
)

type DxmWebapp struct {
	dxlibModule.DXModule
	App  *tables.DXTable
	Page *tables.DXTable
}

func (w *DxmWebapp) Init(databaseNameId string) {
	w.App = tables.NewDXTableSimple(databaseNameId,
		"webapp.app", "webapp.app", "webapp.app",
		"id", "uid", "nameid", "data",
		nil,
		nil,
		[]string{"id", "uid"},
		[]string{"id", "uid"},
		nil,
	)
	w.Page = tables.NewDXTableSimple(databaseNameId,
		"webapp.page", "webapp.page", "webapp.page",
		"id", "uid", "nameid", "data",
		nil,
		nil,
		[]string{"id", "uid"},
		[]string{"id", "uid"},
		nil,
	)
}

func (w *DxmWebapp) AppList(aepr *api.DXAPIEndPointRequest) (err error) {
	return w.App.RequestSearchPagingList(aepr)
}

// requiredString and requiredInt64 read a parameter the handler cannot do
// without. A parameter the endpoint does not declare, or declares optional and
// the request leaves out, is answered 400 naming it instead of a nil
// dereference (BUG-027).
func requiredString(aepr *api.DXAPIEndPointRequest, k string) (string, error) {
	isExist, v, err := aepr.GetParameterValueAsString(k)
	if err != nil {
		return "", err
	}
	if !isExist {
		return "", aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "", "REQUEST_FIELD_VALUE_IS_NOT_EXIST:%s", k)
	}
	return v, nil
}

func requiredInt64(aepr *api.DXAPIEndPointRequest, k string) (int64, error) {
	isExist, v, err := aepr.GetParameterValueAsInt64(k)
	if err != nil {
		return 0, err
	}
	if !isExist {
		return 0, aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "", "REQUEST_FIELD_VALUE_IS_NOT_EXIST:%s", k)
	}
	return v, nil
}

func (w *DxmWebapp) AppCreate(aepr *api.DXAPIEndPointRequest) (err error) {
	nameId, err := requiredString(aepr, "nameid")
	if err != nil {
		return err
	}
	_, err = w.App.DoCreate(aepr, map[string]any{
		"nameid": nameId,
	})
	return err
}

func (w *DxmWebapp) AppRead(aepr *api.DXAPIEndPointRequest) (err error) {
	return w.App.RequestRead(aepr)
}

func (w *DxmWebapp) AppEdit(aepr *api.DXAPIEndPointRequest) (err error) {
	return w.App.RequestEdit(aepr)
}

func (w *DxmWebapp) AppDelete(aepr *api.DXAPIEndPointRequest) (err error) {
	return w.App.RequestSoftDelete(aepr)
}

func (w *DxmWebapp) PageList(aepr *api.DXAPIEndPointRequest) (err error) {
	return w.Page.RequestSearchPagingList(aepr)
}

func (w *DxmWebapp) PageCreate(aepr *api.DXAPIEndPointRequest) (err error) {
	appId, err := requiredInt64(aepr, "app_id")
	if err != nil {
		return err
	}
	nameId, err := requiredString(aepr, "nameid")
	if err != nil {
		return err
	}
	content, err := requiredString(aepr, "content")
	if err != nil {
		return err
	}
	_, err = w.Page.DoCreate(aepr, map[string]any{
		"app_id":  appId,
		"nameid":  nameId,
		"content": content,
	})
	return err
}

func (w *DxmWebapp) PageRead(aepr *api.DXAPIEndPointRequest) (err error) {
	return w.Page.RequestRead(aepr)
}

func (w *DxmWebapp) PageEdit(aepr *api.DXAPIEndPointRequest) (err error) {
	return w.Page.RequestEdit(aepr)
}

func (w *DxmWebapp) PageDelete(aepr *api.DXAPIEndPointRequest) (err error) {
	return w.Page.RequestSoftDelete(aepr)
}

var ModuleWebapp DxmWebapp

func init() {
	ModuleWebapp = DxmWebapp{}
}
