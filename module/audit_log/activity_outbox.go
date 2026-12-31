package audit_log

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/enginesql"
)

// OutboxLine names a line in the outbox.
type OutboxLine struct {
	UID        string
	SentNumber int64
}

const activitySavepoint = "dxlib_module_activity"

// WriteActivity writes one line to the outbox in the transaction of the change that the line is about. The line and the
// change are then saved together or not at all. The recorder copies the line to the activity log later.
//
// The lines of one app get the numbers 1, 2, 3 without a gap. For that, the transaction holds the counter row of the app
// until it ends, and another transaction that writes a line of the same app waits. So write the line as the last step of
// the transaction. Use the isolation level READ COMMITTED: on PostgreSQL a higher level can fail on the counter row.
//
// After an error the line and its number are taken back, and the transaction can go on, as far as the engine allows it.
// Whether the change may be saved without its line is the decision of the caller.
func WriteActivity(ctx context.Context, dtx *databases.DXDatabaseTx, a Activity) (OutboxLine, error) {
	q := enginesql.InTransaction(dtx)
	row, err := a.row(q.Type, time.Now())
	if err != nil {
		return OutboxLine{}, err
	}
	set, back := "SAVEPOINT "+activitySavepoint, "ROLLBACK TO SAVEPOINT "+activitySavepoint
	if q.Type == base.DXDatabaseTypeSQLServer {
		set, back = "SAVE TRANSACTION "+activitySavepoint, "ROLLBACK TRANSACTION "+activitySavepoint
	}
	if _, err = dtx.ExecContext(ctx, set); err != nil {
		return OutboxLine{}, fmt.Errorf("ACTIVITY_NOT_WRITTEN: cannot set a savepoint: %w", err)
	}
	number, err := writeOutboxRow(ctx, q, row)
	if err != nil {
		if _, errBack := dtx.ExecContext(ctx, back); errBack != nil {
			err = errors.Join(err, fmt.Errorf("the transaction cannot go on, roll it back: %w", errBack))
		}
		return OutboxLine{}, fmt.Errorf("ACTIVITY_NOT_WRITTEN: app %q, activity %q: %w", a.AppNameId, a.ActivityName, err)
	}
	return OutboxLine{UID: row.text("uid"), SentNumber: number}, nil
}

func writeOutboxRow(ctx context.Context, q enginesql.Queries, row activityRow) (int64, error) {
	app := row.text("app_nameid")
	number, err := nextOutboxNumber(ctx, q, app)
	if err != nil {
		return 0, err
	}
	// The counter row is locked now, so no other line of this app can take the same previous line in between.
	if previous := row.text("previous_activity_uid"); previous != "" {
		_, used, err := q.Integer(ctx, "SELECT sent_number AS n FROM "+q.Table(tableOutbox)+" WHERE previous_activity_uid = :previous", utils.JSON{"previous": previous})
		if err != nil {
			return 0, err
		}
		if used {
			return 0, fmt.Errorf("ACTIVITY_ALREADY_FOLLOWED: the line %q already has a following line", previous)
		}
	}
	row["sent_number"] = number
	if err = insertRow(ctx, q, tableOutbox, outboxColumns, row); err != nil {
		if databases.IsDuplicateKeyError(err) {
			err = fmt.Errorf("the uid %q, the previous line %q or the number %d is in the outbox already; when the outbox comes from a backup, run RestoreOutboxNumbers: %w", row.text("uid"), row.text("previous_activity_uid"), number, err)
		}
		return 0, err
	}
	return number, nil
}

