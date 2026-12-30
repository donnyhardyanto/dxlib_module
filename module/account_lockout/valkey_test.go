package account_lockout

// These tests run against a real Valkey, as tools/test-valkey.sh starts one:
//
//	DXLIB_MODULE_TEST_VALKEY=127.0.0.1:<port> DXLIB_MODULE_TEST_VALKEY_ADMIN_PASSWORD=... go test ./module/account_lockout
//
// Without the variables they are skipped.

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/donnyhardyanto/dxlib/redis"
	goredis "github.com/go-redis/redis/v8"
	"github.com/google/uuid"
)

func newValkeyLockout(t *testing.T) *DXMAccountLockout {
	t.Helper()
	addr := os.Getenv("DXLIB_MODULE_TEST_VALKEY")
	if addr == "" {
		t.Skip("DXLIB_MODULE_TEST_VALKEY is not set; run tools/test-valkey.sh")
	}
	client := goredis.NewClient(&goredis.Options{Addr: addr, Password: os.Getenv("DXLIB_MODULE_TEST_VALKEY_ADMIN_PASSWORD")})
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	if err := client.Ping(ctx).Err(); err != nil {
		t.Fatalf("connection to Valkey at %s: %v", addr, err)
	}
	prefix := "lockout-test-" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	t.Cleanup(func() {
		keys, _ := client.Keys(ctx, prefix+":*").Result()
		if len(keys) > 0 {
			client.Del(ctx, keys...)
		}
	})
	return &DXMAccountLockout{
		Config:         &AccountLockoutConfig{Enabled: true, LockoutDurationMinutes: 15, RedisKeyPrefix: prefix},
		Redis:          &redis.DXRedis{Connection: client, Context: ctx, Connected: true},
		CircuitBreaker: NewCircuitBreaker(5, 60),
	}
}

// A locked account's status reports the failed attempts that locked it, which the lock keeps: the counter is
// reset right after locking, so reading it gave 0 (BUG-021).
func TestLockoutStatusOfALockedAccountKeepsItsFailedAttempts(t *testing.T) {
	al := newValkeyLockout(t)
	const user = int64(42)
	for i := 0; i < 5; i++ {
		if _, err := al.IncrementFailedAttemptCounterRedis(user, "192.0.2.1", "password"); err != nil {
			t.Fatal(err)
		}
	}
	// What lockAccount does in Redis: lock with the count, then start the counter afresh.
	if err := al.LockAccountRedis(user, 5, "EXCEEDED_FAILED_ATTEMPTS"); err != nil {
		t.Fatal(err)
	}
	if err := al.ResetCounterRedis(user); err != nil {
		t.Fatal(err)
	}
	status, err := al.GetLockoutStatus(user)
	if err != nil {
		t.Fatal(err)
	}
	if status["is_locked"] != true {
		t.Fatalf("status %v: not locked", status)
	}
	if got, _ := status["failed_attempts"].(int64); got != 5 {
		t.Fatalf("failed_attempts %v (%T), want 5", status["failed_attempts"], status["failed_attempts"])
	}

	// An account not locked has no failed_attempts in its status, as before.
	other, err := al.GetLockoutStatus(user + 1)
	if err != nil {
		t.Fatal(err)
	}
	if other["is_locked"] != false {
		t.Fatalf("status of an unlocked account: %v", other)
	}
	if _, ok := other["failed_attempts"]; ok {
		t.Fatalf("status of an unlocked account carries failed_attempts: %v", other)
	}
}
