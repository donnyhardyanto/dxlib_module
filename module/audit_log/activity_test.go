package audit_log

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/secure_memory"
	"github.com/donnyhardyanto/dxlib/types"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/enginesql"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/enginesql/enginetest"
)

// These tests need no database.

var activityModelColumns = []enginetest.Column{
	{Name: "activity_name", Type: types.DataTypeString100, Flags: "nn"},
	{Name: "activity_result_status", Type: types.DataTypeString20, Flags: "nn"},
	{Name: "error_message", Type: types.DataTypeString32768},
	{Name: "start_time", Type: types.DataTypeISO8601, Flags: "nn"},
	{Name: "end_time", Type: types.DataTypeISO8601},
	{Name: "actor_kind", Type: types.DataTypeString30, Flags: "nn"},
	{Name: "user_id", Type: types.DataTypeString255},
	{Name: "user_uid", Type: types.DataTypeString255},
	{Name: "user_loginid", Type: types.DataTypeString255},
	{Name: "user_fullname", Type: types.DataTypeString255},
	{Name: "api_url", Type: types.DataTypeString1024},
	{Name: "api_title", Type: types.DataTypeString255},
	{Name: "method", Type: types.DataTypeString20},
	{Name: "status_code", Type: types.DataTypeInt32},
	{Name: "request_uid", Type: types.DataTypeString255},
	{Name: "ip_address", Type: types.DataTypeString50},
	{Name: "ip_address_web_app", Type: types.DataTypeString50},
	{Name: "organization_uid", Type: types.DataTypeString255},
	{Name: "record_kind", Type: types.DataTypeString100},
	{Name: "record_uid", Type: types.DataTypeString255},
	{Name: "record_name", Type: types.DataTypeString255},
	{Name: "changed_fields", Type: types.DataTypeJSON},
}

var outboxModelColumns = slices.Concat([]enginetest.Column{
	{Name: "id", Type: types.DataTypeBigSerial, Flags: "pk"},
	{Name: "uid", Type: enginetest.UID, Flags: "d nn u"},
	{Name: "app_nameid", Type: types.DataTypeString100, Flags: "nn"},
	{Name: "sent_number", Type: types.DataTypeInt64, Flags: "nn"},
	{Name: "previous_activity_uid", Type: types.DataTypeString255, Flags: "u"},
}, activityModelColumns, []enginetest.Column{
	{Name: "created_at", Type: enginetest.Now, Flags: "d nn"},
})

var logModelColumns = slices.Concat([]enginetest.Column{
	{Name: "id", Type: types.DataTypeInt64, Flags: "pk"},
	{Name: "uid", Type: types.DataTypeString255, Flags: "nn u"},
	{Name: "app_nameid", Type: types.DataTypeString100, Flags: "nn"},
	{Name: "sent_number", Type: types.DataTypeInt64},
	{Name: "previous_activity_id", Type: types.DataTypeInt64, Flags: "u"},
	{Name: "recorder_note", Type: types.DataTypeString1024},
}, activityModelColumns, []enginetest.Column{
	{Name: "created_at", Type: types.DataTypeISO8601, Flags: "nn"},
	{Name: "recorded_at", Type: types.DataTypeISO8601, Flags: "nn"},
	{Name: "seal_key_version", Type: types.DataTypeInt32, Flags: "nn"},
	{Name: "activity_seal", Type: types.DataTypeString100, Flags: "nn"},
})

var errorLogModelColumns = []enginetest.Column{
	{Name: "id", Type: types.DataTypeBigSerial, Flags: "pk"},
	{Name: "uid", Type: enginetest.UID, Flags: "d nn u"},
	{Name: "at", Type: types.DataTypeISO8601, Flags: "nn"},
	{Name: "prefix", Type: types.DataTypeString255, Flags: "nn"},
	{Name: "log_level", Type: types.DataTypeString20, Flags: "nn"},
	{Name: "location", Type: types.DataTypeString1024, Flags: "nn"},
	{Name: "url", Type: types.DataTypeString2048},
	{Name: "message", Type: types.DataTypeString32768, Flags: "nn"},
	{Name: "stack", Type: types.DataTypeString32768},
	{Name: "created_at", Type: enginetest.Now, Flags: "d nn"},
}

