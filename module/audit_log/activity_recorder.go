package audit_log

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/types"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib_module/v2/module/auth_audit"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/enginesql"
)

// The Kind of the warnings that ActivityRecorder gives.
const (
	// WarningActivityLinesMissing: numbers of an app are missing in its outbox, so lines are lost.
	WarningActivityLinesMissing = "activity_lines_missing"
	// WarningActivityStoryBroken: a line had to follow another line and could not. The line has a recorder note.
	WarningActivityStoryBroken = "activity_story_broken"
	// WarningActivityTextChanged: the database of the log gave a text back in another form than the outbox has it.
	WarningActivityTextChanged = "activity_text_changed"
	// WarningActivityOutboxNumbersReused: the outbox gives numbers that the log already has. Nothing is recorded.
	WarningActivityOutboxNumbersReused = "activity_outbox_numbers_reused"
)

// ActivityNameLinesMissing is the ActivityName of the line that the recorder adds when lines of an app are lost.
const ActivityNameLinesMissing = "activity_record.lines_missing"

// ActivityRecorder copies the lines of the outbox to the activity log and seals them. Run one recorder for each activity
// log. A second one at the same time does no harm: they wait for each other, and a line is recorded once.
//
// Keep one value for all calls, and do not copy it: it remembers the warnings about a condition that stays, such as an
// outbox that lost its newest lines. Such a warning comes once, and not at each call.
type ActivityRecorder struct {
	OutboxDatabaseNameId string
	LogDatabaseNameId    string
	SealKeys             ActivitySealKeys
	// Alarm gets the warnings. When it is nil, they go to the log of dxlib as warnings.
	Alarm auth_audit.Alarm

	mu     sync.Mutex
	warned map[lastingCondition]string // the numbers that the last warning was about
}

// lastingCondition is a condition of an app that each call of Record finds again until a person or the app ends it.
type lastingCondition struct{ kind, app string }

// How many lines one read of the outbox gives, and how often a line is tried again when another recorder was first.
const (
	recorderPage     = 200
	recorderAttempts = 5
)

// Record copies all lines that are not in the log yet, and gives their number. Each line has a transaction of its own,
// so a line that is recorded stays recorded after an error. An error of one app does not stop the other apps.
// Call it again after some seconds: a line that is written during the call can wait for the next one.
func (r *ActivityRecorder) Record(ctx context.Context) (recorded int, err error) {
	outboxDatabase, logDatabase, err := twoDatabases(r.OutboxDatabaseNameId, r.LogDatabaseNameId)
	if err != nil {
		return 0, err
	}
	if _, err = r.SealKeys.key(r.SealKeys.CurrentVersion); err != nil {
		return 0, err
	}
	outbox := enginesql.OnDatabase(outboxDatabase)
	apps, err := outboxApps(ctx, outbox)
	if err != nil {
		return 0, err
	}
	var failures []error
	for _, app := range apps {
		n, err := r.recordApp(ctx, outbox, logDatabase, app)
		recorded += n
		if err != nil {
			failures = append(failures, fmt.Errorf("ACTIVITY_NOT_RECORDED: app %q, after %d recorded lines: %w", app, n, err))
		}
	}
	return recorded, errors.Join(failures...)
}