// nextOutboxNumber takes the next number of the app and keeps its counter row locked until the transaction ends.
func nextOutboxNumber(ctx context.Context, q enginesql.Queries, app string) (int64, error) {
	counter, args := q.Table(tableOutboxCounter), utils.JSON{"app": app}
	add := "UPDATE " + counter + " SET last_number = last_number + 1 WHERE app_nameid = :app"
	var err error
	switch q.Type {
	case base.DXDatabaseTypeMariaDB:
		_, err = q.Exec(ctx, "INSERT INTO "+counter+" (app_nameid, last_number) VALUES (:app, 1) ON DUPLICATE KEY UPDATE last_number = last_number + 1", args)
	case base.DXDatabaseTypeSQLServer, base.DXDatabaseTypeOracle:
		var changed int64
		if changed, err = q.Exec(ctx, add, args); err != nil || changed > 0 {
			break
		}
		insert := "INSERT INTO " + counter + " (app_nameid, last_number) VALUES (:app, 0)"
		if q.Type == base.DXDatabaseTypeSQLServer {
			// The lock on the key that is not there yet keeps a second transaction from the same insert.
			insert = "INSERT INTO " + counter + " (app_nameid, last_number) SELECT :app, 0 WHERE NOT EXISTS (SELECT 1 FROM " + counter + " WITH (UPDLOCK, HOLDLOCK) WHERE app_nameid = :app)"
		}
		// Another transaction can make the first row of the app at the same time. Oracle then gives a duplicate key.
		if _, err = q.Exec(ctx, insert, args); err != nil && !databases.IsDuplicateKeyError(err) {
			break
		}
		if changed, err = q.Exec(ctx, add, args); err == nil && changed == 0 {
			err = fmt.Errorf("the row of the app is not there after it was made")
		}
	default:
		_, err = q.Exec(ctx, "INSERT INTO "+counter+" AS c (app_nameid, last_number) VALUES (:app, 1) ON CONFLICT (app_nameid) DO UPDATE SET last_number = c.last_number + 1", args)
	}
	if err != nil {
		return 0, fmt.Errorf("the counter of the app %q: %w", app, err)
	}
	number, found, err := q.Integer(ctx, "SELECT last_number AS n FROM "+counter+" WHERE app_nameid = :app", args)
	if err == nil && !found {
		err = fmt.Errorf("no row")
	}
	if err != nil {
		return 0, fmt.Errorf("the counter of the app %q cannot be read: %w", app, err)
	}
	return number, nil
}

// insertRow inserts the values that the row has. The columns that can hold a long text come last: Oracle refuses a long
// value before a short one.
func insertRow(ctx context.Context, q enginesql.Queries, table string, columns []activityColumn, row activityRow) error {
	present := make([]activityColumn, 0, len(columns))
	for _, c := range columns {
		if row.has(c.name) {
			present = append(present, c)
		}
	}
	sort.SliceStable(present, func(i, j int) bool { return !present[i].inBytes && present[j].inBytes })
	args := utils.JSON{}
	places := ""
	for i, c := range present {
		v := row[c.name]
		if t, ok := v.(time.Time); ok {
			v = q.Time(t)
		}
		args[c.name] = v
		if i > 0 {
			places += ", "
		}
		places += ":" + c.name
	}
	changed, err := q.Exec(ctx, "INSERT INTO "+q.Table(table)+" ("+q.Columns(columnNames(present))+") VALUES ("+places+")", args)
	if err == nil && changed != 1 {
		err = fmt.Errorf("the insert into %s made %d rows, not 1", table, changed)
	}
	return err
}

// outboxState compares the outbox of one app with the lines that the log and the archive have of it.
type outboxState struct {
	counter      int64 // last_number of the counter
	lastSent     int64 // the highest sent_number in the log or the archive, 0 for none
	lastSentUID  string
	numbersReset bool // the outbox gives numbers that the log already has
}

const restoredOutboxAdvice = "the outbox was probably put back from a backup; stop the app and run RestoreOutboxNumbers"

// readOutboxState reads the log before the archive, so that a line that is archived in between is seen. It reads the
// counter after both: a line that is written and recorded in between is then never above the counter.
func readOutboxState(ctx context.Context, outbox, activityLog enginesql.Queries, app string) (s outboxState, err error) {
	for _, table := range []string{tableLog, tableArchive} {
		rows, err := activityLog.Rows(ctx, "SELECT sent_number, "+activityLog.Column("uid")+" FROM "+activityLog.Table(table)+
			" WHERE app_nameid = :app AND sent_number IS NOT NULL ORDER BY sent_number DESC"+activityLog.FirstRows(1), utils.JSON{"app": app})
		if err != nil {
			return s, err
		}
		if len(rows) == 0 {
			continue
		}
		row, err := readRow([]activityColumn{{name: "sent_number", kind: columnInteger}, {name: "uid"}}, rows[0])
		if err != nil {
			return s, err
		}
		if n := row.integer("sent_number"); n > s.lastSent {
			s.lastSent, s.lastSentUID = n, row.text("uid")
		}
	}
	if s.counter, _, err = outbox.Integer(ctx, "SELECT last_number AS n FROM "+outbox.Table(tableOutboxCounter)+" WHERE app_nameid = :app", utils.JSON{"app": app}); err != nil || s.lastSent == 0 {
		return s, err
	}
	if s.numbersReset = s.counter < s.lastSent; s.numbersReset {
		return s, nil
	}
	rows, err := outbox.Rows(ctx, "SELECT "+outbox.Column("uid")+" FROM "+outbox.Table(tableOutbox)+" WHERE app_nameid = :app AND sent_number = :number", utils.JSON{"app": app, "number": s.lastSent})
	if err != nil || len(rows) == 0 {
		return s, err
	}
	row, err := readRow([]activityColumn{{name: "uid"}}, rows[0])
	s.numbersReset = row.text("uid") != s.lastSentUID
	return s, err
}