func viewStatement(dt base.DXDatabaseType, view, table string, columns []enginetest.Column) string {
	names := make([]string, 0, len(columns))
	for _, c := range columns {
		names = append(names, enginetest.Quote(dt, c.Name))
	}
	return "CREATE VIEW " + enginetest.QuoteTable(dt, view) + " AS SELECT " + strings.Join(names, ", ") + " FROM " + enginetest.QuoteTable(dt, table)
}

var allStatuses = []string{"STARTED", "SUCCEEDED", "REFUSED", "FAILED", "CANCELLED", "EXPIRED"}

// The SQL files must have the tables that dxlib's models give for the columns above.
func TestSchemaStatementsAreTheModels(t *testing.T) {
	for _, e := range enginetest.Engines {
		dt := e.Type
		statements := func(set SchemaSet) []string {
			s, err := SchemaStatements(dt, set)
			if err != nil {
				t.Fatal(err)
			}
			return s
		}
		t.Run(e.Name, func(t *testing.T) {
			schema := enginetest.SchemaStatement(dt, "audit_log")

			enginetest.CheckStatements(t, dt, statements(SchemaSetErrorLog), []enginetest.Model{enginetest.Table("audit_log.error_log", errorLogModelColumns)},
				append(schema, viewStatement(dt, "audit_log.v_error_log", "audit_log.error_log", errorLogModelColumns))...)

			outbox := enginetest.Table(tableOutbox, outboxModelColumns)
			enginetest.CheckStatements(t, dt, statements(SchemaSetActivityOutbox), []enginetest.Model{
				outbox,
				enginetest.Index(outbox, "user_activity_log_outbox_sent_number_uidx", true, "app_nameid", "sent_number"),
				enginetest.Table(tableOutboxCounter, []enginetest.Column{
					{Name: "id", Type: types.DataTypeBigSerial, Flags: "pk"},
					{Name: "app_nameid", Type: types.DataTypeString100, Flags: "nn u"},
					{Name: "last_number", Type: types.DataTypeInt64, Flags: "nn"},
				}),
			}, append(schema, enginetest.CheckStatement(dt, tableOutbox, "activity_result_status", allStatuses...))...)

			var wanted []enginetest.Model
			others := append(schema, viewStatement(dt, "audit_log.v_user_activity_log", tableLog, logModelColumns))
			for _, name := range []string{tableLog, tableArchive} {
				_, short, _ := strings.Cut(name, ".")
				table := enginetest.Table(name, logModelColumns)
				wanted = append(wanted, table)
				for _, c := range []string{"organization_uid", "user_uid", "record_uid"} {
					wanted = append(wanted, enginetest.Index(table, short+"_"+c+"_idx", false, c, "id"))
				}
				others = append(others, enginetest.CheckStatement(dt, name, "activity_result_status", allStatuses...))
				// More than one line can have no sent_number: the lines of the recorder.
				number := enginetest.Index(table, short+"_sent_number_uidx", true, "app_nameid", "sent_number")
				switch dt {
				case base.DXDatabaseTypeSQLServer:
					wanted = append(wanted, number.SetWhere("[sent_number] IS NOT NULL"))
				case base.DXDatabaseTypeOracle:
					others = append(others, `CREATE UNIQUE INDEX "`+strings.ToUpper(short)+`_SENT_NUMBER_UIDX" ON `+enginetest.QuoteTable(dt, name)+
						` (CASE WHEN "SENT_NUMBER" IS NOT NULL THEN "APP_NAMEID" END, "SENT_NUMBER")`)
				default:
					wanted = append(wanted, number)
				}
			}
			enginetest.CheckStatements(t, dt, statements(SchemaSetActivityLog), wanted, others...)
		})
	}
	if _, err := SchemaStatements(base.DXDatabaseTypePostgreSQL, "../general"); err == nil || !strings.Contains(err.Error(), "SCHEMA_SET_UNKNOWN") {
		t.Errorf("an unknown set gives the error %v", err)
	}
}

