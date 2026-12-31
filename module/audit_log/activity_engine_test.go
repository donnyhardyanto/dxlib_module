package audit_log

// Runs on real databases, as tools/test-activity-record.sh starts them. Without its variables it is skipped.

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib_module/v2/module/auth_audit"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/enginesql"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/enginesql/enginetest"
)

var ctx = context.Background()

// record is the activity record in one database.
type record struct {
	t        *testing.T
	d        *databases.DXDatabase
	q        enginesql.Queries
	keys     ActivitySealKeys
	recorder *ActivityRecorder
	mu       sync.Mutex
	warnings []auth_audit.Warning
}

func eachEngine(t *testing.T, f func(t *testing.T, r *record)) {
	enginetest.Each(t, []string{"AUDIT_LOG"}, func(t *testing.T, d *databases.DXDatabase) {
		for _, set := range []SchemaSet{SchemaSetErrorLog, SchemaSetActivityOutbox, SchemaSetActivityLog} {
			statements, err := SchemaStatements(d.DatabaseType, set)
			if err != nil {
				t.Fatal(err)
			}
			enginetest.Run(t, d, statements...)
		}
		r := &record{t: t, d: d, q: enginesql.OnDatabase(d), keys: testSealKeys(t)}
		r.recorder = &ActivityRecorder{OutboxDatabaseNameId: d.NameId, LogDatabaseNameId: d.NameId, SealKeys: r.keys,
			Alarm: auth_audit.AlarmFunc(func(_ context.Context, w auth_audit.Warning) {
				r.mu.Lock()
				defer r.mu.Unlock()
				r.warnings = append(r.warnings, w)
			})}
		f(t, r)
	})
}

// write writes the lines in one transaction and commits it.
func (r *record) write(activities ...Activity) []OutboxLine {
	r.t.Helper()
	var lines []OutboxLine
	r.inTransaction(func(dtx *databases.DXDatabaseTx) {
		for _, a := range activities {
			line, err := WriteActivity(ctx, dtx, a)
			if err != nil {
				r.t.Fatal(err)
			}
			lines = append(lines, line)
		}
	})
	return lines
}

func (r *record) begin() *databases.DXDatabaseTx {
	r.t.Helper()
	dtx, err := r.d.TransactionBegin(ctx, databases.LevelReadCommitted)
	if err != nil {
		r.t.Fatal(err)
	}
	return dtx
}

func (r *record) inTransaction(f func(dtx *databases.DXDatabaseTx)) {
	r.t.Helper()
	dtx := r.begin()
	defer func() { _ = dtx.Rollback() }() // does nothing after the commit
	f(dtx)
	if err := dtx.Commit(); err != nil {
		r.t.Fatal(err)
	}
}

func (r *record) mustRecord(want int) {
	r.t.Helper()
	n, err := r.recorder.Record(ctx)
	if err != nil || n != want {
		r.t.Fatalf("Record gave %d lines and %v, want %d", n, err, want)
	}
}

func (r *record) mustCheck(from ActivityCheckPoint, wantId int64) ActivityCheckPoint {
	r.t.Helper()
	p, err := CheckActivitySeals(ctx, r.d.NameId, r.keys, from)
	if err != nil || p.Id != wantId {
		r.t.Fatalf("CheckActivitySeals reached id %d with %v, want %d", p.Id, err, wantId)
	}
	return p
}

func (r *record) checkFails(from ActivityCheckPoint, want string, wantId int64) {
	r.t.Helper()
	p, err := CheckActivitySeals(ctx, r.d.NameId, r.keys, from)
	if err == nil || !strings.HasPrefix(err.Error(), want) || p.Id != wantId {
		r.t.Errorf("CheckActivitySeals reached id %d with %v, want %d with %s", p.Id, err, wantId, want)
	}
}

func (r *record) exec(n int64, statement string, args utils.JSON) {
	r.t.Helper()
	enginetest.Exec(r.t, r.d, n, statement, args)
}

func (r *record) count(table string) int64 {
	r.t.Helper()
	n, _, err := r.q.Integer(ctx, "SELECT COUNT(*) AS n FROM "+r.q.Table(table), utils.JSON{})
	if err != nil {
		r.t.Fatal(err)
	}
	return n
}

// takeWarnings gives the kinds of the warnings since the last call.
func (r *record) takeWarnings() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var kinds []string
	for _, w := range r.warnings {
		kinds = append(kinds, w.Kind)
	}
	r.warnings = nil
	return kinds
}

func (r *record) noWarnings() {
	r.t.Helper()
	if w := r.takeWarnings(); len(w) > 0 {
		r.t.Errorf("warnings %v, want none", w)
	}
}

func (r *record) list(f ActivityFilter) []ActivityLine {
	r.t.Helper()
	lines, err := ListActivities(ctx, r.d.NameId, f)
	if err != nil {
		r.t.Fatal(err)
	}
	return lines
}

func numbers(lines []OutboxLine) []int64 {
	var n []int64
	for _, l := range lines {
		n = append(n, l.SentNumber)
	}
	return n
}

func ids(lines []ActivityLine) []int64 {
	var n []int64
	for _, l := range lines {
		n = append(n, l.Id)
	}
	return n
}

func same[T comparable](t *testing.T, what string, got, want []T) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: %v, want %v", what, got, want)
	}
}

func fullActivity(at time.Time) Activity {
	return Activity{AppNameId: "shop", ActivityName: "item.change", ResultStatus: ActivityFailed, ErrorMessage: "not é possible\nline 2",
		StartTime: at, EndTime: at.Add(1500 * time.Microsecond), ActorKind: "user", UserId: "7", UserUID: "user-7", UserLoginId: "ann",
		UserFullname: "Ann Ünal 山", APIURL: "/v1/item/change", APITitle: "Change item", Method: "POST", StatusCode: 409, RequestUID: "request-1",
		IPAddress: "2001:db8::1", IPAddressWebApp: "192.0.2.10", OrganizationUID: "organization-1", RecordKind: "item", RecordUID: "item-1",
		RecordName: "a <b> & c", ChangedFields: utils.JSON{"name": map[string]any{"old": "山", "new": "x\ty"}, "count": []any{1.5, float64(200), nil, true}}}
}