func (s outboxState) check(app string) error {
	if !s.numbersReset {
		return nil
	}
	return fmt.Errorf("ACTIVITY_OUTBOX_NUMBERS_REUSED: app %q: the log has the numbers up to %d (uid %q), and the outbox (counter %d) gives them again: %s", app, s.lastSent, s.lastSentUID, s.counter, restoredOutboxAdvice)
}

// outboxApps gives the apps that have a counter, in a fixed order.
func outboxApps(ctx context.Context, outbox enginesql.Queries) ([]string, error) {
	rows, err := outbox.Rows(ctx, "SELECT app_nameid FROM "+outbox.Table(tableOutboxCounter)+" ORDER BY app_nameid", utils.JSON{})
	if err != nil {
		return nil, err
	}
	apps := make([]string, 0, len(rows))
	for _, row := range rows {
		r, err := readRow([]activityColumn{{name: "app_nameid"}}, row)
		if err != nil {
			return nil, err
		}
		apps = append(apps, r.text("app_nameid"))
	}
	return apps, nil
}

// OutboxKeepTime is how long CleanOutbox should keep a line after it was recorded. When the activity log is put back
// from a backup that is not older, the recorder fills it again from the outbox.
const OutboxKeepTime = 7 * 24 * time.Hour

// CleanOutbox deletes the lines that were recorded longer than keep ago. The newest recorded line of each app always
// stays: with it the recorder sees that an outbox was put back from a backup. It gives the number of deleted lines.
func CleanOutbox(ctx context.Context, outboxDatabaseNameId, logDatabaseNameId string, keep time.Duration) (deleted int64, err error) {
	if keep < 0 {
		return 0, fmt.Errorf("ACTIVITY_OUTBOX_NOT_CLEANED: keep is %s, and it cannot be below zero", keep)
	}
	outboxDatabase, logDatabase, err := twoDatabases(outboxDatabaseNameId, logDatabaseNameId)
	if err != nil {
		return 0, err
	}
	outbox, activityLog := enginesql.OnDatabase(outboxDatabase), enginesql.OnDatabase(logDatabase)
	apps, err := outboxApps(ctx, outbox)
	if err != nil {
		return 0, err
	}
	before := activityLog.Time(time.Now().Add(-keep))
	var failures []error
	for _, app := range apps {
		n, err := cleanOutboxOfApp(ctx, outbox, activityLog, app, before)
		deleted += n
		if err != nil {
			failures = append(failures, fmt.Errorf("ACTIVITY_OUTBOX_NOT_CLEANED: app %q: %w", app, err))
		}
	}
	return deleted, errors.Join(failures...)
}

func cleanOutboxOfApp(ctx context.Context, outbox, activityLog enginesql.Queries, app string, before any) (int64, error) {
	state, err := readOutboxState(ctx, outbox, activityLog, app)
	if err != nil {
		return 0, err
	}
	if err = state.check(app); err != nil {
		return 0, err
	}
	var last int64
	for _, table := range []string{tableLog, tableArchive} {
		n, _, err := activityLog.Integer(ctx, "SELECT MAX(sent_number) AS n FROM "+activityLog.Table(table)+" WHERE app_nameid = :app AND recorded_at < :before", utils.JSON{"app": app, "before": before})
		if err != nil {
			return 0, err
		}
		last = max(last, n)
	}
	last = min(last, state.lastSent-1)
	if last < 1 {
		return 0, nil
	}
	return outbox.Exec(ctx, "DELETE FROM "+outbox.Table(tableOutbox)+" WHERE app_nameid = :app AND sent_number <= :last", utils.JSON{"app": app, "last": last})
}