// The code must know each column of the tables with its length, and the seal must cover each column but itself.
func TestActivityColumnsAreTheModels(t *testing.T) {
	for name, c := range map[string]struct {
		code  []activityColumn
		model []enginetest.Column
		skip  string
	}{
		"outbox": {outboxColumns, outboxModelColumns, "id"},
		"log":    {logColumns, logModelColumns, ""},
		"sealed": {sealedColumns, logModelColumns, sealColumn},
	} {
		var left []string
		for _, a := range c.code {
			left = append(left, a.name)
		}
		for _, m := range c.model {
			if m.Name == c.skip {
				continue
			}
			i := slices.IndexFunc(c.code, func(a activityColumn) bool { return a.name == m.Name })
			if i < 0 {
				t.Errorf("%s: the code does not know the column %s", name, m.Name)
				continue
			}
			left = slices.DeleteFunc(left, func(n string) bool { return n == m.Name })
			a, sql := c.code[i], m.Type.TypeByDatabaseType[base.DXDatabaseTypePostgreSQL]
			if required := strings.Contains(m.Flags, "nn") || m.Flags == "pk"; a.required != required && a.name != "sent_number" {
				t.Errorf("%s.%s: required is %t, want %t", name, a.name, a.required, required)
			}
			kind := map[string]columnKind{"BIGINT": columnInteger, "INT": columnInteger, "TIMESTAMP WITH TIME ZONE": columnTime, "JSONB": columnJSON}[sql]
			if a.kind != kind {
				t.Errorf("%s.%s: kind %d, want %d for %s", name, a.name, a.kind, kind, sql)
			}
			if kind == columnText && a.name != "error_message" && fmt.Sprintf("VARCHAR(%d)", a.maxLength) != sql {
				t.Errorf("%s.%s: maxLength %d, and the column is %s", name, a.name, a.maxLength, sql)
			}
		}
		if len(left) > 0 {
			t.Errorf("%s: the table has no column %v", name, left)
		}
	}
}

func testActivity(name string) Activity {
	return Activity{AppNameId: "shop", ActivityName: name, ResultStatus: ActivitySucceeded, StartTime: time.Now(), ActorKind: "user"}
}

func TestActivityRowRefusesWhatCannotBeStored(t *testing.T) {
	change := func(f func(a *Activity)) Activity { a := testActivity("item.add"); f(&a); return a }
	for want, a := range map[string]Activity{
		"no value for app_nameid":              change(func(a *Activity) { a.AppNameId = "" }),
		"no value for start_time, actor_kind":  change(func(a *Activity) { a.StartTime, a.ActorKind = time.Time{}, "" }),
		`ResultStatus "DONE" is not known`:     change(func(a *Activity) { a.ResultStatus = "DONE" }),
		"cannot follow the line":               change(func(a *Activity) { a.ResultStatus, a.PreviousActivityUID = ActivityStarted, "x" }),
		"activity_name has 101 characters":     change(func(a *Activity) { a.ActivityName = strings.Repeat("é", 101) }),
		"ip_address_web_app has 51 characters": change(func(a *Activity) { a.IPAddressWebApp = strings.Repeat("1", 51) }),
		"changed_fields has 32008 bytes":       change(func(a *Activity) { a.ChangedFields = utils.JSON{"a": strings.Repeat("b", 32000)} }),
		"ChangedFields cannot be written":      change(func(a *Activity) { a.ChangedFields = utils.JSON{"a": func() {}} }),
	} {
		if _, err := a.row(base.DXDatabaseTypePostgreSQL, time.Now()); err == nil || !strings.HasPrefix(err.Error(), "ACTIVITY_NOT_VALID") || !strings.Contains(err.Error(), want) {
			t.Errorf("want an error with %q, got %v", want, err)
		}
	}
	// SQL Server and Oracle count bytes.
	long := change(func(a *Activity) { a.ActivityName = strings.Repeat("é", 100) })
	if _, err := long.row(base.DXDatabaseTypeMariaDB, time.Now()); err != nil {
		t.Errorf("100 characters on MariaDB: %v", err)
	}
	if _, err := long.row(base.DXDatabaseTypeOracle, time.Now()); err == nil || !strings.Contains(err.Error(), "200 bytes") {
		t.Errorf("200 bytes on Oracle: %v", err)
	}
}

