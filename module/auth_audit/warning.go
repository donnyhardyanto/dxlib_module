package auth_audit

import (
	"context"
	"sync"
	"time"
)

// Warning reports something that should not happen in a working client: a request that breaks a rule of the
// session or device framework. A built client never sends one, so each is either a bug or someone going around
// the client, and is worth a person's look. It never holds a secret: no token, token hash, password or key.
type Warning struct {
	Time time.Time
	// Kind names the rule that was broken, for example "tab_token_mismatch", "client_address_changed",
	// "device_token_wrong_device". The packages list theirs as constants.
	Kind string
	// UserUUID is the account concerned, when known.
	UserUUID string
	// SessionID is the session's public id (a hash of its token), when a session is concerned.
	SessionID string
	// DeviceID is the enrolled device's id, when a device is concerned.
	DeviceID      string
	ClientAddress string
	UserAgent     string
	// Reason says in words what was refused and why.
	Reason string
	// Action says what the framework did: "refused", "refused and blocked", "session ended", "device revoked".
	Action string
	// Detail holds further facts as text.
	Detail map[string]string
}

// Alarm receives warnings, for the service's alarm channels (a chat message, a page, a SIEM). Warn is called
// synchronously on the request's path after the refusal is decided; it must not block for long, and its outcome
// never changes the refusal. The warning is also written to the audit Sink.
type Alarm interface {
	Warn(ctx context.Context, w Warning)
}

// AlarmFunc adapts a function to Alarm.
type AlarmFunc func(ctx context.Context, w Warning)

// Warn calls f.
func (f AlarmFunc) Warn(ctx context.Context, w Warning) { f(ctx, w) }

// MemoryAlarm keeps warnings in memory, for tests.
type MemoryAlarm struct {
	mu       sync.Mutex
	warnings []Warning
}

// Warn stores the warning.
func (m *MemoryAlarm) Warn(_ context.Context, w Warning) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.warnings = append(m.warnings, w)
}

// Warnings returns a copy of the stored warnings.
func (m *MemoryAlarm) Warnings() []Warning {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Warning, len(m.warnings))
	copy(out, m.warnings)
	return out
}

// OfKind returns the stored warnings of one kind.
func (m *MemoryAlarm) OfKind(kind string) []Warning {
	var out []Warning
	for _, w := range m.Warnings() {
		if w.Kind == kind {
			out = append(out, w)
		}
	}
	return out
}
