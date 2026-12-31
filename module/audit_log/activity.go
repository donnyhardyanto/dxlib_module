package audit_log

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/types"
	"github.com/donnyhardyanto/dxlib/utils"
)

// ActivityStatus says how far an activity is.
type ActivityStatus string

const (
	ActivityStarted   ActivityStatus = "STARTED"
	ActivitySucceeded ActivityStatus = "SUCCEEDED"
	ActivityRefused   ActivityStatus = "REFUSED"
	ActivityFailed    ActivityStatus = "FAILED"
	ActivityCancelled ActivityStatus = "CANCELLED"
	ActivityExpired   ActivityStatus = "EXPIRED"
)

func (s ActivityStatus) known() bool {
	switch s {
	case ActivityStarted, ActivitySucceeded, ActivityRefused, ActivityFailed, ActivityCancelled, ActivityExpired:
		return true
	}
	return false
}

// ActorKindRecorder is the ActorKind of the lines that the recorder itself adds. A service names its other kinds.
const ActorKindRecorder = "activity_recorder"

// Activity is one line of the activity record. A line never changes. An activity that takes time gives two lines: one
// with ActivityStarted, and one with the result, whose PreviousActivityUID is the UID of the first line. An empty text,
// a zero number and a zero time are stored as no value. No field may hold a secret.
type Activity struct {
	// UID is the public id of the line. When it is empty, WriteActivity makes one.
	UID string
	// AppNameId is the program that writes the line. Needed.
	AppNameId string
	// PreviousActivityUID is the UID of the line with the start. A line can have one following line only.
	PreviousActivityUID string
	// ActivityName says what is done, such as "organization.suspend". Needed.
	ActivityName string
	// ResultStatus is needed.
	ResultStatus ActivityStatus
	// ErrorMessage says why it did not work. It is cut at 16000 bytes.
	ErrorMessage string
	// StartTime is the start of the activity. Needed.
	StartTime time.Time
	EndTime   time.Time
	// ActorKind is the kind of person or program that does it, such as "user". Needed.
	ActorKind string
	// UserId, APITitle, Method and StatusCode are for a service whose lines come from an API request. The list of
	// DxmAudit.UserActivityLog searches and sorts by them.
	UserId       string
	UserUID      string
	UserLoginId  string // cut at the length of the column
	UserFullname string // the name at that time; cut
	APIURL       string // the function, or the command; cut
	APITitle     string // cut
	Method       string // cut
	StatusCode   int
	RequestUID   string
	// IPAddress is the address of the browser of the user.
	IPAddress string
	// IPAddressWebApp is the address of the web application that made the call for the browser.
	IPAddressWebApp string
	OrganizationUID string
	// RecordKind, RecordUID and RecordName tell the record that the activity is about.
	RecordKind string
	RecordUID  string
	RecordName string // cut
	// ChangedFields has the old and the new values. Its JSON text has at most 32000 bytes.
	ChangedFields utils.JSON
}

// ActivityLine is a line of the activity log or of its archive. PreviousActivityUID is always empty here, because the
// log holds PreviousActivityId.
type ActivityLine struct {
	Activity
	// Id is 1, 2, 3 without a gap over the log and the archive together.
	Id int64
	// SentNumber is the number of the line in the outbox: 1, 2, 3 for each app. It is 0 for a line of the recorder.
	SentNumber int64
	// PreviousActivityId is the Id of the line with the start, or 0.
	PreviousActivityId int64
	// RecorderNote says which line this one had to follow, and why it could not.
	RecorderNote   string
	CreatedAt      time.Time
	RecordedAt     time.Time
	SealKeyVersion int32
	Seal           string
}