func TestFitText(t *testing.T) {
	c := activityColumn{name: "user_fullname", maxLength: 10, cut: true}
	for _, x := range []struct {
		dt         base.DXDatabaseType
		text, want string
	}{
		{base.DXDatabaseTypePostgreSQL, "éééééééééé", "éééééééééé"},
		{base.DXDatabaseTypePostgreSQL, "ééééééééééé", "ééééééé..."},
		{base.DXDatabaseTypeSQLServer, "ééééé", "ééééé"},
		{base.DXDatabaseTypeSQLServer, "éééééé", "ééé..."},
		{base.DXDatabaseTypeOracle, "a\xffb", "a\uFFFDb"},
	} {
		if got, err := fitText(x.dt, c, x.text); err != nil || got != x.want {
			t.Errorf("fitText(%v, %q) = %q, %v, want %q", x.dt, x.text, got, err, x.want)
		}
	}
	message := activityColumn{name: "error_message", maxLength: errorLogMessageMaxBytes, inBytes: true, cut: true}
	got, err := fitText(base.DXDatabaseTypePostgreSQL, message, strings.Repeat("é", 16000))
	if err != nil || len(got) > errorLogMessageMaxBytes || !utf8.ValidString(got) || !strings.HasSuffix(got, "é...") {
		t.Errorf("16000 characters of two bytes became %d bytes, %v", len(got), err)
	}
}

