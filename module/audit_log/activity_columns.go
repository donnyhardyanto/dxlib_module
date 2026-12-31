package audit_log

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/donnyhardyanto/dxlib/base"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib_module/v2/module/internal/enginesql"
)

// The tables of the activity record.
const (
	tableOutbox        = "audit_log.user_activity_log_outbox"
	tableOutboxCounter = "audit_log.user_activity_log_outbox_counter"
	tableLog           = "audit_log.user_activity_log"
	tableArchive       = "audit_log.user_activity_log_archive"
)

type columnKind int

const (
	columnText columnKind = iota
	columnInteger
	columnTime
	columnJSON
)

// activityColumn is one column of the outbox, the log or the archive.
type activityColumn struct {
	name string
	kind columnKind
	// maxLength is the longest text the column takes: characters on PostgreSQL and MariaDB, bytes on SQL Server and
	// Oracle. For error_message and changed_fields it is a number of bytes on every engine.
	maxLength int
	inBytes   bool
	// cut says that a text that is too long is cut. A text without it is refused, because a cut value would name
	// something else.
	cut      bool
	required bool
}

// Most bytes of the JSON text of changed_fields. Every engine takes a text of this size as a normal value.
const changedFieldsMaxBytes = 32000

// carriedColumns are the columns that the recorder copies from the outbox to the log without a change.
var carriedColumns = []activityColumn{
	{name: "uid", maxLength: 255, required: true},
	{name: "app_nameid", maxLength: 100, required: true},
	{name: "sent_number", kind: columnInteger},
	{name: "activity_name", maxLength: 100, required: true},
	{name: "activity_result_status", maxLength: 20, required: true},
	{name: "error_message", maxLength: errorLogMessageMaxBytes, inBytes: true, cut: true},
	{name: "start_time", kind: columnTime, required: true},
	{name: "end_time", kind: columnTime},
	{name: "actor_kind", maxLength: 30, required: true},
	{name: "user_id", maxLength: 255},
	{name: "user_uid", maxLength: 255},
	{name: "user_loginid", maxLength: 255, cut: true},
	{name: "user_fullname", maxLength: 255, cut: true},
	{name: "api_url", maxLength: 1024, cut: true},
	{name: "api_title", maxLength: 255, cut: true},
	{name: "method", maxLength: 20, cut: true},
	{name: "status_code", kind: columnInteger},
	{name: "request_uid", maxLength: 255},
	{name: "ip_address", maxLength: 50},
	{name: "ip_address_web_app", maxLength: 50},
	{name: "organization_uid", maxLength: 255},
	{name: "record_kind", maxLength: 100},
	{name: "record_uid", maxLength: 255},
	{name: "record_name", maxLength: 255, cut: true},
	{name: "changed_fields", kind: columnJSON, maxLength: changedFieldsMaxBytes, inBytes: true},
	{name: "created_at", kind: columnTime, required: true},
}

// outboxColumns are the columns of the outbox, without its id.
var outboxColumns = append(append([]activityColumn{}, carriedColumns...),
	activityColumn{name: "previous_activity_uid", maxLength: 255})

// sealedColumns are the columns of the log and the archive that the seal covers: all of them, without the seal. The
// order is part of the seal. A new column goes to the end and may be empty, so that old seals stay right.
var sealedColumns = append(append([]activityColumn{{name: "id", kind: columnInteger, required: true}}, carriedColumns...),
	activityColumn{name: "previous_activity_id", kind: columnInteger},
	activityColumn{name: "recorder_note", maxLength: 1024, cut: true},
	activityColumn{name: "recorded_at", kind: columnTime, required: true},
	activityColumn{name: "seal_key_version", kind: columnInteger, required: true})

const sealColumn = "activity_seal"

// logColumns are the columns of the log and of the archive.
var logColumns = append(append([]activityColumn{}, sealedColumns...),
	activityColumn{name: sealColumn, maxLength: 100, required: true})

func columnNames(columns []activityColumn) []string {
	names := make([]string, 0, len(columns))
	for _, c := range columns {
		names = append(names, c.name)
	}
	return names
}

// activityRow is one line in the form that every engine gives and takes: string, int64, time.Time in UTC with whole
// microseconds, and a JSON text with sorted keys. A column that is empty is not in the map.
type activityRow map[string]any

func (r activityRow) text(name string) string {
	s, _ := r[name].(string)
	return s
}

func (r activityRow) integer(name string) int64 {
	n, _ := r[name].(int64)
	return n
}

func (r activityRow) time(name string) time.Time {
	t, _ := r[name].(time.Time)
	return t
}

func (r activityRow) has(name string) bool {
	_, ok := r[name]
	return ok
}

// readRow turns a row of the database into an activityRow. An empty text is the same as no value, as Oracle stores it.
func readRow(columns []activityColumn, row utils.JSON) (activityRow, error) {
	r := activityRow{}
	for _, c := range columns {
		v, err := canonicalValue(c.kind, row[c.name])
		if err != nil {
			return nil, fmt.Errorf("column %s: %w", c.name, err)
		}
		if v != nil {
			r[c.name] = v
		}
	}
	return r, nil
}