// RestoreOutboxNumbers repairs the numbers of one app after its outbox was put back from a backup. The outbox then gives
// numbers that the activity log already has, and the recorder stops with ACTIVITY_OUTBOX_NUMBERS_REUSED.
// The lines that are not in the log move up by one constant, to numbers after the last one in the log. A number that is
// missing between them stays missing, so the recorder still reports it. The counter moves up too, and never down.
// It gives the constant: 0 when nothing had to change. Stop the app before the call: the call locks the counter, but a
// number that the app read before is not taken back.
func RestoreOutboxNumbers(ctx context.Context, outboxDatabaseNameId, logDatabaseNameId, appNameId string) (movedBy int64, err error) {
	outboxDatabase, logDatabase, err := twoDatabases(outboxDatabaseNameId, logDatabaseNameId)
	if err != nil {
		return 0, err
	}
	activityLog := enginesql.OnDatabase(logDatabase)
	err = enginesql.Transaction(ctx, outboxDatabase, func(outbox enginesql.Queries) error {
		movedBy, err = restoreOutboxNumbers(ctx, outbox, activityLog, appNameId)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("ACTIVITY_OUTBOX_NOT_REPAIRED: app %q: %w", appNameId, err)
	}
	return movedBy, nil
}

func restoreOutboxNumbers(ctx context.Context, outbox, activityLog enginesql.Queries, app string) (int64, error) {
	counter := outbox.Table(tableOutboxCounter)
	locked, err := outbox.Exec(ctx, "UPDATE "+counter+" SET last_number = last_number + 0 WHERE app_nameid = :app", utils.JSON{"app": app})
	if err != nil {
		return 0, err
	}
	state, err := readOutboxState(ctx, outbox, activityLog, app)
	if err != nil || state.lastSent == 0 {
		return 0, err
	}
	if locked == 0 { // no row, or MariaDB, which counts a row only when a value changes
		exists, _, err := outbox.Integer(ctx, "SELECT COUNT(*) AS n FROM "+counter+" WHERE app_nameid = :app", utils.JSON{"app": app})
		if err != nil {
			return 0, err
		}
		if exists == 0 {
			if _, err = outbox.Exec(ctx, "INSERT INTO "+counter+" (app_nameid, last_number) VALUES (:app, 0)", utils.JSON{"app": app}); err != nil {
				return 0, err
			}
		}
	}
	// From the highest number down to the first line that the log has: the lines above it are not in the log.
	var toMove []int64
	common := int64(-1)
	const page = 200
	for below := int64(1<<62 - 1); common < 0; {
		rows, err := outbox.Rows(ctx, "SELECT sent_number, "+outbox.Column("uid")+" FROM "+outbox.Table(tableOutbox)+
			" WHERE app_nameid = :app AND sent_number < :below ORDER BY sent_number DESC"+outbox.FirstRows(page), utils.JSON{"app": app, "below": below})
		if err != nil {
			return 0, err
		}
		for _, r := range rows {
			line, err := readRow([]activityColumn{{name: "sent_number", kind: columnInteger}, {name: "uid"}}, r)
			if err != nil {
				return 0, err
			}
			below = line.integer("sent_number")
			known, err := findLine(ctx, activityLog, line.text("uid"))
			if err != nil {
				return 0, err
			}
			if known != nil {
				common = below
				break
			}
			toMove = append(toMove, below)
		}
		if common < 0 && len(rows) < page {
			break
		}
	}
	if state.counter >= state.lastSent && (len(toMove) == 0 || toMove[len(toMove)-1] > state.lastSent) {
		return 0, nil
	}
	if common < 0 { // no line of the outbox is in the log: the first line to move comes right after the log
		common = state.counter
		if len(toMove) > 0 {
			common = toMove[len(toMove)-1] - 1
		}
	}
	by := state.lastSent - common
	if by <= 0 {
		return 0, fmt.Errorf("the outbox has the line %d of the log at the number %d; these numbers cannot be repaired by moving lines", state.lastSent, common)
	}
	for _, n := range toMove { // the highest first, so that a number is free before it is used
		if _, err = outbox.Exec(ctx, "UPDATE "+outbox.Table(tableOutbox)+" SET sent_number = :new_number WHERE app_nameid = :app AND sent_number = :old_number", utils.JSON{"new_number": n + by, "app": app, "old_number": n}); err != nil {
			return 0, err
		}
	}
	_, err = outbox.Exec(ctx, "UPDATE "+counter+" SET last_number = :last_number WHERE app_nameid = :app", utils.JSON{"last_number": max(state.lastSent, state.counter+by), "app": app})
	return by, err
}

func twoDatabases(outboxNameId, logNameId string) (outbox, activityLog *databases.DXDatabase, err error) {
	if outbox, err = enginesql.Database(outboxNameId); err != nil {
		return nil, nil, err
	}
	activityLog, err = enginesql.Database(logNameId)
	return outbox, activityLog, err
}