// A line comes back from the log as it was written: every column, whole microseconds, on every engine.
func TestEngineALineKeepsEachValue(t *testing.T) {
	eachEngine(t, func(t *testing.T, r *record) {
		at := time.Date(2026, 1, 2, 23, 59, 59, 123456000, time.FixedZone("", -5*3600))
		a := fullActivity(at)
		plain := testActivity("item.look")
		written := r.write(a, plain)
		same(t, "numbers", numbers(written), []int64{1, 2})
		r.mustRecord(2)
		r.mustRecord(0)
		r.noWarnings()

		lines := r.list(ActivityFilter{})
		same(t, "ids", ids(lines), []int64{2, 1})
		got := lines[1]
		if !got.StartTime.Equal(a.StartTime) || !got.EndTime.Equal(a.EndTime) {
			t.Errorf("times %v and %v, want %v and %v", got.StartTime, got.EndTime, a.StartTime, a.EndTime)
		}
		if got.CreatedAt.IsZero() || got.RecordedAt.Before(got.CreatedAt) || time.Since(got.RecordedAt) > 5*time.Minute || got.SentNumber != 1 || got.SealKeyVersion != 1 {
			t.Errorf("the values of the recorder are wrong: %+v", got)
		}
		a.UID = written[0].UID
		got.StartTime, got.EndTime = a.StartTime, a.EndTime
		if !reflect.DeepEqual(got.Activity, a) {
			t.Errorf("got  %+v\nwant %+v", got.Activity, a)
		}
		if p := lines[0]; p.ErrorMessage != "" || p.ChangedFields != nil || !p.EndTime.IsZero() || p.StatusCode != 0 {
			t.Errorf("empty values came back as %+v", p)
		}
		r.mustCheck(ActivityCheckPoint{}, 2)

		// The module's own table reads the view.
		var al DxmAudit
		al.InitWithSchema(r.d.NameId, r.d.NameId)
		_, row, err := al.UserActivityLog.SelectOne(ctx, &log.Log, []string{"id", "uid", "ip_address_web_app"}, utils.JSON{"uid": written[0].UID}, nil, nil)
		if err != nil || row["ip_address_web_app"] != a.IPAddressWebApp {
			t.Errorf("UserActivityLog gives %v, %v", row, err)
		}
	})
}

// The longest texts, many times: the driver of Oracle binds a long value in another way.
func TestEngineLongTexts(t *testing.T) {
	eachEngine(t, func(t *testing.T, r *record) {
		a := fullActivity(time.Now())
		a.ErrorMessage = strings.Repeat("é", 16000)
		a.ChangedFields = utils.JSON{"text": strings.Repeat("山", (changedFieldsMaxBytes-11)/3)}
		a.UserFullname = strings.Repeat("ü", 300)
		a.APIURL = "/" + strings.Repeat("u", 2000)
		a.UserId = strings.Repeat("7", 255)
		for range 20 {
			a.UID = ""
			r.write(a)
		}
		r.mustRecord(20)
		r.noWarnings()
		for _, l := range r.list(ActivityFilter{}) {
			if len(l.ErrorMessage) < 15990 || !reflect.DeepEqual(l.ChangedFields, a.ChangedFields) || len(l.APIURL) != 1024 || l.UserId != a.UserId {
				t.Fatalf("line %d: error_message %d bytes, api_url %d", l.Id, len(l.ErrorMessage), len(l.APIURL))
			}
		}
		r.mustCheck(ActivityCheckPoint{}, 20)
	})
}

// The numbers of an app have no gap, whatever fails, and the transaction can go on after a refused line.
func TestEngineOutboxNumbersHaveNoGap(t *testing.T) {
	eachEngine(t, func(t *testing.T, r *record) {
		start := testActivity("import")
		start.ResultStatus = ActivityStarted
		first := r.write(start)[0]
		end := testActivity("import")
		end.PreviousActivityUID = first.UID

		r.inTransaction(func(dtx *databases.DXDatabaseTx) {
			if _, err := WriteActivity(ctx, dtx, end); err != nil {
				t.Fatal(err)
			}
			_, err := WriteActivity(ctx, dtx, end)
			if err == nil || !strings.Contains(err.Error(), "ACTIVITY_ALREADY_FOLLOWED") {
				t.Errorf("a second end gives %v", err)
			}
			double := testActivity("item.add")
			double.UID = first.UID
			if _, err = WriteActivity(ctx, dtx, double); err == nil || !strings.Contains(err.Error(), "is in the outbox already") {
				t.Errorf("a uid that is there gives %v", err)
			}
			if _, err = WriteActivity(ctx, dtx, Activity{}); err == nil {
				t.Error("an empty activity gives no error")
			}
			line, err := WriteActivity(ctx, dtx, testActivity("item.add"))
			if err != nil || line.SentNumber != 3 {
				t.Errorf("after the errors: number %d, %v; want 3", line.SentNumber, err)
			}
		})
		dtx := r.begin()
		if line, err := WriteActivity(ctx, dtx, testActivity("taken.back")); err != nil || line.SentNumber != 4 {
			t.Errorf("number %d, %v", line.SentNumber, err)
		}
		if err := dtx.Rollback(); err != nil {
			t.Fatal(err)
		}
		other := testActivity("item.add")
		other.AppNameId = "office"
		same(t, "numbers", numbers(r.write(testActivity("item.add"), other)), []int64{4, 1})
		r.mustRecord(5)
		r.noWarnings()
	})
}

