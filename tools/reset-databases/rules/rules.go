// Package rules is the one table of what each environment allows a reset tool to do. The default table is
// default.json; a project that differs hands its own table, in the same form, to Parse. Every tool asks this
// table and none keeps a copy of it.
package rules

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
)

// Production is the environment an unknown or missing name counts as.
const Production = "production"

//go:embed default.json
var defaultJSON []byte

// Rule is what one environment allows. A field left out of the table is false, so it is not allowed.
type Rule struct {
	// AutomaticReset lets a reset run with no person to confirm it.
	AutomaticReset bool `json:"automatic_reset"`
	// SkipConfirmation lets the confirmation be skipped when that is asked for explicitly.
	SkipConfirmation bool `json:"skip_confirmation"`
	// Wipe lets a reset clear a database that holds data, or every file of the object store.
	Wipe bool `json:"wipe"`
	// Prune lets a reset delete the stored files no seed names.
	Prune bool `json:"prune"`
}

// Table holds the rule of each environment. Make one with Default or Parse.
type Table struct {
	rules map[string]Rule
}

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// Default returns the table of default.json.
func Default() Table {
	t, err := Parse(defaultJSON)
	if err != nil {
		panic("rules: default.json: " + err.Error()) // checked by the tests
	}
	return t
}

// Parse reads a table: a JSON object with one entry per environment. It must hold production, and production may
// allow neither an automatic reset nor a skipped confirmation, since an unknown environment gets its rule.
func Parse(data []byte) (Table, error) {
	var m map[string]Rule
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&m); err != nil {
		return Table{}, fmt.Errorf("rules: reading the environment rules table: %w", err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return Table{}, errors.New("rules: the environment rules table has text after its JSON object")
	}
	for name := range m {
		if !namePattern.MatchString(name) {
			return Table{}, fmt.Errorf("rules: environment name %q must be lower-case letters, digits or -, starting with a letter", name)
		}
	}
	p, ok := m[Production]
	if !ok {
		return Table{}, errors.New("rules: the environment rules table has no production entry, which unknown environments need")
	}
	if p.AutomaticReset || p.SkipConfirmation {
		return Table{}, errors.New("rules: production may allow neither automatic_reset nor skip_confirmation")
	}
	return Table{rules: m}, nil
}

// Effective returns the name itself when the table holds it, and production otherwise.
func (t Table) Effective(name string) string {
	name = strings.TrimSpace(name)
	if _, ok := t.rules[name]; ok {
		return name
	}
	return Production
}

// Known tells whether the table holds the name.
func (t Table) Known(name string) bool {
	_, ok := t.rules[name]
	return ok
}

// For returns the rule of the name, production's rule when the table does not hold it. The zero Table allows
// nothing.
func (t Table) For(name string) Rule { return t.rules[t.Effective(name)] }

// Names returns the environments of the table, sorted.
func (t Table) Names() []string {
	out := make([]string, 0, len(t.rules))
	for n := range t.rules {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
