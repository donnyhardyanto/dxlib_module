package audit_log

import (
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib/log"
)

// DoError as log.OnError, its insert failing (the database is not registered): errors logged at once from many
// goroutines all reach the handler chain, each DoError either reports its failure through the chain or returns
// AUDIT_LOG_ERROR_LOG_CONNECTING when another goroutine is connecting, DoError does not re-enter itself through
// the failure it logs, and nothing writes log.OnError meanwhile (go test -race).
func TestDoErrorLeavesTheGlobalHandlerAlone(t *testing.T) {
	savedHandler, savedDefault := log.OnError, slog.Default()
	t.Cleanup(func() { log.OnError = savedHandler; slog.SetDefault(savedDefault) })
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	ModuleAuditLog.Init("audit-log-test-no-such-database")

	var logged, insertFailures, connecting atomic.Int64
	log.OnError = func(l *log.DXLog, errPrev error, severity log.DXLogLevel, location, text, stack string) error {
		err := ModuleAuditLog.DoError(l, errPrev, severity, location, text, stack)
		switch {
		case strings.Contains(text, "request failed"):
			logged.Add(1)
			if err != nil && strings.HasPrefix(err.Error(), "AUDIT_LOG_ERROR_LOG_CONNECTING:") {
				connecting.Add(1)
			}
		case strings.Contains(text, "AUDIT_LOG_INSERT_ERROR_LOG_FAILED"):
			insertFailures.Add(1)
		}
		return err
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

	// Each error reaches the chain. Each DoError either tried the database and reported the failure through the
	// chain (not into DoError again), or found another goroutine connecting and said so.
	if got := logged.Load(); got != goroutines*each {
		t.Errorf("%d of %d errors reached the handler chain", got, goroutines*each)
	}
	if got, c := insertFailures.Load(), connecting.Load(); got+c != goroutines*each {
		t.Errorf("%d failures reached the chain and %d returned AUDIT_LOG_ERROR_LOG_CONNECTING, want %d in all", got, c, goroutines*each)
	}
	if log.OnError == nil {
		t.Fatal("log.OnError was left nil")
	}
}

// A handler of the log.OnError chain that blocks (a Telegram post that never answers) while one goroutine's
// DoError reports its failed insert must not hold up another goroutine's DoError: no lock is held while the
// chain runs.
func TestDoErrorDoesNotWaitOnAnotherGoroutinesHandlers(t *testing.T) {
	savedHandler, savedDefault := log.OnError, slog.Default()
	t.Cleanup(func() { log.OnError = savedHandler; slog.SetDefault(savedDefault) })
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	ModuleAuditLog.Init("audit-log-test-no-such-database")

	blocked, release := make(chan struct{}), make(chan struct{})
	// Only the first report blocks (a sync.Once would make later callers wait on it too)
	var blockedOnce atomic.Bool
	log.OnError = func(l *log.DXLog, errPrev error, severity log.DXLogLevel, location, text, stack string) error {
		if strings.Contains(text, "AUDIT_LOG_INSERT_ERROR_LOG_FAILED") {
			if blockedOnce.CompareAndSwap(false, true) {
				close(blocked)
				<-release
			}
		}
		return ModuleAuditLog.DoError(l, errPrev, severity, location, text, stack)
	}

	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		log.Log.Errorf(errors.New("boom"), "first request failed")
	}()
	<-blocked

	secondDone := make(chan error, 1)
	go func() {
		secondDone <- ModuleAuditLog.DoError(&log.Log, errors.New("boom"), log.DXLogLevelError, "test", "second request failed", "")
	}()
	select {
	case err := <-secondDone:
		if err == nil {
			t.Error("the second DoError reported no error although error_log cannot be written")
		}
	case <-time.After(5 * time.Second):
		t.Error("the second DoError waited 5s on the first goroutine's blocked handler")
		close(release)
		<-secondDone
		<-firstDone
		return
	}
	close(release)
	<-firstDone
}