// The first lines of an app that is new, from many transactions at once.
func TestEngineManyWritersAtOnce(t *testing.T) {
	eachEngine(t, func(t *testing.T, r *record) {
		const writers, each = 4, 5
		var wg sync.WaitGroup
		failures := make(chan error, writers*each)
		got := make(chan int64, writers*each)
		for range writers {
			wg.Go(func() {
				for range each {
					dtx, err := r.d.TransactionBegin(ctx, databases.LevelReadCommitted)
					if err != nil {
						failures <- err
						continue
					}
					line, err := WriteActivity(ctx, dtx, testActivity("item.add"))
					if err != nil {
						failures <- errors.Join(err, dtx.Rollback())
						continue
					}
					if err = dtx.Commit(); err != nil {
						failures <- err
						continue
					}
					got <- line.SentNumber
				}
			})
		}
		wg.Wait()
		close(failures)
		close(got)
		for err := range failures {
			t.Error(err)
		}
		var all, want []int64
		for n := range got {
			all = append(all, n)
			want = append(want, int64(len(all)))
		}
		slices.Sort(all)
		same(t, "numbers", all, want)
		r.mustRecord(writers * each)
		r.noWarnings()
	})
}

// Recorders that work at the same time record each line once, without a gap in the ids.
func TestEngineManyRecordersAtOnce(t *testing.T) {
	eachEngine(t, func(t *testing.T, r *record) {
		const lines = 30
		for range lines {
			r.write(testActivity("item.add"))
		}
		var wg sync.WaitGroup
		var mu sync.Mutex
		recorded := 0
		for range 3 {
			wg.Go(func() {
				n, err := r.recorder.Record(ctx)
				mu.Lock()
				defer mu.Unlock()
				recorded += n
				if err != nil {
					t.Logf("a recorder stopped, and the next call goes on: %v", err)
				}
			})
		}
		wg.Wait()
		n, err := r.recorder.Record(ctx)
		if err != nil || recorded+n != lines {
			t.Errorf("%d and then %d lines were recorded, want %d in all; %v", recorded, n, lines, err)
		}
		r.mustCheck(ActivityCheckPoint{}, lines)
		r.noWarnings()
	})
}

func TestEngineStories(t *testing.T) {
	eachEngine(t, func(t *testing.T, r *record) {
		start := testActivity("import")
		start.ResultStatus = ActivityStarted
		first := r.write(start)[0]
		end := testActivity("import")
		end.PreviousActivityUID = first.UID
		second := r.write(end)[0]
		alone := r.write(testActivity("item.add"))[0]
		r.mustRecord(3)
		r.noWarnings()
		for _, uid := range []string{first.UID, second.UID} {
			story, err := GetActivityStory(ctx, r.d.NameId, uid)
			if err != nil || len(story) != 2 || story[0].UID != first.UID || story[1].UID != second.UID || story[1].PreviousActivityId != story[0].Id {
				t.Errorf("the story of %s: %+v, %v", uid, story, err)
			}
		}
		if story, err := GetActivityStory(ctx, r.d.NameId, alone.UID); err != nil || len(story) != 1 {
			t.Errorf("a line alone: %+v, %v", story, err)
		}
		if story, err := GetActivityStory(ctx, r.d.NameId, "nothing"); err != nil || len(story) != 0 {
			t.Errorf("an unknown uid: %+v, %v", story, err)
		}

		// Lines that cannot follow the line they name are recorded, with a note and a warning.
		var broken []Activity
		for _, previous := range []string{"nothing", alone.UID} {
			a := testActivity("import")
			a.PreviousActivityUID = previous
			broken = append(broken, a)
		}
		otherApp := testActivity("import")
		otherApp.AppNameId, otherApp.PreviousActivityUID = "office", r.write(start)[0].UID
		r.mustRecord(1)
		r.write(append(broken, otherApp)...)
		// The outbox refuses a second end, but the outbox can lose the first one.
		third := testActivity("import")
		third.PreviousActivityUID = "for a moment"
		r.write(third)
		r.exec(1, "DELETE FROM "+r.q.Table(tableOutbox)+" WHERE previous_activity_uid = :first", utils.JSON{"first": first.UID})
		r.exec(1, "UPDATE "+r.q.Table(tableOutbox)+" SET previous_activity_uid = :first WHERE previous_activity_uid = 'for a moment'", utils.JSON{"first": first.UID})
		r.mustRecord(4)
		same(t, "warnings", r.takeWarnings(), []string{WarningActivityStoryBroken, WarningActivityStoryBroken, WarningActivityStoryBroken, WarningActivityStoryBroken})
		var notes []string
		for _, l := range r.list(ActivityFilter{}) {
			if l.RecorderNote != "" {
				notes = append(notes, l.RecorderNote)
				if l.PreviousActivityId != 0 {
					t.Errorf("line %d has a note and follows the line %d", l.Id, l.PreviousActivityId)
				}
			}
		}
		for _, want := range []string{"is not in the log", "starts nothing", "is a line of the app", "already follows"} {
			if !slices.ContainsFunc(notes, func(n string) bool { return strings.Contains(n, want) }) {
				t.Errorf("no note says %q: %q", want, notes)
			}
		}
		r.mustCheck(ActivityCheckPoint{}, 8)
	})
}

