package audit_log

import (
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/donnyhardyanto/dxlib/log"
)

// DoError as log.OnError, its insert failing (the database is not registered): errors logged at once from many
// goroutines all reach the handler chain, DoError does not re-enter itself through the insert failure it logs,
// and nothing writes log.OnError meanwhile (go test -race).
func TestDoErrorLeavesTheGlobalHandlerAlone(t *testing.T) {
	savedHandler, savedDefault := log.OnError, slog.Default()
	t.Cleanup(func() { log.OnError = savedHandler; slog.SetDefault(savedDefault) })
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	ModuleAuditLog.Init("audit-log-test-no-such-database")

	var logged, insertFailures atomic.Int64
	log.OnError = func(l *log.DXLog, errPrev error, severity log.DXLogLevel, location, text, stack string) error {
		switch {
		case strings.Contains(text, "request failed"):
			logged.Add(1)
		case strings.Contains(text, "AUDIT_LOG_INSERT_ERROR_LOG_FAILED"):
			insertFailures.Add(1)
		}
		return ModuleAuditLog.DoError(l, errPrev, severity, location, text, stack)
	}

	const goroutines, each = 8, 25
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < each; i++ {
				log.Log.Errorf(errors.New("boom"), "request failed")
			}
		}()
	}
	wg.Wait()

	// Each error reaches the chain, and so does its failed insert (through the chain, not into DoError again).
	if got := logged.Load(); got != goroutines*each {
		t.Errorf("%d of %d errors reached the handler chain", got, goroutines*each)
	}
	if got := insertFailures.Load(); got != goroutines*each {
		t.Errorf("%d insert failures reached the chain, want %d", got, goroutines*each)
	}
	if log.OnError == nil {
		t.Fatal("log.OnError was left nil")
	}
}
