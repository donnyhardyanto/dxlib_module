package external_system

import (
	"net/http"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/tables"
	"github.com/donnyhardyanto/dxlib/utils"
)

type DxmExternalSystemLoginFunc func(aNameId string, key string, secret string, ttl int) (isSuccess bool, session string, err error)
type DxmExternalSystemAuthenticateFunc func(aNameId string, session string, ttl int) (err error)

type DxmExternalSystem struct {
	ExternalSystem *tables.DXTable
	OnLogin        DxmExternalSystemLoginFunc
	OnAuthenticate DxmExternalSystemAuthenticateFunc
}

func (w *DxmExternalSystem) Init(databaseNameId string) {
	w.ExternalSystem = tables.NewDXTableSimple(databaseNameId,
		"configuration.external_system", "configuration.external_system", "configuration.v_external_system",
		"id", "uid", "nameid", "data",
		nil,
		[][]string{{"nameid"}},
		[]string{"nameid", "type", "id", "uid"},
		[]string{"id", "nameid", "type", "created_at", "last_modified_at", "uid"},
		[]string{"id", "uid", "nameid", "type", "created_at", "last_modified_at", "is_deleted"},
	)
}

// requiredParameter reads a parameter the handler cannot do without. A
// parameter the endpoint does not declare, or declares optional and the request
// leaves out, is answered 400 naming it instead of a nil dereference (BUG-027).
func requiredParameter(aepr *api.DXAPIEndPointRequest, k string) (any, error) {
	isExist, v, err := aepr.GetParameterValueAsAny(k)
	if err != nil {
		return nil, err
	}
	if !isExist {
		return nil, aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "", "REQUEST_FIELD_VALUE_IS_NOT_EXIST:%s", k)
	}
	return v, nil
}

func requiredString(aepr *api.DXAPIEndPointRequest, k string) (string, error) {
	v, err := requiredParameter(aepr, k)
	if err != nil {
		return "", err
	}
	s, ok := v.(string)
	if !ok {
		return "", aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "", "REQUEST_FIELD_VALUE_IS_NOT_STRING:%s", k)
	}
	return s, nil
}

func (w *DxmExternalSystem) ExternalSystemCreate(aepr *api.DXAPIEndPointRequest) (err error) {
	configurationAsAny, err := requiredParameter(aepr, "configuration")
	if err != nil {
		return err
	}
	configuration, ok := configurationAsAny.(utils.JSON)
	if !ok {
		return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "", "CONFIGURATION_IS_NOT_JSON")
	}
	nameId, err := requiredString(aepr, "nameid")
	if err != nil {
		return err
	}
	systemType, err := requiredString(aepr, "type")
	if err != nil {
		return err
	}
	configurationAsString, err := utils.JSONToString(configuration)
	if err != nil {
		return err
	}
	_, err = w.ExternalSystem.DoCreate(aepr, map[string]any{
		"nameid":        nameId,
		"type":          systemType,
		"configuration": configurationAsString,
	})
	return err
}

var ModuleExternalSystem DxmExternalSystem

func init() {
	ModuleExternalSystem = DxmExternalSystem{}
}