// Lines that are lost before they were recorded leave a gap in the numbers.
func TestEngineLostLinesAreReported(t *testing.T) {
	eachEngine(t, func(t *testing.T, r *record) {
		for range 6 {
			r.write(testActivity("item.add"))
		}
		lose := func(n int64) {
			r.exec(1, "DELETE FROM "+r.q.Table(tableOutbox)+" WHERE sent_number = :n", utils.JSON{"n": n})
		}
		lose(1)
		lose(3)
		lose(4)
		lose(6)
		r.mustRecord(2)
		same(t, "warnings", r.takeWarnings(), []string{WarningActivityLinesMissing, WarningActivityLinesMissing, WarningActivityLinesMissing})
		r.mustRecord(0)
		r.noWarnings() // the line 6 is still missing, and the warning came already
		var got []string
		for _, l := range r.list(ActivityFilter{}) {
			got = append(got, fmt.Sprintf("%d %d %s %s", l.Id, l.SentNumber, l.ActorKind, l.ErrorMessage))
		}
		same(t, "lines", got, []string{
			"4 5 user ",
			"3 0 activity_recorder app \"shop\": the lines 3 to 4 are not in the outbox",
			"2 2 user ",
			"1 0 activity_recorder app \"shop\": the lines 1 to 1 are not in the outbox",
		})
		r.write(testActivity("item.add"))
		r.mustRecord(1)
		same(t, "warnings", r.takeWarnings(), []string{WarningActivityLinesMissing})
		r.mustCheck(ActivityCheckPoint{}, 6)

		// The newest lines are lost again, and then one more: each time there is one warning.
		for n := int64(8); n <= 9; n++ {
			r.write(testActivity("item.add"))
			lose(n)
			r.mustRecord(0)
			r.mustRecord(0)
			same(t, "warnings", r.takeWarnings(), []string{WarningActivityLinesMissing})
		}

		// An app that lost all its lines before the first one was recorded.
		office := testActivity("item.add")
		office.AppNameId = "office"
		r.write(office)
		r.exec(1, "DELETE FROM "+r.q.Table(tableOutbox)+" WHERE app_nameid = 'office'", nil)
		r.mustRecord(0)
		same(t, "warnings", r.takeWarnings(), []string{WarningActivityLinesMissing})
	})
}

func TestEngineRecorderWritesItsOwnLines(t *testing.T) {
	eachEngine(t, func(t *testing.T, r *record) {
		r.write(testActivity("item.add"))
		r.mustRecord(1)
		own := fullActivity(time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC))
		own.ActivityName, own.ResultStatus, own.ErrorMessage, own.ActorKind = "activity_record.check_seals", ActivityStarted, "", ""
		start, err := r.recorder.RecordOwnLine(ctx, own)
		if err != nil {
			t.Fatal(err)
		}
		r.write(testActivity("item.add"))
		r.mustRecord(1) // the numbers of the app go on as if the own line was not there
		end := own
		end.ResultStatus, end.PreviousActivityUID = ActivitySucceeded, start
		if _, err = r.recorder.RecordOwnLine(ctx, end); err != nil {
			t.Fatal(err)
		}
		r.noWarnings()
		var got []string
		for _, l := range r.list(ActivityFilter{}) {
			got = append(got, fmt.Sprintf("%d %d %d %s %s", l.Id, l.SentNumber, l.PreviousActivityId, l.ActorKind, l.ResultStatus))
		}
		same(t, "lines", got, []string{"4 0 2 activity_recorder SUCCEEDED", "3 2 0 user SUCCEEDED", "2 0 0 activity_recorder STARTED", "1 1 0 user SUCCEEDED"})
		r.mustCheck(ActivityCheckPoint{}, 4)

		// A start that has its end already: the line is kept, with a note and a warning.
		if _, err = r.recorder.RecordOwnLine(ctx, end); err != nil {
			t.Fatal(err)
		}
		same(t, "warnings", r.takeWarnings(), []string{WarningActivityStoryBroken})
		for what, change := range map[string]func(a *Activity){
			"a UID of the caller":   func(a *Activity) { a.UID = start },
			"another kind of actor": func(a *Activity) { a.ActorKind = "user" },
			"no activity name":      func(a *Activity) { a.ActivityName = "" },
		} {
			wrong := own
			change(&wrong)
			if uid, err := r.recorder.RecordOwnLine(ctx, wrong); err == nil || uid != "" || !strings.HasPrefix(err.Error(), "ACTIVITY_NOT_VALID") {
				t.Errorf("%s gives %q, %v", what, uid, err)
			}
		}
		r.mustCheck(ActivityCheckPoint{}, 5)
	})
}

func TestEngineSealsShowEachChange(t *testing.T) {
	eachEngine(t, func(t *testing.T, r *record) {
		for i := range 8 {
			a := fullActivity(time.Now())
			a.RecordName = fmt.Sprint("name ", i+1)
			r.write(a)
		}
		r.mustRecord(8)
		table := r.q.Table(tableLog)
		at8 := r.mustCheck(ActivityCheckPoint{}, 8)
		if _, err := CheckActivitySeals(ctx, r.d.NameId, r.keys, at8); err != nil {
			t.Error(err)
		}
		set := func(id int64, name string) {
			r.exec(1, "UPDATE "+table+" SET record_name = :name WHERE id = :id", utils.JSON{"name": name, "id": id})
		}
		set(5, "changed")
		r.checkFails(ActivityCheckPoint{}, "ACTIVITY_LOG_LINE_CHANGED: the seal of the line with id 5", 4)
		set(5, "name 5")
		r.mustCheck(ActivityCheckPoint{}, 8)

		// Two lines that change places.
		move := func(from, to int64) {
			r.exec(1, "UPDATE "+table+" SET id = :to_id WHERE id = :from_id", utils.JSON{"to_id": to, "from_id": from})
		}
		move(3, 100)
		move(4, 3)
		move(100, 4)
		r.checkFails(ActivityCheckPoint{}, "ACTIVITY_LOG_LINE_CHANGED", 2)
		move(4, 100)
		move(3, 4)
		move(100, 3)
		r.mustCheck(ActivityCheckPoint{}, 8)

		// Another key does not make the same seals.
		wrong := r.keys
		wrong.SecureMemoryKeys = map[int32]string{1: r.keys.SecureMemoryKeys[2]}
		if p, err := CheckActivitySeals(ctx, r.d.NameId, wrong, ActivityCheckPoint{}); err == nil || p.Id != 0 {
			t.Errorf("another key gives %v, %v", p, err)
		}

		r.exec(1, "DELETE FROM "+table+" WHERE id = 6", nil)
		r.checkFails(ActivityCheckPoint{}, "ACTIVITY_LOG_LINE_MISSING: the line with id 6", 5)
		// Without a check point nobody sees that the newest lines are gone.
		r.exec(2, "DELETE FROM "+table+" WHERE id > 5", nil)
		at5 := r.mustCheck(ActivityCheckPoint{}, 5)
		r.checkFails(at8, "ACTIVITY_LOG_LINE_MISSING: the newest line has id 5", 8)
		at5.Seal = strings.Repeat("0", 64)
		r.checkFails(at5, "ACTIVITY_LOG_LINE_CHANGED: the line with id 5 has another seal", 5)
	})
}

