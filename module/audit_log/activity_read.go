package audit_log

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/enginesql"
)

// ActivityFilter says which lines ListActivities gives. An empty field takes every line.
type ActivityFilter struct {
	AppNameId       string
	ActivityName    string
	ResultStatus    ActivityStatus
	ActorKind       string
	UserUID         string
	OrganizationUID string
	RecordKind      string
	RecordUID       string
	RequestUID      string
	// From and To limit the start time: From is included, To is not.
	From time.Time
	To   time.Time
	// BeforeId gives the next page: the lines with a lower id than the last line of the page before.
	BeforeId int64
	// Limit is the highest number of lines: 1 to 1000. 0 stands for 100.
	Limit int
	// WithArchive also gives the lines of the archive.
	WithArchive bool
}

const (
	activityListDefault = 100
	activityListMax     = 1000
)

// ListActivities gives the lines of the activity log that fit the filter, the newest first. It gives the lines of every
// organization, unless the filter names one: the caller checks what its user may see.
func ListActivities(ctx context.Context, logDatabaseNameId string, f ActivityFilter) ([]ActivityLine, error) {
	if f.Limit == 0 {
		f.Limit = activityListDefault
	}
	if f.Limit < 1 || f.Limit > activityListMax {
		return nil, fmt.Errorf("ACTIVITY_FILTER_NOT_VALID: Limit is %d, and it must be 1 to %d", f.Limit, activityListMax)
	}
	d, err := enginesql.Database(logDatabaseNameId)
	if err != nil {
		return nil, err
	}
	q := enginesql.OnDatabase(d)
	var conditions []string
	args := utils.JSON{}
	add := func(column, operator, name string, value any) {
		conditions = append(conditions, q.Column(column)+" "+operator+" :"+name)
		args[name] = value
	}
	for _, c := range []struct{ column, value string }{
		{"app_nameid", f.AppNameId}, {"activity_name", f.ActivityName}, {"activity_result_status", string(f.ResultStatus)},
		{"actor_kind", f.ActorKind}, {"user_uid", f.UserUID}, {"organization_uid", f.OrganizationUID},
		{"record_kind", f.RecordKind}, {"record_uid", f.RecordUID}, {"request_uid", f.RequestUID},
	} {
		if c.value != "" {
			add(c.column, "=", "is_"+c.column, c.value)
		}
	}
	if !f.From.IsZero() {
		add("start_time", ">=", "time_from", q.Time(f.From))
	}
	if !f.To.IsZero() {
		add("start_time", "<", "time_to", q.Time(f.To))
	}
	if f.BeforeId > 0 {
		add("id", "<", "before_id", f.BeforeId)
	}
	where := strings.Join(conditions, " AND ")
	rows, err := readLines(ctx, q, tableLog, where, args, "id DESC", f.Limit)
	if err != nil {
		return nil, err
	}
	if f.WithArchive && len(rows) < f.Limit {
		// Each id in the archive is lower than each id in the log. A line that moved in between comes in both parts.
		archived, err := readLines(ctx, q, tableArchive, where, args, "id DESC", f.Limit)
		if err != nil {
			return nil, err
		}
		for _, row := range archived {
			if len(rows) == f.Limit {
				break
			}
			if !slices.ContainsFunc(rows, func(r activityRow) bool { return r.integer("id") == row.integer("id") }) {
				rows = append(rows, row)
			}
		}
	}
	return activityLines(rows)
}

func activityLines(rows []activityRow) ([]ActivityLine, error) {
	lines := make([]ActivityLine, 0, len(rows))
	for _, row := range rows {
		line, err := row.line()
		if err != nil {
			return nil, err
		}
		lines = append(lines, line)
	}
	return lines, nil
}

// GetActivityStory gives the lines of one activity in their order: the line with the start and the line that follows
// it. uid names one of them. The archive is read too. It gives no lines when there is no line with this uid.
func GetActivityStory(ctx context.Context, logDatabaseNameId, uid string) ([]ActivityLine, error) {
	d, err := enginesql.Database(logDatabaseNameId)
	if err != nil {
		return nil, err
	}
	q := enginesql.OnDatabase(d)
	one := func(column string, value any) (activityRow, error) {
		for _, table := range []string{tableLog, tableArchive} {
			rows, err := readLines(ctx, q, table, q.Column(column)+" = :wanted", utils.JSON{"wanted": value}, "id", 1)
			if err != nil {
				return nil, err
			}
			if len(rows) > 0 {
				return rows[0], nil
			}
		}
		return nil, nil
	}
	line, err := one("uid", uid)
	if err != nil || line == nil {
		return nil, err
	}
	story := []activityRow{line}
	if start := line.integer("previous_activity_id"); start > 0 {
		if line, err = one("id", start); err != nil {
			return nil, err
		}
		if line != nil {
			story = append([]activityRow{line}, story...)
		}
	} else {
		if line, err = one("previous_activity_id", line.integer("id")); err != nil {
			return nil, err
		}
		if line != nil {
			story = append(story, line)
		}
	}
	return activityLines(story)
}