// otherForm is a value in the log or the archive that the recorder does not write in that form. No seal is right for it.
type otherForm string

// readLogRow reads a row of the log or the archive as the database keeps it, because the seal covers what is there: a
// text that still reads as the same value was changed too. A value is not refused here, so that the check of the seals
// can name its line. Three things are no change: another text for the same JSONB value on PostgreSQL, which keeps only
// the value; an empty text on Oracle, which keeps it as no value; and another time zone for the same instant in a column
// with a time type.
func readLogRow(databaseType base.DXDatabaseType, row utils.JSON) (activityRow, error) {
	keepsJSONText := databaseType != base.DXDatabaseTypePostgreSQL && databaseType != base.DXDatabaseTypePostgresSQLV2
	r := activityRow{}
	for _, c := range logColumns {
		v := row[c.name]
		if b, ok := v.([]byte); ok {
			v = string(b)
		}
		s, isText := v.(string)
		switch {
		case v == nil:
			continue
		case isText && (c.kind == columnText || c.kind == columnJSON && keepsJSONText):
			if s != "" || databaseType != base.DXDatabaseTypeOracle {
				r[c.name] = s
			}
			continue
		case c.kind == columnTime:
			t, err := enginesql.ParseTime(v)
			if err != nil || !sameStoredTime(databaseType, v, t) {
				r[c.name] = otherForm(fmt.Sprint(v))
				continue
			}
		}
		value, err := canonicalValue(c.kind, v)
		if err != nil {
			return nil, fmt.Errorf("column %s: %w", c.name, err)
		}
		if value != nil {
			r[c.name] = value
		}
	}
	return r, nil
}

// sameStoredTime says if stored is what the recorder writes for t, which has whole microseconds.
func sameStoredTime(databaseType base.DXDatabaseType, stored any, t time.Time) bool {
	if s, ok := stored.(time.Time); ok {
		return s.Equal(t)
	}
	return stored == enginesql.Queries{Type: databaseType}.Time(t)
}

func canonicalValue(kind columnKind, v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	if b, ok := v.([]byte); ok {
		v = string(b)
	}
	if s, ok := v.(string); ok && s == "" {
		return nil, nil
	}
	switch kind {
	case columnInteger:
		return enginesql.ParseInteger(v)
	case columnTime:
		return enginesql.ParseTime(v)
	case columnJSON:
		return canonicalJSON(v)
	default:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("a text was expected, and the database gave %T", v)
		}
		return s, nil
	}
}

// canonicalJSON gives one text for one JSON value: sorted keys, no spaces, numbers as they were written.
func canonicalJSON(v any) (string, error) {
	if s, ok := v.(string); ok {
		d := json.NewDecoder(strings.NewReader(s))
		d.UseNumber()
		var decoded any
		if err := d.Decode(&decoded); err != nil {
			return "", fmt.Errorf("not a JSON text: %w", err)
		}
		if _, err := d.Token(); err != io.EOF {
			return "", fmt.Errorf("not a JSON text: something comes after the value")
		}
		v = storableJSON(decoded)
	}
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return "", fmt.Errorf("cannot be written as JSON: %w", err)
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

// storableJSON makes each text in a decoded JSON value a text that every engine takes. PostgreSQL refuses a NUL.
func storableJSON(v any) any {
	switch x := v.(type) {
	case string:
		return storableText(x)
	case []any:
		for i := range x {
			x[i] = storableJSON(x[i])
		}
	case map[string]any:
		m := make(map[string]any, len(x))
		for k, item := range x {
			m[storableText(k)] = storableJSON(item)
		}
		return m
	}
	return v
}

// lengthInBytes says if the engine counts the length of a text column in bytes.
func lengthInBytes(dbType base.DXDatabaseType) bool {
	return dbType == base.DXDatabaseTypeSQLServer || dbType == base.DXDatabaseTypeOracle
}

// fitText makes s fit the column: storable text, cut with "..." at the end when the column allows that.
func fitText(dbType base.DXDatabaseType, c activityColumn, s string) (string, error) {
	s = storableText(s)
	bytesCount := c.inBytes || lengthInBytes(dbType)
	length := utf8.RuneCountInString(s)
	if bytesCount {
		length = len(s)
	}
	if length <= c.maxLength {
		return s, nil
	}
	if !c.cut {
		unit := "characters"
		if bytesCount {
			unit = "bytes"
		}
		return "", fmt.Errorf("%s has %d %s, and at most %d fit", c.name, length, unit, c.maxLength)
	}
	if bytesCount {
		return cutBytes(s, c.maxLength), nil
	}
	return string([]rune(s)[:c.maxLength-len("...")]) + "...", nil
}

// cutBytes cuts s on a character boundary to at most limit bytes, "..." included.
func cutBytes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit - len("...")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}
