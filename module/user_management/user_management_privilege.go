package user_management

import (
	"net/http"

	"github.com/donnyhardyanto/dxlib/api"
)

func (um *DxmUserManagement) PrivilegeCreate(aepr *api.DXAPIEndPointRequest) (err error) {
	nameId, ok := parameterValue[string](aepr, "nameid")
	if !ok {
		return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "NAMEID_MISSING", "")
	}
	name, ok := parameterValue[string](aepr, "name")
	if !ok {
		return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "NAME_MISSING", "")
	}
	p := map[string]any{"nameid": nameId, "name": name}
	if description, ok := parameterValue[string](aepr, "description"); ok {
		p["description"] = description
	}
	_, err = um.Privilege.DoCreate(aepr, p)
	return err
}
