package session

// These tests run against a real Valkey, as tools/test-valkey.sh starts one; they are skipped without it.

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/donnyhardyanto/dxlib_module/v2/module/auth_audit"
)

// The list of a user's sessions ends with the last of them, also when the user's only session got a new token.
func TestRotateKeepsTheLifetimeOfTheIndex(t *testing.T) {
	e := newValkeyEnv(t)
	s := e.store(t, Config{}, &auth_audit.Memory{}, nil)
	user := uuid.NewString()
	index := e.prefix + "u:" + user
	token, _ := login(t, s, user, "ana")
	lifetime := func() time.Duration {
		d, err := e.admin.PTTL(context.Background(), index).Result()
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	before := lifetime()
	if before <= 0 {
		t.Fatalf("the index has the lifetime %v after the sign-in", before)
	}
	if _, _, err := s.Rotate(context.Background(), token, nil); err != nil {
		t.Fatal(err)
	}
	if after := lifetime(); after <= 0 || after > before {
		t.Errorf("the index has the lifetime %v after Rotate, want one up to %v", after, before)
	}
}

// A profile that was read before InvalidateProfiles is not stored after it: the right that was taken away would come
// back until the next change.
func TestARebuildDoesNotUndoAnInvalidation(t *testing.T) {
	e := newValkeyEnv(t)
	user := uuid.NewString()
	profile := func(permissions ...string) Profile {
		return Profile{Username: "ana", DisplayName: "ana", Status: "active", Roles: []string{"user"}, Permissions: permissions, Version: 1}
	}
	current := profile("read", "delete")
	var s *ValkeyStore
	loads := 0
	s = e.store(t, Config{}, &auth_audit.Memory{}, ProfileLoaderFunc(func(ctx context.Context, _ string) (Profile, error) {
		loads++
		read := current
		if loads == 1 {
			current = profile("read")
			if err := s.InvalidateProfiles(ctx, user); err != nil {
				t.Error(err)
			}
		}
		return read, nil
	}))
	token, _ := login(t, s, user, "ana")
	if err := s.InvalidateProfiles(context.Background(), user); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		got, err := s.Get(context.Background(), token)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(got.Profile.Permissions, "delete") {
			t.Errorf("read %d after the invalidation has the permissions %v", i, got.Profile.Permissions)
		}
	}
}