func (r *ActivityRecorder) recordApp(ctx context.Context, outbox enginesql.Queries, logDatabase *databases.DXDatabase, app string) (recorded int, err error) {
	state, err := readOutboxState(ctx, outbox, enginesql.OnDatabase(logDatabase), app)
	if err != nil {
		return 0, err
	}
	if err = state.check(app); err != nil {
		if r.isNew(lastingCondition{WarningActivityOutboxNumbersReused, app}, fmt.Sprintf("%d %s", state.lastSent, state.lastSentUID)) {
			r.warn(ctx, WarningActivityOutboxNumbersReused, err.Error(), "nothing recorded for this app", map[string]string{"app_nameid": app})
		}
		return 0, err
	}
	r.isOver(lastingCondition{WarningActivityOutboxNumbersReused, app})
	last := state.lastSent
	for {
		rows, err := outbox.Rows(ctx, "SELECT "+outbox.Columns(columnNames(outboxColumns))+" FROM "+outbox.Table(tableOutbox)+
			" WHERE app_nameid = :app AND sent_number > :last ORDER BY sent_number"+outbox.FirstRows(recorderPage), utils.JSON{"app": app, "last": last})
		if err != nil {
			return recorded, err
		}
		for _, row := range rows {
			line, err := readRow(outboxColumns, row)
			if err != nil {
				return recorded, fmt.Errorf("the line with uid %v: %w", row["uid"], err)
			}
			isNew, err := r.recordLine(ctx, logDatabase, line, last)
			if err != nil {
				return recorded, fmt.Errorf("the line %d with uid %q: %w", line.integer("sent_number"), line.text("uid"), err)
			}
			if isNew {
				recorded++
			}
			last = line.integer("sent_number")
		}
		if len(rows) < recorderPage {
			break
		}
	}
	// The counter was read before the lines, so each number up to it was saved when the lines were read.
	missing := lastingCondition{WarningActivityLinesMissing, app}
	if state.counter <= last {
		r.isOver(missing)
	} else if r.isNew(missing, fmt.Sprintf("%d %d", last+1, state.counter)) {
		r.warn(ctx, WarningActivityLinesMissing, fmt.Sprintf("app %q: the lines %d to %d are not in the outbox", app, last+1, state.counter),
			"nothing recorded; the next line of the app brings a line about it into the log", map[string]string{"app_nameid": app, "first_number": strconv.FormatInt(last+1, 10), "last_number": strconv.FormatInt(state.counter, 10)})
	}
	return recorded, nil
}

// RecordOwnLine records and seals a line about the work of the recorder itself, such as the result of a check of the
// seals or a move to the archive, and gives its UID. The line does not come from an outbox, so it has no SentNumber. The
// recorder makes the UID, and ActorKind is ActorKindRecorder. PreviousActivityUID can name a line of the same app that
// has ActivityStarted. A second call records a second line.
func (r *ActivityRecorder) RecordOwnLine(ctx context.Context, a Activity) (uid string, err error) {
	if a.UID != "" || a.ActorKind != "" && a.ActorKind != ActorKindRecorder {
		return "", fmt.Errorf("ACTIVITY_NOT_VALID: a line of the recorder has no UID %q and no ActorKind %q of the caller; leave both empty", a.UID, a.ActorKind)
	}
	a.ActorKind = ActorKindRecorder
	logDatabase, err := enginesql.Database(r.LogDatabaseNameId)
	if err != nil {
		return "", err
	}
	line, err := a.row(logDatabase.DatabaseType, time.Now())
	if err != nil {
		return "", err
	}
	if _, err = r.recordLine(ctx, logDatabase, line, 0); err != nil {
		return "", fmt.Errorf("ACTIVITY_NOT_RECORDED: the line %q of the recorder for the app %q: %w", a.ActivityName, a.AppNameId, err)
	}
	return line.text("uid"), nil
}

type recorderWarning struct {
	kind, reason, action string
	detail               map[string]string
}

// recordLine records one line. isNew is false when another recorder did it already.
func (r *ActivityRecorder) recordLine(ctx context.Context, logDatabase *databases.DXDatabase, line activityRow, previousNumber int64) (isNew bool, err error) {
	var changed activityRow // the values that the database gave back in another form
	for attempt := 1; ; attempt++ {
		var warnings []recorderWarning
		err = enginesql.Transaction(ctx, logDatabase, func(q enginesql.Queries) (err error) {
			warnings, err = r.recordInTransaction(ctx, q, line, previousNumber, changed)
			return err
		})
		var stored *storedOtherwiseError
		switch {
		case err == nil:
			for _, w := range warnings {
				w.detail["app_nameid"], w.detail["uid"] = line.text("app_nameid"), line.text("uid")
				r.warn(ctx, w.kind, w.reason, w.action, w.detail)
			}
			return true, nil
		case errors.As(err, &stored) && changed == nil:
			changed = stored.values
		case databases.IsDuplicateKeyError(err) && attempt < recorderAttempts:
			// Another recorder took the id, or recorded this line.
			known, errFind := findLine(ctx, enginesql.OnDatabase(logDatabase), line.text("uid"))
			if errFind != nil {
				return false, errors.Join(err, errFind)
			}
			if known != nil {
				return false, nil
			}
		default:
			return false, err
		}
		if err = ctx.Err(); err != nil {
			return false, err
		}
	}
}

