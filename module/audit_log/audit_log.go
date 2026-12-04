package audit_log

import (
	"bytes"
	"context"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/donnyhardyanto/dxlib/app"
	"github.com/donnyhardyanto/dxlib/log"
	dxlibModule "github.com/donnyhardyanto/dxlib/module"
	"github.com/donnyhardyanto/dxlib/tables"
	"github.com/donnyhardyanto/dxlib/utils"
)

type DxmAudit struct {
	dxlibModule.DXModule
	/*	EventLog        *tables.DXTable
	 */
	UserActivityLog *tables.DXRawTable
	ErrorLog        *tables.DXRawTable
}

func (al *DxmAudit) Init(databaseNameId string) {
	al.UserActivityLog = tables.NewDXRawTableSimple(databaseNameId,
		"audit_log.user_activity_log", "audit_log.user_activity_log", "audit_log.v_user_activity_log",
		"id", "uid", "id", "data",
		nil,
		nil,
		[]string{"api_title", "method", "api_url", "ip_address", "user_loginid", "user_fullname", "activity_name", "activity_result_status"},
		[]string{"start_time", "user_fullname", "ip_address", "api_title", "api_url", "method", "status_code", "end_time"},
		[]string{"id", "uid", "user_id", "user_uid", "api_url", "method", "status_code", "start_time", "end_time", "activity_name", "activity_result_status"},
	)
	al.UserActivityLog.FieldMaxLengths = map[string]int{"error_message": 16000}

	al.ErrorLog = tables.NewDXRawTableSimple(databaseNameId,
		"audit_log.error_log", "audit_log.error_log", "audit_log.v_error_log",
		"id", "uid", "id", "data",
		nil,
		nil,
		[]string{"prefix", "log_level", "location", "url", "message"},
		[]string{"at", "location", "url", "message", "stack"},
		[]string{"id", "uid", "log_level", "url", "at", "created_at"},
	)
	al.ErrorLog.FieldMaxLengths = map[string]int{"message": 16000}
}

func (al *DxmAudit) DoError(callerLog *log.DXLog, errPrev error, logLevel log.DXLogLevel, location string, text string, stack string) (err error) {
	if logLevel > log.DXLogLevelWarn {
		return
	}
	st := errorLogMessage(errPrev, text)
	stack = storableText(stack)
	logLevelAsString := log.DXLogLevelAsString[logLevel]

	// The insert below, and the failure logged after it, log through dxlib's log, which calls log.OnError and so
	// this method again on the same goroutine: that call returns at once. log.OnError itself is never changed, as
	// other goroutines read it unsynchronized, and their errors keep reaching every handler meanwhile.
	g := goroutineID()
	if _, busy := doErrorActive.LoadOrStore(g, struct{}{}); busy {
		return nil
	}
	defer doErrorActive.Delete(g)

	if err = errorLogSetUp(); err != nil {
		return err
	}

	requestURL := ""
	if callerLog != nil {
		requestURL = callerLog.RequestURL
	}

	// No lock is held from here on: the insert and the failure logged after it run the log.OnError chain (a
	// reconnect warning, a Telegram post), and another goroutine's DoError never waits on that.
	insertCtx, cancelInsert := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelInsert()
	_, returningValues, err := ModuleAuditLog.ErrorLog.Insert(insertCtx, &log.Log, utils.JSON{
		"at":        time.Now(),
		"prefix":    app.App.NameId + " " + app.App.Version,
		"log_level": logLevelAsString,
		"location":  storableText(location),
		"url":       storableText(requestURL),
		"message":   st,
		"stack":     stack,
	}, []string{"id", "uid"})

	if err != nil {
		// Reaches the other handlers of log.OnError; DoError returns at once for it (the guard above)
		log.Log.Errorf(err, "AUDIT_LOG_INSERT_ERROR_LOG_FAILED: failed to insert error log to databases")
	}

	// Store error_log id and uid on the caller's DXLog for API response correlation
	if err == nil && callerLog != nil && returningValues != nil {
		if id, ok := returningValues["id"].(int64); ok {
			callerLog.LastErrorLogId = id
		}
		if uid, ok := returningValues["uid"].(string); ok {
			callerLog.LastErrorLogUid = uid
		}
	}

	if err != nil {
		return err
	}
	return nil
}

var ModuleAuditLog DxmAudit

// doErrorActive holds the goroutines inside DoError.
var doErrorActive sync.Map

// errorLogSetup guards the error_log table's first use: dxlib looks its database up and connects to it on first use
// without a lock of its own. errorLogReady is set once that has succeeded.
var (
	errorLogSetup sync.Mutex
	errorLogReady atomic.Bool
)

// errorLogSetUp looks the error_log database up and connects to it, once. Connect logs at Info level only, so no
// warning handler (a Telegram post) runs while errorLogSetup is held. A goroutine that finds another connecting
// does not wait: its error is not stored in error_log, and it still reaches the other handlers of log.OnError.
func errorLogSetUp() error {
	if errorLogReady.Load() {
		return nil
	}
	if !errorLogSetup.TryLock() {
		return fmt.Errorf("AUDIT_LOG_ERROR_LOG_CONNECTING: another goroutine is connecting to the error_log database %q; this error is not stored there", ModuleAuditLog.ErrorLog.DatabaseNameId)
	}
	err := ModuleAuditLog.ErrorLog.EnsureDatabase()
	if err == nil {
		errorLogReady.Store(true)
	}
	errorLogSetup.Unlock()
	if err != nil {
		// Logged after the unlock: it runs the other handlers of log.OnError; DoError returns at once for it
		log.Log.Errorf(err, "AUDIT_LOG_INSERT_ERROR_LOG_FAILED: cannot connect to the error_log database %q", ModuleAuditLog.ErrorLog.DatabaseNameId)
	}
	return err
}

// goroutineID returns the id of the calling goroutine, read from the first line of its stack ("goroutine 42 [").
func goroutineID() uint64 {
	var buf [64]byte
	b := buf[:runtime.Stack(buf[:], false)]
	b = bytes.TrimPrefix(b, []byte("goroutine "))
	if i := bytes.IndexByte(b, ' '); i > 0 {
		b = b[:i]
	}
	id, _ := strconv.ParseUint(string(b), 10, 64)
	return id
}

func init() {
	ModuleAuditLog = DxmAudit{}
}

// errorLogMessageMaxBytes is the most bytes of message DoError stores, the cut mark included.
const errorLogMessageMaxBytes = 16000

// errorLogMessage is the message DoError stores: the cause before the text, as text PostgreSQL takes (no NUL or
// other control byte, valid UTF-8), cut on a character boundary to errorLogMessageMaxBytes with "..." at the end.
func errorLogMessage(errPrev error, text string) string {
	if errPrev != nil {
		text = errPrev.Error() + "\n" + text
	}
	text = storableText(text)
	if len(text) <= errorLogMessageMaxBytes {
		return text
	}
	cut := errorLogMessageMaxBytes - len("...")
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "..."
}

// storableText makes s text a PostgreSQL text column takes: control bytes written out as dxlib's log does, and
// invalid UTF-8 replaced by U+FFFD.
func storableText(s string) string {
	return strings.ToValidUTF8(log.SanitizeForPostgreSQL(s), "\uFFFD")
}
