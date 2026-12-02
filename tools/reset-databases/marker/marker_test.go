package marker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/files"
	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/rules"
)

func TestCheck(t *testing.T) {
	ctx := context.Background()
	table := rules.Default()
	marked := func(env string) Store {
		m := &files.Memory{Name: env}
		s := &Objects{Store: m}
		if err := s.Create(ctx, Marker{Environment: env, WrittenAt: time.Now(), WrittenBy: "test"}); err != nil {
			t.Fatal(err)
		}
		return s
	}
	empty := &Objects{Store: &files.Memory{Name: "empty"}}
	full := &files.Memory{Name: "full"}
	full.Set("x", []byte("data"))
	holds := &Objects{Store: full}

	r, err := Check(ctx, []Store{marked("testing"), empty}, "testing", table.Effective)
	if err != nil || len(r) != 2 || r[0].Marker.Environment != "testing" || r[1].Marker != nil {
		t.Fatalf("%+v %v", r, err)
	}
	var mm *MismatchError
	if _, err := Check(ctx, []Store{marked("production")}, "testing", table.Effective); !errors.As(err, &mm) || mm.Found != "production" {
		t.Fatalf("mismatch: %v", err)
	}
	if _, err := Check(ctx, []Store{holds}, "testing", table.Effective); !errors.As(err, &mm) || mm.Found != "" {
		t.Fatalf("missing marker on data: %v", err)
	}
	// Unknown names count as production on both sides.
	if _, err := Check(ctx, []Store{marked("production")}, "prod-typo", table.Effective); err != nil {
		t.Fatalf("unknown vs production: %v", err)
	}
	if _, err := Check(ctx, []Store{marked("staging-old")}, "testing", table.Effective); !errors.As(err, &mm) {
		t.Fatalf("unknown marker vs testing: %v", err)
	}
}

func TestObjectsChangeNeedsTheMarkerRead(t *testing.T) {
	ctx := context.Background()
	s := &Objects{Store: &files.Memory{Name: "s"}}
	if err := s.Create(ctx, Marker{Environment: "testing"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, Marker{Environment: "production"}); err == nil {
		t.Fatal("a second Create replaced the marker")
	}
	if err := s.Change(ctx, "staging", Marker{Environment: "production"}); err == nil {
		t.Fatal("changed from a marker that was not there")
	}
	if err := s.Change(ctx, "testing", Marker{Environment: "development"}); err != nil {
		t.Fatal(err)
	}
	m, err := s.Read(ctx)
	if err != nil || m.Environment != "development" {
		t.Fatalf("%+v %v", m, err)
	}
	if holds, err := s.HoldsData(ctx); err != nil || holds {
		t.Fatalf("the marker alone counts as data: %v %v", holds, err)
	}
}