func (r *ActivityRecorder) recordInTransaction(ctx context.Context, q enginesql.Queries, line activityRow, previousNumber int64, changed activityRow) (warnings []recorderWarning, err error) {
	head, err := readHead(ctx, q)
	if err != nil {
		return nil, err
	}
	number := line.integer("sent_number")
	if number > previousNumber+1 {
		reason := fmt.Sprintf("app %q: the lines %d to %d are not in the outbox", line.text("app_nameid"), previousNumber+1, number-1)
		now := time.Now().UTC().Truncate(time.Microsecond)
		missing := activityRow{"uid": types.GenerateUID(), "app_nameid": line.text("app_nameid"), "activity_name": ActivityNameLinesMissing,
			"activity_result_status": string(ActivityFailed), "error_message": reason, "start_time": now, "actor_kind": ActorKindRecorder, "created_at": now}
		if head, err = r.sealAndInsert(ctx, q, head, missing); err != nil {
			if stored := (*storedOtherwiseError)(nil); errors.As(err, &stored) {
				return nil, fmt.Errorf("the line about missing lines: %v", err) // its values are not those of line
			}
			return nil, fmt.Errorf("the line about missing lines: %w", err)
		}
		warnings = append(warnings, recorderWarning{WarningActivityLinesMissing, reason, "a line about it is in the log",
			map[string]string{"first_number": strconv.FormatInt(previousNumber+1, 10), "last_number": strconv.FormatInt(number-1, 10)}})
	}
	row := activityRow{}
	for _, c := range carriedColumns {
		if v, ok := line[c.name]; ok {
			row[c.name] = v
		}
	}
	for name, v := range changed {
		row[name] = v
	}
	if previous := line.text("previous_activity_uid"); previous != "" {
		id, note, err := findPrevious(ctx, q, row.text("app_nameid"), previous)
		if err != nil {
			return nil, err
		}
		if note == "" {
			row["previous_activity_id"] = id
		} else {
			column := activityColumn{name: "recorder_note", maxLength: 1024, cut: true}
			if row["recorder_note"], err = fitText(q.Type, column, note); err != nil {
				return nil, err
			}
			warnings = append(warnings, recorderWarning{WarningActivityStoryBroken, note, "the line is recorded with a note", map[string]string{"previous_activity_uid": previous}})
		}
	}
	if _, err = r.sealAndInsert(ctx, q, head, row); err != nil {
		return nil, err
	}
	if len(changed) > 0 {
		detail := map[string]string{}
		reason := "the database of the log keeps another form of:"
		for _, c := range carriedColumns {
			if changed.has(c.name) {
				reason += " " + c.name
			}
		}
		warnings = append(warnings, recorderWarning{WarningActivityTextChanged, reason, "the line is recorded and sealed in the form that the database keeps", detail})
	}
	return warnings, nil
}

// logHead is the newest line over the log and the archive. id 0 and an empty seal stand for an empty log.
type logHead struct {
	id   int64
	seal string
}

func readHead(ctx context.Context, q enginesql.Queries) (head logHead, err error) {
	for _, table := range []string{tableLog, tableArchive} {
		rows, err := q.Rows(ctx, "SELECT id, "+sealColumn+" FROM "+q.Table(table)+" ORDER BY id DESC"+q.FirstRows(1), utils.JSON{})
		if err != nil {
			return head, err
		}
		if len(rows) == 0 {
			continue
		}
		row, err := readRow([]activityColumn{{name: "id", kind: columnInteger}, {name: sealColumn}}, rows[0])
		if err != nil {
			return head, err
		}
		if row.integer("id") > head.id {
			head = logHead{row.integer("id"), row.text(sealColumn)}
		}
	}
	return head, nil
}

// storedOtherwiseError says that the database gave texts back in another form than they were written.
type storedOtherwiseError struct{ values activityRow }

func (e *storedOtherwiseError) Error() string {
	return fmt.Sprintf("ACTIVITY_TEXT_CHANGED: the database keeps another form of %d values each time they are written", len(e.values))
}

