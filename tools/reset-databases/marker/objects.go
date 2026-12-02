package marker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/donnyhardyanto/dxlib_module/v2/tools/reset-databases/files"
)

// Objects keeps the marker as the object files.MarkerKey of an object store. S3 has no compare-and-set that
// every store offers, so Create and Change read it once more just before they write.
type Objects struct{ Store files.Store }

var _ Store = (*Objects)(nil)

// Describe names the object store.
func (o *Objects) Describe() string { return o.Store.Describe() }

// Read returns the marker, nil when there is none.
func (o *Objects) Read(ctx context.Context) (*Marker, error) {
	objects, err := o.Store.List(ctx, files.MarkerKey)
	if err != nil {
		return nil, err
	}
	for _, obj := range objects {
		if obj.Key != files.MarkerKey {
			continue
		}
		r, err := o.Store.Open(ctx, files.MarkerKey)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		data, err := io.ReadAll(io.LimitReader(r, 64<<10))
		if err != nil {
			return nil, fmt.Errorf("reading %s of %s: %w", files.MarkerKey, o.Describe(), err)
		}
		return decode(data, o.Describe())
	}
	return nil, nil
}

// HoldsData tells whether the store holds any other object, under any prefix.
func (o *Objects) HoldsData(ctx context.Context) (bool, error) {
	objects, err := o.Store.List(ctx, "")
	if err != nil {
		return false, err
	}
	for _, obj := range objects {
		if obj.Key != files.MarkerKey {
			return true, nil
		}
	}
	return false, nil
}

// Create writes the first marker.
func (o *Objects) Create(ctx context.Context, m Marker) error { return o.Change(ctx, "", m) }

// Change replaces the marker when it still names from.
func (o *Objects) Change(ctx context.Context, from string, m Marker) error {
	now, err := o.Read(ctx)
	if err != nil {
		return err
	}
	if found := name(now); found != from {
		return fmt.Errorf("the marker in %s is now %q, not %q; nothing was changed, run again", o.Describe(), found, from)
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return o.Store.Put(ctx, files.MarkerKey, bytes.NewReader(data), files.Entry{Size: int64(len(data)), ContentType: "application/json"})
}

func name(m *Marker) string {
	if m == nil {
		return ""
	}
	return m.Environment
}