// The seal covers the values as the database keeps them. A change that a reader of the line would not see, such as a
// text after the JSON value, is a change too.
func TestEngineSealsShowEachStoredForm(t *testing.T) {
	eachEngine(t, func(t *testing.T, r *record) {
		a := testActivity("item.change")
		a.StartTime = time.Date(2026, 1, 2, 3, 4, 5, 678901000, time.UTC)
		a.ChangedFields = utils.JSON{"a": "real"}
		r.write(testActivity("item.add"), a, testActivity("item.add"))
		r.mustRecord(3)

		type change struct {
			what, column string
			from, to     any
		}
		const text = `{"a":"real"}`
		postgres := r.d.DatabaseType == base.DXDatabaseTypePostgreSQL
		mariadb := r.d.DatabaseType == base.DXDatabaseTypeMariaDB
		oracle := r.d.DatabaseType == base.DXDatabaseTypeOracle
		changes := []change{{"another value", "changed_fields", text, `{"a":"other"}`}}
		if !postgres { // JSONB keeps the value, and not the text
			changes = append(changes,
				change{"a key two times", "changed_fields", text, `{"a":"false","a":"real"}`},
				change{"a space", "changed_fields", text, `{"a": "real"}`})
		}
		if !postgres && !mariadb { // these two refuse a text that is no JSON
			changes = append(changes,
				change{"a text after the value", "changed_fields", text, text + ` more`},
				change{"a second value", "changed_fields", text, text + ` {"a":"other"}`},
				change{"no JSON", "changed_fields", text, `real`})
		}
		if !oracle { // it keeps an empty text as no value
			changes = append(changes, change{"an empty text", "organization_uid", nil, ""})
		}
		start := r.q.Time(a.StartTime)
		if mariadb {
			for _, s := range []string{"2026-01-02T03:04:05.678901001Z", "2026-01-02T03:04:05.678901Z", "2026-01-02T04:04:05.678901000+01:00", "yesterday"} {
				changes = append(changes, change{"the time " + s, "start_time", start, s})
			}
		}
		if r.d.DatabaseType == base.DXDatabaseTypeSQLServer {
			changes = append(changes, change{"100 nanoseconds more", "start_time", start, a.StartTime.Add(100 * time.Nanosecond)})
		}

		const want = "ACTIVITY_LOG_LINE_CHANGED: the seal of the line with id 2"
		archiver := &ActivityArchiver{LogDatabaseNameId: r.d.NameId, SealKeys: r.keys}
		for _, table := range []string{tableLog, tableArchive} {
			for _, c := range changes {
				set := func(v any) {
					t.Helper()
					r.exec(1, "UPDATE "+r.q.Table(table)+" SET "+c.column+" = :v WHERE id = 2", utils.JSON{"v": v})
				}
				set(c.to)
				if p, err := CheckActivitySeals(ctx, r.d.NameId, r.keys, ActivityCheckPoint{}); err == nil || !strings.HasPrefix(err.Error(), want) || p.Id != 1 {
					t.Errorf("%s, %s: the check reached id %d with %v, want 1 with %s", table, c.what, p.Id, err, want)
				}
				if table == tableLog {
					if n, err := archiver.Archive(ctx, time.Now().Add(time.Hour), 2); err == nil || !strings.Contains(err.Error(), want) {
						t.Fatalf("%s: Archive moved %d lines with %v", c.what, n, err)
					}
				}
				if c.to == "yesterday" {
					if _, err := ListActivities(ctx, r.d.NameId, ActivityFilter{WithArchive: true}); err == nil || !strings.Contains(err.Error(), "ACTIVITY_LOG_LINE_CHANGED: start_time of the line with id 2") {
						t.Errorf("%s: ListActivities gives %v", c.what, err)
					}
				}
				set(c.from)
				r.mustCheck(ActivityCheckPoint{}, 3)
			}
			if table == tableLog {
				if n, err := archiver.Archive(ctx, time.Now().Add(time.Hour), 2); err != nil || n != 2 {
					t.Fatalf("Archive gave %d, %v", n, err)
				}
			}
		}
	})
}

// A new key seals the new lines, and the old lines are checked with the old key.
func TestEngineNewSealKey(t *testing.T) {
	eachEngine(t, func(t *testing.T, r *record) {
		r.write(testActivity("item.add"))
		r.mustRecord(1)
		r.keys.CurrentVersion = 2
		r.recorder.SealKeys = r.keys
		r.write(testActivity("item.add"))
		r.mustRecord(1)
		r.mustCheck(ActivityCheckPoint{}, 2)
		if lines := r.list(ActivityFilter{}); lines[0].SealKeyVersion != 2 || lines[1].SealKeyVersion != 1 {
			t.Errorf("the key versions are %d and %d", lines[0].SealKeyVersion, lines[1].SealKeyVersion)
		}
		r.recorder.SealKeys.CurrentVersion = 3
		if n, err := r.recorder.Record(ctx); err == nil || n != 0 {
			t.Errorf("an unknown key gives %d, %v", n, err)
		}
	})
}

