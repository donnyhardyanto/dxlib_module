package marker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/go-redis/redis/v8"
)

// ValkeyKey is the key Valkey keeps the marker under when none is given.
const ValkeyKey = "dxlib-reset:environment-marker"

// Valkey keeps the marker as one key of a Valkey (or Redis) database.
type Valkey struct {
	Client *redis.Client
	// Key defaults to ValkeyKey.
	Key string
}

var _ Store = (*Valkey)(nil)

func (v *Valkey) key() string {
	if v.Key == "" {
		return ValkeyKey
	}
	return v.Key
}

// Describe names the server and the database number.
func (v *Valkey) Describe() string {
	o := v.Client.Options()
	return fmt.Sprintf("Valkey %s/%d", o.Addr, o.DB)
}

// Read returns the marker, nil when there is none.
func (v *Valkey) Read(ctx context.Context) (*Marker, error) {
	data, err := v.Client.Get(ctx, v.key()).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decode(data, v.Describe())
}

// HoldsData tells whether the database holds any other key.
func (v *Valkey) HoldsData(ctx context.Context) (bool, error) {
	n, err := v.Client.DBSize(ctx).Result()
	if err != nil {
		return false, err
	}
	own, err := v.Client.Exists(ctx, v.key()).Result()
	return n > own, err
}

// Create writes the first marker.
func (v *Valkey) Create(ctx context.Context, m Marker) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	ok, err := v.Client.SetNX(ctx, v.key(), data, 0).Result()
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s already has a marker; nothing was changed, run again", v.Describe())
	}
	return nil
}

// Change replaces the marker when it still names from, in one transaction.
func (v *Valkey) Change(ctx context.Context, from string, m Marker) error {
	if from == "" {
		return v.Create(ctx, m)
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return v.Client.Watch(ctx, func(tx *redis.Tx) error {
		now, err := tx.Get(ctx, v.key()).Bytes()
		if err != nil {
			return err
		}
		found, err := decode(now, v.Describe())
		if err != nil {
			return err
		}
		if found.Environment != from {
			return fmt.Errorf("the marker in %s is now %q, not %q; nothing was changed, run again", v.Describe(), found.Environment, from)
		}
		_, err = tx.TxPipelined(ctx, func(p redis.Pipeliner) error {
			p.Set(ctx, v.key(), data, 0)
			return nil
		})
		return err
	}, v.key())
}
