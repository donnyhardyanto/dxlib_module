package oidc_sign_in

import (
	"context"
	"sync"
)

// MemoryUser is a user of a MemoryStore.
type MemoryUser struct {
	UUID        string
	Email       string
	Active      bool
	HasPassword bool
}

// MemoryIdentity is a link of a MemoryStore.
type MemoryIdentity struct {
	ProviderID   int64
	UserUUID     string
	Subject      string
	Organization string
	Removed      bool
}

// MemoryStore is an IdentityStore in memory, for tests. Fill its fields before use.
type MemoryStore struct {
	mu         sync.Mutex
	Providers  []Provider
	Users      []MemoryUser
	Identities []MemoryIdentity
	// Fail, when set, is returned by every method.
	Fail error
}

var _ IdentityStore = (*MemoryStore)(nil)

// Provider returns the provider with this name.
func (m *MemoryStore) Provider(_ context.Context, nameID string) (Provider, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return Provider{}, m.Fail
	}
	for _, p := range m.Providers {
		if p.NameID == nameID {
			return p, nil
		}
	}
	return Provider{}, ErrUnknownProvider
}

// ByIdentity returns the user linked to the subject at the provider.
func (m *MemoryStore) ByIdentity(_ context.Context, p Provider, subject string) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return User{}, m.Fail
	}
	for _, i := range m.Identities {
		if i.ProviderID != p.ID || i.Subject != subject || i.Removed {
			continue
		}
		for _, u := range m.Users {
			if u.UUID == i.UserUUID && u.Active {
				return User{UUID: u.UUID}, nil
			}
		}
		return User{UUID: i.UserUUID}, ErrNotActive
	}
	return User{}, ErrUnknownUser
}

// LinkByEmail links the one user with the address to the subject. allow must not call the store.
func (m *MemoryStore) LinkByEmail(_ context.Context, p Provider, l Link, allow func(User) error) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return User{}, m.Fail
	}
	var found []MemoryUser
	for _, u := range m.Users {
		if asciiLower(u.Email) == asciiLower(l.Email) {
			found = append(found, u)
		}
	}
	switch len(found) {
	case 0:
		return User{}, ErrUnknownUser
	case 1:
	default:
		return User{}, ErrEmailNotUnique
	}
	u := User{UUID: found[0].UUID, HasPassword: found[0].HasPassword}
	if !found[0].Active {
		return u, ErrNotActive
	}
	var links []linkState
	for _, i := range m.Identities {
		if x := (linkState{i.UserUUID == u.UUID, i.Subject == l.Subject, i.Removed}); i.ProviderID == p.ID && (x.sameUser || x.sameSubject) {
			links = append(links, x)
		}
	}
	if linked, refusal := judgeLinks(links); linked || refusal != nil {
		return u, refusal
	}
	if err := allow(u); err != nil {
		return u, err
	}
	m.Identities = append(m.Identities, MemoryIdentity{ProviderID: p.ID, UserUUID: u.UUID, Subject: l.Subject, Organization: l.Organization})
	return u, nil
}