func TestEngineArchive(t *testing.T) {
	eachEngine(t, func(t *testing.T, r *record) {
		archiver := &ActivityArchiver{LogDatabaseNameId: r.d.NameId, SealKeys: r.keys}
		archive := func(before time.Time, most int, want int64) {
			t.Helper()
			if n, err := archiver.Archive(ctx, before, most); err != nil || n != want {
				t.Fatalf("Archive gave %d, %v, want %d", n, err, want)
			}
		}
		later := time.Now().Add(time.Hour)
		archive(later, 10, 0) // an empty log
		start := fullActivity(time.Now())
		start.ActivityName, start.ResultStatus = "import", ActivityStarted
		first := r.write(start)[0]
		for range 5 {
			r.write(fullActivity(time.Now()))
		}
		r.mustRecord(6)
		archive(time.Now().Add(-time.Hour), 10, 0)
		archive(later, 2, 2)
		at6 := r.mustCheck(ActivityCheckPoint{}, 6)
		archive(later, 100, 3) // the newest line stays
		if n := r.count(tableLog); n != 1 {
			t.Errorf("%d lines stay in the log, want 1", n)
		}
		r.mustCheck(ActivityCheckPoint{}, 6)

		// The recorder goes on after the archive, and a line can follow a line that is archived.
		end := testActivity("import")
		end.PreviousActivityUID = first.UID
		second := r.write(end)[0]
		r.mustRecord(1)
		r.noWarnings()
		r.mustCheck(at6, 7)
		story, err := GetActivityStory(ctx, r.d.NameId, second.UID)
		if err != nil || len(story) != 2 || story[0].UID != first.UID || story[0].Id != 1 {
			t.Errorf("a story over the archive: %+v, %v", story, err)
		}
		if story, err = GetActivityStory(ctx, r.d.NameId, first.UID); err != nil || len(story) != 2 {
			t.Errorf("the same story from its start: %+v, %v", story, err)
		}
		same(t, "ids of the log", ids(r.list(ActivityFilter{})), []int64{7, 6})
		same(t, "ids of both", ids(r.list(ActivityFilter{WithArchive: true})), []int64{7, 6, 5, 4, 3, 2, 1})
		same(t, "a page of both", ids(r.list(ActivityFilter{WithArchive: true, Limit: 3, BeforeId: 7})), []int64{6, 5, 4})

		// A line that was changed is not archived. The log keeps it, for the person who looks into it.
		r.write(testActivity("item.add"))
		r.mustRecord(1)
		r.exec(1, "UPDATE "+r.q.Table(tableLog)+" SET actor_kind = 'other' WHERE id = 7", nil)
		if n, err := archiver.Archive(ctx, later, 100); err == nil || n != 0 || !strings.Contains(err.Error(), "ACTIVITY_LOG_LINE_CHANGED") {
			t.Errorf("Archive with a changed line gave %d, %v", n, err)
		}
		if a, l := r.count(tableArchive), r.count(tableLog); a != 5 || l != 3 {
			t.Errorf("%d lines in the archive and %d in the log, want 5 and 3", a, l)
		}
		r.exec(1, "UPDATE "+r.q.Table(tableArchive)+" SET actor_kind = 'other' WHERE id = 2", nil)
		r.checkFails(ActivityCheckPoint{}, "ACTIVITY_LOG_LINE_CHANGED: the seal of the line with id 2", 1)
		if _, err = archiver.Archive(ctx, later, 0); err == nil {
			t.Error("maxLines 0 gives no error")
		}
	})
}

// Recording, archiving and checking at the same time.
func TestEngineArchiveWhileRecording(t *testing.T) {
	eachEngine(t, func(t *testing.T, r *record) {
		archiver := &ActivityArchiver{LogDatabaseNameId: r.d.NameId, SealKeys: r.keys}
		const lines = 40
		var wg sync.WaitGroup
		done := make(chan struct{})
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				if _, err := archiver.Archive(ctx, time.Now().Add(time.Hour), 7); err != nil {
					t.Errorf("Archive: %v", err)
				}
				if _, err := CheckActivitySeals(ctx, r.d.NameId, r.keys, ActivityCheckPoint{}); err != nil {
					t.Errorf("CheckActivitySeals: %v", err)
				}
			}
		})
		func() {
			defer wg.Wait()
			defer close(done)
			for range lines {
				r.write(testActivity("item.add"))
				if _, err := r.recorder.Record(ctx); err != nil {
					t.Errorf("Record: %v", err)
				}
			}
		}()
		r.mustCheck(ActivityCheckPoint{}, lines)
		if a, l := r.count(tableArchive), r.count(tableLog); a == 0 || a+l != lines {
			t.Errorf("%d lines in the archive and %d in the log, want %d in all", a, l, lines)
		}
		r.noWarnings()
	})
}

func TestEngineFilter(t *testing.T) {
	eachEngine(t, func(t *testing.T, r *record) {
		at := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
		one := fullActivity(at)
		two := testActivity("item.look")
		two.StartTime, two.AppNameId, two.ActorKind = at.Add(time.Hour), "office", "command"
		three := testActivity("item.look")
		three.StartTime, three.OrganizationUID = at.Add(2*time.Hour), "organization-2"
		r.write(one, three)
		r.mustRecord(2)
		r.write(two)
		r.mustRecord(1)
		for what, c := range map[string]struct {
			f    ActivityFilter
			want []int64
		}{
			"app":          {ActivityFilter{AppNameId: "shop"}, []int64{2, 1}},
			"name":         {ActivityFilter{ActivityName: "item.look"}, []int64{3, 2}},
			"status":       {ActivityFilter{ResultStatus: ActivityFailed}, []int64{1}},
			"actor":        {ActivityFilter{ActorKind: "command"}, []int64{3}},
			"user":         {ActivityFilter{UserUID: "user-7"}, []int64{1}},
			"organization": {ActivityFilter{OrganizationUID: "organization-2"}, []int64{2}},
			"record":       {ActivityFilter{RecordKind: "item", RecordUID: "item-1", RequestUID: "request-1"}, []int64{1}},
			"times":        {ActivityFilter{From: at.Add(time.Hour), To: at.Add(2 * time.Hour)}, []int64{3}},
			"nothing":      {ActivityFilter{RecordUID: "item-1", AppNameId: "office"}, nil},
			"page":         {ActivityFilter{Limit: 1, BeforeId: 3}, []int64{2}},
		} {
			same(t, what, ids(r.list(c.f)), c.want)
		}
		if _, err := ListActivities(ctx, r.d.NameId, ActivityFilter{Limit: 1001}); err == nil {
			t.Error("a Limit of 1001 gives no error")
		}
	})
}

