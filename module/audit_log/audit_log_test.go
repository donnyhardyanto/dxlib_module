package audit_log

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

// The stored message must be text PostgreSQL takes: valid UTF-8, no NUL byte, within the column's 16000 bytes.
func TestErrorLogMessageIsStorableText(t *testing.T) {
	// The cut falls at byte 15997 (16000 less the 3 bytes of "..."), inside the é at bytes 15996-15997.
	long := strings.Repeat("a", 15996) + "é" + strings.Repeat("b", 100)
	for name, c := range map[string]struct {
		errPrev error
		text    string
	}{
		"rune at the cut":  {nil, long},
		"NUL in the error": {errors.New("bad value \x00 here"), "insert failed"},
		"invalid UTF-8":    {errors.New("bad \xff\xfe bytes"), "text \xc3"},
		"short":            {nil, "plain"},
	} {
		got := errorLogMessage(c.errPrev, c.text)
		if !utf8.ValidString(got) {
			t.Errorf("%s: not valid UTF-8: %q", name, got[max(0, len(got)-8):])
		}
		if strings.ContainsRune(got, 0) {
			t.Errorf("%s: holds a NUL byte", name)
		}
		if len(got) > errorLogMessageMaxBytes {
			t.Errorf("%s: %d bytes, over %d", name, len(got), errorLogMessageMaxBytes)
		}
	}
	if got := errorLogMessage(errors.New("cause"), "text"); got != "cause\ntext" {
		t.Errorf("short message changed: %q", got)
	}
	if got, want := errorLogMessage(nil, long), strings.Repeat("a", 15996)+"..."; got != want {
		t.Errorf("a cut message is %d bytes ending %q, want the 15996 bytes before the é and ...", len(got), got[max(0, len(got)-8):])
	}
}