func TestCanonicalJSON(t *testing.T) {
	got, err := canonicalJSON("{ \"b\": 1.50, \"a\": {\"y\":[true, null], \"x\":12345678901234567890}, \"c\": \"<\\u0000>\" }")
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"a":{"x":12345678901234567890,"y":[true,null]},"b":1.50,"c":"<` + storableText("\x00") + `>"}`; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	again, err := canonicalJSON(got)
	if err != nil || again != got {
		t.Errorf("a second time gives %s, %v", again, err)
	}
	for _, wrong := range []string{"{", `{"a":1} more`, `{"a":1} {"a":2}`, `{"a":1}}`} {
		if got, err = canonicalJSON(wrong); err == nil {
			t.Errorf("%s gives %s and no error", wrong, got)
		}
	}
}

// A row of the log is read as the database keeps it.
func TestReadLogRow(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 678901000, time.UTC)
	const postgres, mariadb, sqlserver, oracle = base.DXDatabaseTypePostgreSQL, base.DXDatabaseTypeMariaDB, base.DXDatabaseTypeSQLServer, base.DXDatabaseTypeOracle
	for _, c := range []struct {
		databaseType base.DXDatabaseType
		column       string
		stored, want any
	}{
		{postgres, "changed_fields", []byte(`{"b": 1, "a": 2}`), `{"a":2,"b":1}`},
		{mariadb, "changed_fields", []byte(`{"b": 1, "a": 2}`), `{"b": 1, "a": 2}`},
		{sqlserver, "changed_fields", `{"a":1} more`, `{"a":1} more`},
		{oracle, "changed_fields", `no JSON`, `no JSON`},
		{postgres, "user_uid", "", ""},
		{oracle, "user_uid", "", nil},
		{mariadb, "user_uid", nil, nil},
		{mariadb, "status_code", []byte("409"), int64(409)},
		{postgres, "start_time", at.In(time.FixedZone("", 7*3600)), at},
		{sqlserver, "start_time", at.Add(100), otherForm(fmt.Sprint(at.Add(100)))},
		{mariadb, "start_time", "2026-01-02T03:04:05.678901000Z", at},
		{mariadb, "start_time", []byte("2026-01-02T03:04:05.678901Z"), otherForm("2026-01-02T03:04:05.678901Z")},
		{mariadb, "start_time", "yesterday", otherForm("yesterday")},
		{mariadb, "end_time", "", otherForm("")},
	} {
		row, err := readLogRow(c.databaseType, utils.JSON{c.column: c.stored})
		if err != nil || row[c.column] != c.want {
			t.Errorf("%v, %s: %v is read as %#v, %v; want %#v", c.databaseType, c.column, c.stored, row[c.column], err, c.want)
		}
	}
}

func testSealKeys(t *testing.T) ActivitySealKeys {
	t.Helper()
	keys := ActivitySealKeys{CurrentVersion: 1, SecureMemoryKeys: map[int32]string{1: t.Name() + "-1", 2: t.Name() + "-2"}}
	for version, name := range keys.SecureMemoryKeys {
		if err := secure_memory.Manager.Store(name, []byte(strings.Repeat(string(rune('a'+version)), sealKeyMinBytes))); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { secure_memory.Manager.Delete(name) })
	}
	return keys
}

// Each column changes the seal, also when a value only moves to the next column.
func TestSealCoversEachColumn(t *testing.T) {
	keys := testSealKeys(t)
	at := time.Date(2026, 1, 2, 3, 4, 5, 678901000, time.UTC)
	row := activityRow{}
	for i, c := range sealedColumns {
		switch c.kind {
		case columnInteger:
			row[c.name] = int64(i + 1)
		case columnTime:
			row[c.name] = at.Add(time.Duration(i) * time.Second)
		default:
			row[c.name] = "text " + c.name
		}
	}
	row["seal_key_version"] = int64(1)
	seal := func(previous string, r activityRow) string {
		s, err := keys.seal(previous, r)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	base := seal("before", row)
	if len(base) != 64 || base != seal("before", row) {
		t.Fatalf("the seal %q is not 64 characters, or not the same twice", base)
	}
	seen := map[string]string{base: "the line itself"}
	add := func(what, s string) {
		if other, ok := seen[s]; ok {
			t.Errorf("%s gives the same seal as %s", what, other)
		}
		seen[s] = what
	}
	add("another seal before", seal("other", row))
	changed := func(f func(r activityRow)) activityRow {
		r := activityRow{}
		for k, v := range row {
			r[k] = v
		}
		f(r)
		return r
	}
	for _, c := range sealedColumns {
		if c.name == "seal_key_version" {
			add("another key", seal("before", changed(func(r activityRow) { r[c.name] = int64(2) })))
			continue
		}
		add("no "+c.name, seal("before", changed(func(r activityRow) { delete(r, c.name) })))
		add("another "+c.name, seal("before", changed(func(r activityRow) {
			switch v := r[c.name].(type) {
			case int64:
				r[c.name] = v + 1000
			case time.Time:
				r[c.name] = v.Add(time.Microsecond)
			case string:
				r[c.name] = v + "x"
			}
		})))
	}
	add("a time in another form", seal("before", changed(func(r activityRow) { r["start_time"] = otherForm(sealText(r["start_time"])) })))
	add("user_id moved to user_uid", seal("before", changed(func(r activityRow) { r["user_uid"] = r["user_id"]; delete(r, "user_id") })))
}

func TestSealKeysNotReady(t *testing.T) {
	keys := testSealKeys(t)
	if err := secure_memory.Manager.Store(t.Name()+"-short", []byte("short")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { secure_memory.Manager.Delete(t.Name() + "-short") })
	keys.SecureMemoryKeys[3], keys.SecureMemoryKeys[4] = t.Name()+"-short", t.Name()+"-nothing"
	for version, want := range map[int32]string{0: "ACTIVITY_SEAL_KEY_UNKNOWN", 9: "ACTIVITY_SEAL_KEY_UNKNOWN", 3: "ACTIVITY_SEAL_KEY_TOO_SHORT", 4: "ACTIVITY_SEAL_KEY_NOT_READ"} {
		if _, err := keys.key(version); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("version %d: %v, want %s", version, err, want)
		}
	}
}

func TestFitErrorLogValues(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 678901234, time.FixedZone("", 7*3600))
	in := utils.JSON{"at": at, "prefix": strings.Repeat("p", 300), "log_level": "ERROR", "location": "", "url": "",
		"message": "m", "stack": strings.Repeat("é", 32000)}
	got := fitErrorLogValues(base.DXDatabaseTypeMariaDB, in)
	if got["at"] != "2026-01-01T20:04:05.678901000Z" {
		t.Errorf("at is %v", got["at"])
	}
	if s, _ := got["prefix"].(string); len(s) != 255 {
		t.Errorf("prefix has %d characters", len(s))
	}
	if s, _ := got["stack"].(string); len(s) > 32000 || !strings.HasSuffix(s, "...") {
		t.Errorf("stack has %d bytes", len(s))
	}
	if _, has := got["url"]; has || got["location"] != "-" {
		t.Errorf("an empty url gives %v, an empty location %v", got["url"], got["location"])
	}
	if v, ok := fitErrorLogValues(base.DXDatabaseTypeOracle, in)["at"].(time.Time); !ok || !v.Equal(at.Truncate(time.Microsecond)) {
		t.Errorf("at on Oracle is %v", v)
	}
}

func TestStatementsHaveNoEndSign(t *testing.T) {
	got := enginesql.Statements("CREATE A (\n  x\n);\r\nCREATE B;\n\n")
	if !slices.Equal(got, []string{"CREATE A (\n  x\n)", "CREATE B"}) {
		t.Errorf("%q", got)
	}
}