func TestEngineCleanOutbox(t *testing.T) {
	eachEngine(t, func(t *testing.T, r *record) {
		clean := func(keep time.Duration, want int64) {
			t.Helper()
			if n, err := CleanOutbox(ctx, r.d.NameId, r.d.NameId, keep); err != nil || n != want {
				t.Fatalf("CleanOutbox gave %d, %v, want %d", n, err, want)
			}
		}
		for range 4 {
			r.write(testActivity("item.add"))
		}
		clean(0, 0) // nothing is recorded yet
		r.mustRecord(4)
		r.write(testActivity("item.add"))
		clean(OutboxKeepTime, 0)
		time.Sleep(20 * time.Millisecond) // the clock must pass recorded_at
		clean(0, 3)
		clean(0, 0)
		r.mustRecord(1)
		same(t, "numbers", numbers(r.write(testActivity("item.add"))), []int64{6})
		r.mustRecord(1)
		r.noWarnings()
		if _, err := CleanOutbox(ctx, r.d.NameId, r.d.NameId, -1); err == nil {
			t.Error("a negative time gives no error")
		}
	})
}

// The app, a second recorder and a second CleanOutbox work between each two statements of a call. Nothing is wrong then,
// so no call may say that a line is missing or that the outbox came from a backup.
func TestEngineOthersWorkBetweenTheStatements(t *testing.T) {
	eachEngine(t, func(t *testing.T, r *record) {
		second := &ActivityRecorder{OutboxDatabaseNameId: r.d.NameId, LogDatabaseNameId: r.d.NameId, SealKeys: r.keys, Alarm: r.recorder.Alarm}
		written := int64(0)
		between := func() {
			r.write(testActivity("item.add"))
			written++
			if _, err := second.Record(ctx); err != nil {
				t.Errorf("the second recorder: %v", err)
			}
			if _, err := CleanOutbox(ctx, r.d.NameId, r.d.NameId, 0); err != nil {
				t.Errorf("the second CleanOutbox: %v", err)
			}
		}
		between()
		for range 3 {
			if _, err := cleanOutboxOfApp(ctx, r.q.Before(between), r.q.Before(between), "shop", r.q.Time(time.Now())); err != nil {
				t.Errorf("cleanOutboxOfApp: %v", err)
			}
			if _, err := r.recorder.recordApp(ctx, r.q.Before(between), r.d, "shop"); err != nil {
				t.Errorf("recordApp: %v", err)
			}
		}
		r.noWarnings()
		r.mustCheck(ActivityCheckPoint{}, written)
	})
}

// An outbox from a backup gives numbers again that the log has. The recorder stops until the numbers are repaired.
func TestEngineRestoreOutboxNumbers(t *testing.T) {
	eachEngine(t, func(t *testing.T, r *record) {
		restore := func(want int64) {
			t.Helper()
			if by, err := RestoreOutboxNumbers(ctx, r.d.NameId, r.d.NameId, "shop"); err != nil || by != want {
				t.Fatalf("RestoreOutboxNumbers gave %d, %v, want %d", by, err, want)
			}
		}
		// backTo makes the outbox as it was after the line n.
		backTo := func(n int64) {
			t.Helper()
			if _, err := r.q.Exec(ctx, "DELETE FROM "+r.q.Table(tableOutbox)+" WHERE sent_number > :n", utils.JSON{"n": n}); err != nil {
				t.Fatal(err)
			}
			r.exec(1, "UPDATE "+r.q.Table(tableOutboxCounter)+" SET last_number = :n", utils.JSON{"n": n})
		}
		stops := func() {
			t.Helper()
			if n, err := r.recorder.Record(ctx); err == nil || n != 0 || !strings.Contains(err.Error(), "ACTIVITY_OUTBOX_NUMBERS_REUSED") {
				t.Fatalf("Record gave %d, %v", n, err)
			}
			same(t, "warnings", r.takeWarnings(), []string{WarningActivityOutboxNumbersReused})
			if _, err := CleanOutbox(ctx, r.d.NameId, r.d.NameId, 0); err == nil {
				t.Error("CleanOutbox gives no error")
			}
		}
		restore(0) // nothing is there
		for range 5 {
			r.write(testActivity("item.add"))
		}
		r.mustRecord(5)
		restore(0)

		backTo(3)
		stops() // the counter is behind
		if _, err := r.recorder.Record(ctx); err == nil {
			t.Error("a second Record gives no error")
		}
		r.noWarnings() // the warning came already
		restore(2)
		restore(0)
		same(t, "numbers", numbers(r.write(testActivity("item.add"))), []int64{6})
		r.mustRecord(1)
		r.noWarnings()

		// The app wrote so many lines after the backup that the counter is not behind.
		backTo(3)
		var uids []string
		for range 5 {
			uids = append(uids, r.write(testActivity("item.new"))[0].UID) // 4 to 8, and the log has 6
		}
		stops()
		restore(3)
		restore(0)
		r.mustRecord(5)
		r.noWarnings()
		lines := r.list(ActivityFilter{ActivityName: "item.new"})
		for i, l := range lines {
			if want := int64(11 - i); l.SentNumber != want || l.UID != uids[4-i] {
				t.Errorf("line %d has the number %d and the uid %s, want %d and %s", l.Id, l.SentNumber, l.UID, want, uids[4-i])
			}
		}
		same(t, "numbers", numbers(r.write(testActivity("item.add"))), []int64{12})
		r.mustRecord(1)
		r.mustCheck(ActivityCheckPoint{}, 12)

		// An outbox that is empty, and has no counter.
		r.exec(r.count(tableOutbox), "DELETE FROM "+r.q.Table(tableOutbox), nil)
		r.exec(1, "DELETE FROM "+r.q.Table(tableOutboxCounter), nil)
		restore(12)
		same(t, "numbers", numbers(r.write(testActivity("item.add"))), []int64{13})
		r.mustRecord(1)
		r.noWarnings()
	})
}