// sealAndInsert gives the row the next id, seals it, inserts it, and reads it back. The seal is right only when each
// value comes back as it was sealed. A row that comes back otherwise gives an error, and the caller takes it back.
func (r *ActivityRecorder) sealAndInsert(ctx context.Context, q enginesql.Queries, head logHead, row activityRow) (logHead, error) {
	row["id"] = head.id + 1
	row["recorded_at"] = time.Now().UTC().Truncate(time.Microsecond)
	row["seal_key_version"] = int64(r.SealKeys.CurrentVersion)
	seal, err := r.SealKeys.seal(head.seal, row)
	if err != nil {
		return head, err
	}
	row[sealColumn] = seal
	if err = row.checkRequired(logColumns); err != nil {
		return head, err
	}
	if err = insertRow(ctx, q, tableLog, logColumns, row); err != nil {
		return head, err
	}
	rows, err := q.Rows(ctx, "SELECT "+q.Columns(columnNames(logColumns))+" FROM "+q.Table(tableLog)+" WHERE id = :id", utils.JSON{"id": head.id + 1})
	if err != nil {
		return head, err
	}
	if len(rows) != 1 {
		return head, fmt.Errorf("the line with id %d gave %d rows after the insert, not 1", head.id+1, len(rows))
	}
	stored, err := readLogRow(q.Type, rows[0])
	if err != nil {
		return head, err
	}
	otherwise := activityRow{}
	for _, c := range logColumns {
		written, back := row[c.name], stored[c.name]
		if t, ok := written.(time.Time); ok && back != nil && t.Equal(stored.time(c.name)) || written == back {
			continue
		}
		if back == nil || c.kind != columnText && c.kind != columnJSON {
			return head, fmt.Errorf("ACTIVITY_VALUE_CHANGED: column %s was written as %v and comes back as %v", c.name, written, back)
		}
		otherwise[c.name] = back
	}
	if len(otherwise) > 0 {
		return head, &storedOtherwiseError{otherwise}
	}
	return logHead{head.id + 1, seal}, nil
}

// foundLine is a line of the log or the archive.
type foundLine struct {
	id     int64
	app    string
	status ActivityStatus
}

// findLine looks for a line by its uid, in the log before the archive. It gives nil when there is none.
func findLine(ctx context.Context, q enginesql.Queries, uid string) (*foundLine, error) {
	for _, table := range []string{tableLog, tableArchive} {
		rows, err := q.Rows(ctx, "SELECT id, app_nameid, activity_result_status FROM "+q.Table(table)+" WHERE "+q.Column("uid")+" = :line_uid", utils.JSON{"line_uid": uid})
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			continue
		}
		row, err := readRow([]activityColumn{{name: "id", kind: columnInteger}, {name: "app_nameid"}, {name: "activity_result_status"}}, rows[0])
		if err != nil {
			return nil, err
		}
		return &foundLine{row.integer("id"), row.text("app_nameid"), ActivityStatus(row.text("activity_result_status"))}, nil
	}
	return nil, nil
}

// findPrevious gives the id of the line with the start, or a note that says why the line cannot follow it.
func findPrevious(ctx context.Context, q enginesql.Queries, app, uid string) (id int64, note string, err error) {
	previous, err := findLine(ctx, q, uid)
	switch {
	case err != nil:
		return 0, "", err
	case previous == nil:
		return 0, fmt.Sprintf("this line had to follow the line with uid %q, which is not in the log", uid), nil
	case previous.app != app:
		return 0, fmt.Sprintf("this line had to follow the line with uid %q, which is a line of the app %q", uid, previous.app), nil
	case previous.status != ActivityStarted:
		return 0, fmt.Sprintf("this line had to follow the line with uid %q, which has the status %s and starts nothing", uid, previous.status), nil
	}
	for _, table := range []string{tableLog, tableArchive} {
		follower, found, err := q.Integer(ctx, "SELECT id AS n FROM "+q.Table(table)+" WHERE previous_activity_id = :previous", utils.JSON{"previous": previous.id})
		if err != nil {
			return 0, "", err
		}
		if found {
			return 0, fmt.Sprintf("this line had to follow the line with uid %q, which the line with id %d already follows", uid, follower), nil
		}
	}
	return previous.id, "", nil
}

// isNew says if the condition was not there at the last call, or was there with other numbers, and remembers it.
func (r *ActivityRecorder) isNew(c lastingCondition, numbers string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.warned[c] == numbers {
		return false
	}
	if r.warned == nil {
		r.warned = map[lastingCondition]string{}
	}
	r.warned[c] = numbers
	return true
}

func (r *ActivityRecorder) isOver(c lastingCondition) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.warned, c)
}

func (r *ActivityRecorder) warn(ctx context.Context, kind, reason, action string, detail map[string]string) {
	if r.Alarm == nil {
		log.Log.Warnf("%s: %s; %s", kind, reason, action)
		return
	}
	r.Alarm.Warn(ctx, auth_audit.Warning{Time: time.Now(), Kind: kind, Reason: reason, Action: action, Detail: detail})
}
