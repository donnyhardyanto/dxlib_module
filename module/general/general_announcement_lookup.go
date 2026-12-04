package general

import (
	"net/http"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/utils"
)

// announcementById returns the announcement a picture handler works on, never a soft-deleted one: a deleted or
// absent announcement is answered 404 RECORD_NOT_FOUND, as the announcement's own read answers it (BUG-030).
func (g *DxmGeneral) announcementById(aepr *api.DXAPIEndPointRequest, id int64) (utils.JSON, error) {
	_, row, err := g.Announcement.GetByIdNotDeleted(aepr.Context, &aepr.Log, id)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, aepr.WriteResponseAndNewErrorf(http.StatusNotFound, "", "RECORD_NOT_FOUND:%d", id)
	}
	return row, nil
}

// announcementByUid is announcementById by uid.
func (g *DxmGeneral) announcementByUid(aepr *api.DXAPIEndPointRequest, uid string) (utils.JSON, error) {
	_, row, err := g.Announcement.GetByUidNotDeleted(aepr.Context, &aepr.Log, uid)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, aepr.WriteResponseAndNewErrorf(http.StatusNotFound, "", "RECORD_NOT_FOUND:%s", uid)
	}
	return row, nil
}
