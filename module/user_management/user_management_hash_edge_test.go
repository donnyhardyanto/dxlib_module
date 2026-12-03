package user_management

import (
	"context"
	"encoding/hex"
	"testing"

	"github.com/donnyhardyanto/dxlib/utils/lv"
)

// hashWithMethodElement builds a stored hash whose method element is the given bytes.
func hashWithMethodElement(t *testing.T, method []byte) string {
	t.Helper()
	salt, err := lv.NewLV([]byte("0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := lv.NewLV(method)
	if err != nil {
		t.Fatal(err)
	}
	block, err := lv.NewLV([]byte("block"))
	if err != nil {
		t.Fatal(err)
	}
	all, err := lv.CombineLV(salt, m, block)
	if err != nil {
		t.Fatal(err)
	}
	b, err := all.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// A stored hash whose method element is empty (a damaged or hand-written row) is an error, not a panic
// (BUG-011): before the fix both functions indexed Value[0] without a length check.
func TestPasswordHashWithEmptyMethodIsAnError(t *testing.T) {
	um := DxmUserManagement{CurrentPasswordHashMethod: 3}
	stored := hashWithMethodElement(t, nil)

	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("passwordHashVerify panicked: %v", r)
			}
		}()
		ok, err := um.passwordHashVerify("anything", stored)
		if err == nil || ok {
			t.Fatalf("passwordHashVerify: got ok=%v err=%v, want an error", ok, err)
		}
	}()
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("extractSaltMethodFromHash panicked: %v", r)
			}
		}()
		if _, err := um.extractSaltMethodFromHash(stored); err == nil {
			t.Fatal("extractSaltMethodFromHash: want an error")
		}
	}()
}

// Without a session store GetOrInitUserPrivilegeVersion answers 0 instead of panicking, as
// IncrementUserPrivilegeVersion already does (BUG-012).
func TestGetOrInitUserPrivilegeVersionWithoutSessionStore(t *testing.T) {
	um := DxmUserManagement{}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panicked: %v", r)
		}
	}()
	if v := um.GetOrInitUserPrivilegeVersion(context.Background(), 7); v != 0 {
		t.Fatalf("got %d, want 0", v)
	}
}
