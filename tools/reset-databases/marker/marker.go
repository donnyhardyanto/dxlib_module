// Package marker is the name of the environment a store belongs to, kept in the store itself: one row in
// PostgreSQL, one object in an object store, one key in Valkey. A tool compares it with the environment its
// settings name before it writes anything, so settings that point at the wrong store stop it. The marker is
// written once, never changed by a reset, and changed only by Change.
package marker

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Marker is what a store carries.
type Marker struct {
	Environment string    `json:"environment"`
	WrittenAt   time.Time `json:"written_at"`
	WrittenBy   string    `json:"written_by"`
}

// Store is a store that carries a marker.
type Store interface {
	// Describe names the store and its host, without secrets.
	Describe() string
	// Read returns the marker, nil when there is none.
	Read(ctx context.Context) (*Marker, error)
	// HoldsData tells whether the store holds anything but the framework's own records.
	HoldsData(ctx context.Context) (bool, error)
	// Create writes the first marker; it fails when there is one.
	Create(ctx context.Context, m Marker) error
	// Change replaces the marker, only when it still names the environment from ("" for no marker).
	Change(ctx context.Context, from string, m Marker) error
}

// Reading is what Check found in one store.
type Reading struct {
	Store  Store
	Marker *Marker
}

// MismatchError is a store whose marker stops the run.
type MismatchError struct {
	Store string
	// Want is the environment of the settings; Found the marker's, "" when it is missing.
	Want, Found string
}

func (e *MismatchError) Error() string {
	if e.Found == "" {
		return fmt.Sprintf("%s holds data but has no environment marker, so it counts as production, whatever the settings (%q) say; nothing was changed. Find out which environment it is; set its marker on purpose only once that is certain", e.Store, e.Want)
	}
	return fmt.Sprintf("%s is marked %q but the settings name %q; nothing was changed. Correct the settings, or the host they point at", e.Store, e.Found, e.Want)
}

// Check reads every store's marker and compares it with the environment of the settings. effective turns an
// unknown name into production (rules.Table.Effective). A store with no marker passes only when it is empty; it
// is then read with a nil Marker and gets its first one. Nothing is written.
func Check(ctx context.Context, stores []Store, environment string, effective func(string) string) ([]Reading, error) {
	var out []Reading
	for _, s := range stores {
		m, err := s.Read(ctx)
		if err != nil {
			return nil, fmt.Errorf("reading the environment marker of %s: %w", s.Describe(), err)
		}
		if m == nil {
			holds, err := s.HoldsData(ctx)
			if err != nil {
				return nil, fmt.Errorf("finding out whether %s holds data: %w", s.Describe(), err)
			}
			if holds {
				return nil, &MismatchError{Store: s.Describe(), Want: environment}
			}
		} else if effective(m.Environment) != effective(environment) {
			found := m.Environment
			if strings.TrimSpace(found) == "" {
				found = "(an empty name)"
			}
			return nil, &MismatchError{Store: s.Describe(), Want: environment, Found: found}
		}
		out = append(out, Reading{Store: s, Marker: m})
	}
	return out, nil
}

func decode(data []byte, where string) (*Marker, error) {
	var m Marker
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("the environment marker in %s is not readable, so nothing is known about the store: %w", where, err)
	}
	return &m, nil
}
