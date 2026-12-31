package audit_log

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/enginesql"
)

// ActivityArchiver moves old lines from the activity log to its archive. Give it a database account of its own: it has
// to delete lines of user_activity_log, and the account of the recorder must not have that right.
type ActivityArchiver struct {
	LogDatabaseNameId string
	SealKeys          ActivitySealKeys
}

// Archive moves the lines that were recorded before the given time, the oldest first and at most maxLines (1 or more).
// It gives the number of moved lines. A moved line keeps its id and its seal. The newest line always stays in the log.
// The seals are checked first: when one is wrong, nothing moves. All lines move in one transaction.
func (a *ActivityArchiver) Archive(ctx context.Context, before time.Time, maxLines int) (moved int64, err error) {
	if maxLines < 1 {
		return 0, fmt.Errorf("ACTIVITY_NOT_ARCHIVED: maxLines is %d, and it must be 1 or more", maxLines)
	}
	d, err := enginesql.Database(a.LogDatabaseNameId)
	if err != nil {
		return 0, err
	}
	err = enginesql.Transaction(ctx, d, func(q enginesql.Queries) error {
		moved, err = a.archive(ctx, q, before, maxLines)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("ACTIVITY_NOT_ARCHIVED: database %q: %w", a.LogDatabaseNameId, err)
	}
	return moved, nil
}

func (a *ActivityArchiver) archive(ctx context.Context, q enginesql.Queries, before time.Time, maxLines int) (int64, error) {
	newest, found, err := q.Integer(ctx, "SELECT MAX(id) AS n FROM "+q.Table(tableLog), utils.JSON{})
	if err != nil || !found {
		return 0, err
	}
	head := logHead{}
	rows, err := q.Rows(ctx, "SELECT id, "+sealColumn+" FROM "+q.Table(tableArchive)+" ORDER BY id DESC"+q.FirstRows(1), utils.JSON{})
	if err != nil {
		return 0, err
	}
	if len(rows) > 0 {
		row, err := readRow([]activityColumn{{name: "id", kind: columnInteger}, {name: sealColumn}}, rows[0])
		if err != nil {
			return 0, err
		}
		head = logHead{row.integer("id"), row.text(sealColumn)}
	}
	first := head.id + 1
	for head.id-first+1 < int64(maxLines) {
		page := int(min(checkPage, int64(maxLines)-(head.id-first+1)))
		lines, err := readLines(ctx, q, tableLog, "id > :after", utils.JSON{"after": head.id}, "id", page)
		if err != nil {
			return 0, err
		}
		stop := len(lines) < page
		for _, line := range lines {
			if line.integer("id") == newest || !line.time("recorded_at").Before(before) {
				stop = true
				break
			}
			if head, err = a.SealKeys.checkLine(head, line); err != nil {
				return 0, err
			}
		}
		if stop {
			break
		}
	}
	count := head.id - first + 1
	if count == 0 {
		return 0, nil
	}
	columns, args := q.Columns(columnNames(logColumns)), utils.JSON{"first_id": first, "last_id": head.id}
	where := " FROM " + q.Table(tableLog) + " WHERE id >= :first_id AND id <= :last_id"
	copied, err := q.Exec(ctx, "INSERT INTO "+q.Table(tableArchive)+" ("+columns+") SELECT "+columns+where, args)
	if err != nil {
		return 0, err
	}
	deleted, err := q.Exec(ctx, "DELETE"+where, args)
	if err != nil {
		return 0, err
	}
	if copied != count || deleted != count {
		return 0, fmt.Errorf("the lines %d to %d are %d lines, but %d were copied and %d deleted", first, head.id, count, copied, deleted)
	}
	return count, nil
}

const checkPage = 500

// checkLine checks that the line comes right after previous and that its seal is right. It gives the line as the head.
func (k ActivitySealKeys) checkLine(previous logHead, line activityRow) (logHead, error) {
	id := line.integer("id")
	if id != previous.id+1 {
		return previous, fmt.Errorf("ACTIVITY_LOG_LINE_MISSING: the line with id %d is not there; the next one has id %d", previous.id+1, id)
	}
	seal, err := k.seal(previous.seal, line)
	if err != nil {
		return previous, fmt.Errorf("the line with id %d: %w", id, err)
	}
	if !sameSeal(seal, line.text(sealColumn)) {
		return previous, fmt.Errorf("ACTIVITY_LOG_LINE_CHANGED: the seal of the line with id %d (uid %q) is not right: this line was changed after it was recorded, or the line before it was replaced", id, line.text("uid"))
	}
	return logHead{id, seal}, nil
}

// ActivityCheckPoint is the last line that a check of the seals reached. Keep it outside the database of the log. The
// seals show each line that is changed, deleted or put in between, but not that the newest lines are deleted: only a
// check that starts from a kept check point shows that.
type ActivityCheckPoint struct {
	Id   int64
	Seal string
}

// CheckActivitySeals checks the lines after from, in the log and the archive together, and gives the new check point.
// The zero ActivityCheckPoint checks everything. The first line that is missing or changed gives an error that names
// it: ACTIVITY_LOG_LINE_MISSING or ACTIVITY_LOG_LINE_CHANGED. The check point is then the last line that is right.
// A line whose seal_key_version is not in keys gives ACTIVITY_SEAL_KEY_UNKNOWN: the key is missing, or the line changed.
// It only reads, and the recorder and the archiver can work at the same time.
func CheckActivitySeals(ctx context.Context, logDatabaseNameId string, keys ActivitySealKeys, from ActivityCheckPoint) (ActivityCheckPoint, error) {
	d, err := enginesql.Database(logDatabaseNameId)
	if err != nil {
		return from, err
	}
	q := enginesql.OnDatabase(d)
	newest, err := readHead(ctx, q)
	if err != nil {
		return from, err
	}
	if newest.id < from.Id {
		return from, fmt.Errorf("ACTIVITY_LOG_LINE_MISSING: the newest line has id %d, and the last check reached id %d", newest.id, from.Id)
	}
	head := logHead{from.Id, from.Seal}
	if from.Id > 0 {
		// The kept seal must still be the one of its line.
		lines, err := readBoth(ctx, q, from.Id, from.Id)
		if err != nil {
			return from, err
		}
		if len(lines) == 0 {
			return from, fmt.Errorf("ACTIVITY_LOG_LINE_MISSING: the line with id %d, which the last check reached, is not there", from.Id)
		}
		for _, line := range lines {
			if !sameSeal(line.text(sealColumn), from.Seal) {
				return from, fmt.Errorf("ACTIVITY_LOG_LINE_CHANGED: the line with id %d has another seal than at the last check", from.Id)
			}
		}
	}
	for head.id < newest.id {
		last := min(head.id+checkPage, newest.id)
		lines, err := readBoth(ctx, q, head.id+1, last)
		if err != nil {
			return ActivityCheckPoint{head.id, head.seal}, err
		}
		before := head
		for _, line := range lines {
			// A line that the archiver moves at this moment can come twice. Both must be right.
			if line.integer("id") != head.id {
				before = head
			}
			if head, err = keys.checkLine(before, line); err != nil {
				return ActivityCheckPoint{before.id, before.seal}, err
			}
		}
		if head.id < last {
			return ActivityCheckPoint{head.id, head.seal}, fmt.Errorf("ACTIVITY_LOG_LINE_MISSING: the line with id %d is not there", head.id+1)
		}
	}
	return ActivityCheckPoint{head.id, head.seal}, nil
}

// readBoth gives the lines with the ids from first to last, of the log and the archive, in the order of the id. It reads
// the log first, so that a line that is archived in between is seen.
func readBoth(ctx context.Context, q enginesql.Queries, first, last int64) ([]activityRow, error) {
	var lines []activityRow
	for _, table := range []string{tableLog, tableArchive} {
		part, err := readLines(ctx, q, table, "id >= :first_id AND id <= :last_id", utils.JSON{"first_id": first, "last_id": last}, "id", int(last-first+1))
		if err != nil {
			return nil, err
		}
		lines = append(lines, part...)
	}
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].integer("id") < lines[j].integer("id") })
	return lines, nil
}

func readLines(ctx context.Context, q enginesql.Queries, table, where string, args utils.JSON, orderBy string, limit int) ([]activityRow, error) {
	statement := "SELECT " + q.Columns(columnNames(logColumns)) + " FROM " + q.Table(table)
	if where != "" {
		statement += " WHERE " + where
	}
	rows, err := q.Rows(ctx, statement+" ORDER BY "+orderBy+q.FirstRows(limit), args)
	if err != nil {
		return nil, err
	}
	lines := make([]activityRow, 0, len(rows))
	for _, r := range rows {
		line, err := readLogRow(q.Type, r)
		if err != nil {
			return nil, fmt.Errorf("%s, the line with id %v: %w", table, r["id"], err)
		}
		lines = append(lines, line)
	}
	return lines, nil
}
