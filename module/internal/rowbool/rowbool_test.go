package rowbool

import (
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/utils"
)

func TestRead(t *testing.T) {
	for _, c := range []struct {
		value any
		want  bool
	}{
		{nil, false},
		{true, true},
		{false, false},
		{int64(1), true},
		{int64(0), false},
		{float64(1), true},
		{float64(0), false},
		{"1", true},
		{"0", false},
		{"true", true},
		{"false", false},
		{"", false},
	} {
		if got, err := Read(utils.JSON{"is_deleted": c.value}, "is_deleted"); err != nil || got != c.want {
			t.Errorf("%#v: %t, error %v, want %t", c.value, got, err, c.want)
		}
	}
	for name, row := range map[string]utils.JSON{
		"no row":                   nil,
		"no column":                {"id": int64(1)},
		"a text that is no answer": {"is_deleted": "unknown"},
		"another type":             {"is_deleted": []string{"1"}},
	} {
		if _, err := Read(row, "is_deleted"); err == nil || !strings.Contains(err.Error(), "is_deleted") {
			t.Errorf("%s: error %v, want one that names the column", name, err)
		}
	}
}
