package audit_log

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/donnyhardyanto/dxlib/secure_memory"
)

// sealFormat starts the text that a seal covers. Another way to write that text needs another name here.
const sealFormat = "dxlib_module activity seal 1"

// sealKeyMinBytes is the shortest seal key: as long as the checksum it makes.
const sealKeyMinBytes = 32

// sealTimeLayout writes a time inside the seal: UTC with six digits, the precision that every engine keeps.
const sealTimeLayout = "2006-01-02T15:04:05.000000Z"

// ActivitySealKeys names the keys of the seals in dxlib's secure_memory.Manager. The keys themselves are never here.
// A key has 32 bytes or more. For a new key, add its version and set CurrentVersion to it. The old keys stay, because
// the old lines are checked with them.
type ActivitySealKeys struct {
	// CurrentVersion is the version that seals new lines: 1 or more.
	CurrentVersion int32
	// SecureMemoryKeys gives for each version the name of its key in secure_memory.Manager.
	SecureMemoryKeys map[int32]string
}

func (k ActivitySealKeys) key(version int32) ([]byte, error) {
	name, ok := k.SecureMemoryKeys[version]
	if !ok || version < 1 {
		return nil, fmt.Errorf("ACTIVITY_SEAL_KEY_UNKNOWN: there is no seal key with version %d", version)
	}
	key, err := secure_memory.Manager.Get(name)
	if err != nil {
		return nil, fmt.Errorf("ACTIVITY_SEAL_KEY_NOT_READ: seal key version %d, secure_memory name %q: %w", version, name, err)
	}
	if len(key) < sealKeyMinBytes {
		return nil, fmt.Errorf("ACTIVITY_SEAL_KEY_TOO_SHORT: seal key version %d, secure_memory name %q, has %d bytes; at least %d are needed", version, name, len(key), sealKeyMinBytes)
	}
	return key, nil
}

// seal gives the seal of a line: HMAC-SHA-256 as hexadecimal text over the seal of the line before it and every column
// of the line. previousSeal is empty for the line with id 1. Each part stands with its length, so that no two lines
// give the same text. A column without a value is left out.
func (k ActivitySealKeys) seal(previousSeal string, row activityRow) (string, error) {
	key, err := k.key(int32(row.integer("seal_key_version")))
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	writePart(mac, sealFormat)
	writePart(mac, previousSeal)
	for _, c := range sealedColumns {
		v, ok := row[c.name]
		if !ok {
			continue
		}
		writePart(mac, c.name)
		writePart(mac, sealText(v))
	}
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func writePart(w io.Writer, s string) {
	_, _ = io.WriteString(w, strconv.Itoa(len(s))+":"+s) // a hash never gives an error
}

func sealText(v any) string {
	switch x := v.(type) {
	case int64:
		return strconv.FormatInt(x, 10)
	case time.Time:
		return x.UTC().Format(sealTimeLayout)
	case string:
		return x
	case otherForm:
		return "not in the form of the recorder: " + string(x) // the recorder writes no time that gives this text
	}
	return fmt.Sprint(v) // not reached: readRow and readLogRow give only the types above
}

func sameSeal(a, b string) bool { return hmac.Equal([]byte(a), []byte(b)) }