// row checks a and gives it in the form of the outbox, without sent_number.
func (a Activity) row(databaseType base.DXDatabaseType, now time.Time) (activityRow, error) {
	if !a.ResultStatus.known() {
		return nil, fmt.Errorf("ACTIVITY_NOT_VALID: ResultStatus %q is not known", a.ResultStatus)
	}
	if a.ResultStatus == ActivityStarted && a.PreviousActivityUID != "" {
		return nil, fmt.Errorf("ACTIVITY_NOT_VALID: a line with ResultStatus %s starts an activity, so it cannot follow the line %q", a.ResultStatus, a.PreviousActivityUID)
	}
	if a.UID == "" {
		a.UID = types.GenerateUID()
	}
	changedFields := ""
	if len(a.ChangedFields) > 0 {
		b, err := json.Marshal(a.ChangedFields)
		if err != nil {
			return nil, fmt.Errorf("ACTIVITY_NOT_VALID: ChangedFields cannot be written as JSON: %w", err)
		}
		if changedFields, err = canonicalJSON(string(b)); err != nil {
			return nil, fmt.Errorf("ACTIVITY_NOT_VALID: ChangedFields: %w", err)
		}
	}
	texts := map[string]string{
		"uid": a.UID, "app_nameid": a.AppNameId, "previous_activity_uid": a.PreviousActivityUID,
		"activity_name": a.ActivityName, "activity_result_status": string(a.ResultStatus), "error_message": a.ErrorMessage,
		"actor_kind": a.ActorKind, "user_id": a.UserId, "user_uid": a.UserUID, "user_loginid": a.UserLoginId,
		"user_fullname": a.UserFullname, "api_url": a.APIURL, "api_title": a.APITitle, "method": a.Method,
		"request_uid": a.RequestUID, "ip_address": a.IPAddress, "ip_address_web_app": a.IPAddressWebApp,
		"organization_uid": a.OrganizationUID, "record_kind": a.RecordKind, "record_uid": a.RecordUID,
		"record_name": a.RecordName, "changed_fields": changedFields,
	}
	times := map[string]time.Time{"start_time": a.StartTime, "end_time": a.EndTime, "created_at": now}
	r := activityRow{}
	for _, c := range outboxColumns {
		switch c.kind {
		case columnText, columnJSON:
			s, err := fitText(databaseType, c, texts[c.name])
			if err != nil {
				return nil, fmt.Errorf("ACTIVITY_NOT_VALID: %w", err)
			}
			if s != "" {
				r[c.name] = s
			}
		case columnTime:
			if t := times[c.name]; !t.IsZero() {
				r[c.name] = t.UTC().Truncate(time.Microsecond)
			}
		case columnInteger:
			if c.name == "status_code" && a.StatusCode != 0 {
				r[c.name] = int64(a.StatusCode)
			}
		}
	}
	return r, r.checkRequired(outboxColumns)
}

func (r activityRow) checkRequired(columns []activityColumn) error {
	var missing []string
	for _, c := range columns {
		if c.required && !r.has(c.name) {
			missing = append(missing, c.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("ACTIVITY_NOT_VALID: no value for %s", strings.Join(missing, ", "))
	}
	return nil
}

// line gives a row of the log or the archive as an ActivityLine.
func (r activityRow) line() (ActivityLine, error) {
	l := ActivityLine{
		Activity: Activity{
			UID: r.text("uid"), AppNameId: r.text("app_nameid"), ActivityName: r.text("activity_name"),
			ResultStatus: ActivityStatus(r.text("activity_result_status")), ErrorMessage: r.text("error_message"),
			StartTime: r.time("start_time"), EndTime: r.time("end_time"), ActorKind: r.text("actor_kind"),
			UserId: r.text("user_id"), UserUID: r.text("user_uid"), UserLoginId: r.text("user_loginid"),
			UserFullname: r.text("user_fullname"), APIURL: r.text("api_url"), APITitle: r.text("api_title"),
			Method: r.text("method"), StatusCode: int(r.integer("status_code")), RequestUID: r.text("request_uid"),
			IPAddress: r.text("ip_address"), IPAddressWebApp: r.text("ip_address_web_app"),
			OrganizationUID: r.text("organization_uid"), RecordKind: r.text("record_kind"), RecordUID: r.text("record_uid"),
			RecordName: r.text("record_name"),
		},
		Id: r.integer("id"), SentNumber: r.integer("sent_number"), PreviousActivityId: r.integer("previous_activity_id"),
		RecorderNote: r.text("recorder_note"), CreatedAt: r.time("created_at"), RecordedAt: r.time("recorded_at"),
		SealKeyVersion: int32(r.integer("seal_key_version")), Seal: r.text(sealColumn),
	}
	for _, c := range logColumns {
		if v, ok := r[c.name].(otherForm); ok {
			return ActivityLine{}, fmt.Errorf("ACTIVITY_LOG_LINE_CHANGED: %s of the line with id %d is %q, which the recorder does not write", c.name, l.Id, string(v))
		}
	}
	if s := r.text("changed_fields"); s != "" {
		if err := json.Unmarshal([]byte(s), &l.ChangedFields); err != nil {
			return ActivityLine{}, fmt.Errorf("ACTIVITY_LOG_LINE_CHANGED: changed_fields of the line with id %d is not a JSON object: %w", l.Id, err)
		}
	}
	return l, nil
}
