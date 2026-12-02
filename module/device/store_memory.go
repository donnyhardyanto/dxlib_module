package device

import (
	"context"
	"sort"
	"sync"
	"time"
)

// MemoryStore is a Registry in memory, for tests.
type MemoryStore struct {
	mu      sync.Mutex
	devices map[string]Device
}

var _ Registry = (*MemoryStore)(nil)

func clone(d Device) Device {
	d.PublicKey = append([]byte(nil), d.PublicKey...)
	if d.AttestationDetail != nil {
		m := make(map[string]string, len(d.AttestationDetail))
		for k, v := range d.AttestationDetail {
			m[k] = v
		}
		d.AttestationDetail = m
	}
	return d
}

// Add stores a new device.
func (s *MemoryStore) Add(_ context.Context, d Device, maxPerUser int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.devices == nil {
		s.devices = map[string]Device{}
	}
	held := 0
	for _, x := range s.devices {
		if x.ID == d.ID || x.KeyID == d.KeyID {
			return ErrDuplicate
		}
		if x.UserUUID == d.UserUUID && x.Status != Revoked {
			held++
		}
	}
	if maxPerUser > 0 && held >= maxPerUser {
		return ErrTooMany
	}
	s.devices[d.ID] = clone(d)
	return nil
}

// ByID returns a device.
func (s *MemoryStore) ByID(_ context.Context, id string) (*Device, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.devices[id]
	if !ok {
		return nil, ErrNotFound
	}
	c := clone(d)
	return &c, nil
}

// ByUser returns the user's devices, oldest first.
func (s *MemoryStore) ByUser(_ context.Context, userUUID string) ([]Device, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Device
	for _, d := range s.devices {
		if d.UserUUID == userUUID {
			out = append(out, clone(d))
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].EnrolledAt.Equal(out[j].EnrolledAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].EnrolledAt.Before(out[j].EnrolledAt)
	})
	return out, nil
}

// SetVerified makes a device active.
func (s *MemoryStore) SetVerified(_ context.Context, userUUID, id, method, by string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.devices[id]
	if !ok || d.UserUUID != userUUID {
		return ErrNotFound
	}
	if d.Status == Revoked {
		return ErrRevoked
	}
	d.Status, d.VerifiedMethod, d.VerifiedBy, d.VerifiedAt = Active, method, by, at
	s.devices[id] = d
	return nil
}

// SetRevoked revokes a device.
func (s *MemoryStore) SetRevoked(_ context.Context, userUUID, id, by, reason string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.devices[id]
	if !ok || d.UserUUID != userUUID {
		return ErrNotFound
	}
	if d.Status == Revoked {
		return nil
	}
	d.Status, d.RevokedBy, d.RevokeReason, d.RevokedAt = Revoked, by, reason, at
	s.devices[id] = d
	return nil
}

// Touch records a token issue.
func (s *MemoryStore) Touch(_ context.Context, id string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.devices[id]
	if !ok {
		return ErrNotFound
	}
	d.LastSeenAt = at
	s.devices[id] = d
	return nil
}
