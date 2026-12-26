package user_management

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib/redis"
	goredis "github.com/go-redis/redis/v8"
)

const testVersionKey = "privilege_version:7"

// versionStore answers the reads of the version from gets, one after another, and SetNX with setNXErr. Any other
// command panics on the nil client inside.
type versionStore struct {
	goredis.UniversalClient
	gets     []*goredis.StringCmd
	setNXErr error
	setNX    int
}

func (s *versionStore) Get(_ context.Context, key string) *goredis.StringCmd {
	if key != testVersionKey || len(s.gets) == 0 {
		return goredis.NewStringResult("", errors.New("unexpected read of "+key))
	}
	answer := s.gets[0]
	s.gets = s.gets[1:]
	return answer
}

func (s *versionStore) SetNX(context.Context, string, any, time.Duration) *goredis.BoolCmd {
	s.setNX++
	return goredis.NewBoolResult(s.setNXErr == nil, s.setNXErr)
}

// BUG-037: a version that cannot be read is an error, never version 1.
func TestReadOrInitUserPrivilegeVersion(t *testing.T) {
	fault := errors.New("store is away")
	value := func(v string) *goredis.StringCmd { return goredis.NewStringResult(v, nil) }
	missing := func() *goredis.StringCmd { return goredis.NewStringResult("", goredis.Nil) }
	failed := func() *goredis.StringCmd { return goredis.NewStringResult("", fault) }
	for _, c := range []struct {
		name     string
		gets     []*goredis.StringCmd
		setNXErr error
		want     int64
		wantErr  string // empty: no error
		setNX    int
	}{
		{"a stored version", []*goredis.StringCmd{value("5")}, nil, 5, "", 0},
		{"no version yet", []*goredis.StringCmd{missing(), value("1")}, nil, 1, "", 1},
		{"no version yet, raised by another process meanwhile", []*goredis.StringCmd{missing(), value("2")}, nil, 2, "", 1},
		{"the read fails", []*goredis.StringCmd{failed()}, nil, 0, "cannot read " + testVersionKey, 0},
		{"the value is no number", []*goredis.StringCmd{value("x")}, nil, 0, "cannot read " + testVersionKey, 0},
		{"the initialization fails", []*goredis.StringCmd{missing()}, fault, 0, "cannot initialize " + testVersionKey, 1},
		{"the read after the initialization fails", []*goredis.StringCmd{missing(), failed()}, nil, 0, "after its initialization", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			newStore := func() (*DxmUserManagement, *versionStore) {
				store := &versionStore{gets: c.gets, setNXErr: c.setNXErr}
				return &DxmUserManagement{SessionRedis: &redis.DXRedis{NameId: "session", Connection: store, Connected: true}}, store
			}
			um, store := newStore()
			got, err := um.ReadOrInitUserPrivilegeVersion(context.Background(), 7)
			if got != c.want {
				t.Errorf("version %d, want %d", got, c.want)
			}
			if c.wantErr == "" && err != nil {
				t.Errorf("error %v, want none", err)
			}
			if c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
				t.Errorf("error %v, want one with %q", err, c.wantErr)
			}
			if store.setNX != c.setNX {
				t.Errorf("%d initializations, want %d", store.setNX, c.setNX)
			}

			// The function without an error answers the same version, or one that no stored session holds.
			want := c.want
			if c.wantErr != "" {
				want = -1
			}
			um, _ = newStore()
			if got := um.GetOrInitUserPrivilegeVersion(context.Background(), 7); got != want {
				t.Errorf("GetOrInitUserPrivilegeVersion: %d, want %d", got, want)
			}
		})
	}
}
