package webapp

import (
	"net/http"

	"github.com/donnyhardyanto/dxlib/api"
	dxlibModule "github.com/donnyhardyanto/dxlib/module"
	"github.com/donnyhardyanto/dxlib/tables"
	"github.com/donnyhardyanto/dxlib_module/v2/module/rowfields"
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

// requiredJSON reads an object parameter the handler cannot do without; a missing or null one is answered 400
// naming it, never written as a nil map (BUG-027).
func requiredJSON(aepr *api.DXAPIEndPointRequest, k string) (map[string]any, error) {
	isExist, v, err := aepr.GetParameterValueAsJSON(k)
	if err != nil {
		return nil, err
	}
	if !isExist || v == nil {
		return nil, aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "", "REQUEST_FIELD_VALUE_IS_NOT_EXIST:%s", k)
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

// editWithoutBuiltInFields writes the fields of new into the row named by the
// id parameter, never the columns the library sets itself (id, uid,
// is_deleted, created_*, last_modified_*, deleted_*), whatever the endpoint
// declares for new (BUG-028). The table's RequestEdit writes new as it comes.
func editWithoutBuiltInFields(aepr *api.DXAPIEndPointRequest, t *tables.DXTable, handlerName string) error {
	id, err := requiredInt64(aepr, t.FieldNameForRowId)
	if err != nil {
		return err
	}
	newKeyValues, err := requiredJSON(aepr, "new")
	if err != nil {
		return err
	}
	for k, v := range newKeyValues {
		if v == nil {
			delete(newKeyValues, k)
		}
	}
	if dropped := rowfields.Drop(newKeyValues); len(dropped) > 0 {
		aepr.Log.Warnf("%s: ignored the built-in fields %v sent in new", handlerName, dropped)
	}
	return t.DoUpdate(aepr, id, newKeyValues)
}

func (w *DxmWebapp) AppEdit(aepr *api.DXAPIEndPointRequest) (err error) {
	return editWithoutBuiltInFields(aepr, w.App, "AppEdit")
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
	return editWithoutBuiltInFields(aepr, w.Page, "PageEdit")
}

func (w *DxmWebapp) PageDelete(aepr *api.DXAPIEndPointRequest) (err error) {
	return w.Page.RequestSoftDelete(aepr)
}

var ModuleWebapp DxmWebapp

func init() {
	ModuleWebapp = DxmWebapp{}
}