// DoError stores each error in the table of SchemaSetErrorLog, however long its texts are.
func TestEngineDoError(t *testing.T) {
	saved := ModuleAuditLog
	savedHandler := log.OnError
	t.Cleanup(func() { ModuleAuditLog = saved; errorLogReady.Store(false); log.OnError = savedHandler })
	eachEngine(t, func(t *testing.T, r *record) {
		var failures []string
		log.OnError = func(_ *log.DXLog, errPrev error, level log.DXLogLevel, _, text, _ string) error {
			if level > log.DXLogLevelWarn {
				return nil
			}
			failures = append(failures, fmt.Sprint(text, ": ", errPrev))
			return nil
		}
		ModuleAuditLog.InitWithSchema(r.d.NameId, r.d.NameId)
		// The driver gives the values in another order each time.
		for i := range 20 {
			caller := log.NewLog(nil, ctx, "test")
			caller.RequestURL = "/v1/item?" + strings.Repeat("q", 3000)
			before := time.Now()
			if err := ModuleAuditLog.DoError(&caller, errors.New("cause"), log.DXLogLevelError, strings.Repeat("l", 2000), strings.Repeat("é", 16000), strings.Repeat("s", 40000)); err != nil {
				t.Fatalf("call %d: %v; %v", i, err, failures)
			}
			if caller.LastErrorLogId == 0 || caller.LastErrorLogUid == "" {
				t.Errorf("call %d: the caller gets the id %d and the uid %q", i, caller.LastErrorLogId, caller.LastErrorLogUid)
			}
			_, row, err := ModuleAuditLog.ErrorLog.SelectOne(ctx, &log.Log, nil, utils.JSON{"uid": caller.LastErrorLogUid}, nil, nil)
			if err != nil || row == nil {
				t.Fatalf("the row of the call %d: %v, %v", i, row, err)
			}
			at, err := enginesql.ParseTime(row["at"])
			if err != nil || at.Before(before.Add(-time.Second)) || at.After(time.Now().Add(time.Second)) {
				t.Errorf("at is %v, %v", row["at"], err)
			}
			created, err := enginesql.ParseTime(row["created_at"])
			if err != nil || created.Before(before.Add(-time.Minute)) || created.After(time.Now().Add(time.Minute)) {
				t.Errorf("created_at is %v, %v; now is %v", row["created_at"], err, time.Now())
			}
			for name, want := range map[string]int{"message": 15990, "stack": 32000, "location": 1024, "url": 2048} {
				if s := fmt.Sprintf("%s", row[name]); len(s) < want {
					t.Errorf("%s has %d bytes, want %d or more", name, len(s), want)
				}
			}
		}
		if err := ModuleAuditLog.DoError(nil, nil, log.DXLogLevelWarn, "", "short", ""); err != nil {
			t.Fatalf("empty texts: %v; %v", err, failures)
		}
		if n := r.count("audit_log.error_log"); n != 21 {
			t.Errorf("%d rows in error_log, want 21", n)
		}
		if len(failures) > 0 {
			t.Errorf("logged: %v", failures)
		}
	})
}

// Init is for a service with its own table: it inserts a row at the start of a call and updates it at the end.
func TestEngineOwnTableOfAService(t *testing.T) {
	enginetest.Each(t, []string{"AUDIT_LOG"}, func(t *testing.T, d *databases.DXDatabase) {
		dt := d.DatabaseType
		columns := slices.DeleteFunc(slices.Clone(outboxModelColumns), func(c enginetest.Column) bool {
			return slices.Contains([]string{"app_nameid", "sent_number", "previous_activity_uid", "actor_kind", "ip_address_web_app", "organization_uid", "record_kind", "record_uid", "record_name", "changed_fields", "request_uid"}, c.Name)
		})
		ddl, err := enginetest.Table(tableLog, columns).CreateDDL(dt)
		if err != nil {
			t.Fatal(err)
		}
		statements := append(enginetest.SchemaStatement(dt, "audit_log"), enginesql.Statements(ddl)...)
		enginetest.Run(t, d, append(statements, viewStatement(dt, "audit_log.v_user_activity_log", tableLog, columns))...)

		var al DxmAudit
		al.Init(d.NameId)
		start := enginesql.OnDatabase(d).Time(time.Now())
		_, back, err := al.UserActivityLog.Insert(ctx, &log.Log, utils.JSON{"activity_name": "import", "activity_result_status": "STARTED", "start_time": start, "api_title": "Import", "method": "POST"}, []string{"id"})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err = al.UserActivityLog.Update(ctx, &log.Log, utils.JSON{"activity_result_status": "SUCCEEDED", "end_time": start, "status_code": 200}, utils.JSON{"id": back["id"]}, nil); err != nil {
			t.Fatal(err)
		}
		_, row, err := al.UserActivityLog.SelectOne(ctx, &log.Log, nil, utils.JSON{"id": back["id"]}, nil, nil)
		if err != nil || row["activity_result_status"] != "SUCCEEDED" || row["method"] != "POST" {
			t.Errorf("the row is %v, %v", row, err)
		}
	})
}

// A database that nobody configured gives an error that names it.
func TestDatabaseThatIsNotThere(t *testing.T) {
	const name = "audit-log-test-nowhere"
	r := &ActivityRecorder{OutboxDatabaseNameId: name, LogDatabaseNameId: name, SealKeys: testSealKeys(t)}
	_, err1 := r.Record(ctx)
	_, err2 := (&ActivityArchiver{LogDatabaseNameId: name}).Archive(ctx, time.Now(), 1)
	_, err3 := CheckActivitySeals(ctx, name, r.SealKeys, ActivityCheckPoint{})
	_, err4 := ListActivities(ctx, name, ActivityFilter{})
	for i, err := range []error{err1, err2, err3, err4} {
		if err == nil || !strings.Contains(err.Error(), "DATABASE_NOT_FOUND") || !strings.Contains(err.Error(), name) {
			t.Errorf("call %d gives %v", i+1, err)
		}
	}
	if _, err := SchemaStatements(base.UnknownDatabaseType, SchemaSetErrorLog); err == nil {
		t.Error("an unknown engine gives no error")
	}
}
