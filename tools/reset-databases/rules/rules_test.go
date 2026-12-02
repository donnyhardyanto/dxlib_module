package rules

import (
	"strings"
	"testing"
)

func TestDefaultTable(t *testing.T) {
	table := Default()
	for _, name := range []string{"dev-local", "development", "testing"} {
		if r := table.For(name); !r.AutomaticReset || !r.SkipConfirmation || !r.Wipe || !r.Prune {
			t.Errorf("%s: %+v, want everything allowed", name, r)
		}
	}
	if got := table.For(Production); got != (Rule{}) {
		t.Errorf("production allows %+v, want nothing", got)
	}
	if table.For("staging") != table.For(Production) {
		t.Error("staging differs from production")
	}
}

func TestUnknownOrMissingCountsAsProduction(t *testing.T) {
	table := Default()
	for _, name := range []string{"", " ", "Testing", "dev", "dev_local", "testing\x00"} {
		if got := table.Effective(name); got != Production {
			t.Errorf("Effective(%q) = %q, want production", name, got)
		}
		if got := table.For(name); got != (Rule{}) {
			t.Errorf("For(%q) allows %+v, want nothing", name, got)
		}
	}
	if (Table{}).For("testing") != (Rule{}) {
		t.Error("the zero Table allows something")
	}
}

func TestParseRefusals(t *testing.T) {
	for in, want := range map[string]string{
		``:                               "reading",
		`{"testing":{"wipe":true}}`:      "no production",
		`{"production":{"wipes":true}}`:  "unknown field",
		`{"production":{}} {}`:           "after its JSON",
		`{"production":{},"Testing":{}}`: "environment name",
		`{"production":{"automatic_reset":true}}`:   "neither",
		`{"production":{"skip_confirmation":true}}`: "neither",
	} {
		if _, err := Parse([]byte(in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Parse(%s): %v, want an error naming %q", in, err, want)
		}
	}
}

func TestProjectTable(t *testing.T) {
	table, err := Parse([]byte(`{"production":{},"demo":{"wipe":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	if r := table.For("demo"); r != (Rule{Wipe: true}) {
		t.Errorf("demo: %+v, want wipe alone", r)
	}
	if table.Effective("testing") != Production {
		t.Error("testing is not in this table and should count as production")
	}
}
