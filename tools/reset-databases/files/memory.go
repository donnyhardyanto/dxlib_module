package files

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"
)

// Memory is a Store in memory, for tests.
type Memory struct {
	Name    string
	mu      sync.Mutex
	objects map[string][]byte
	times   map[string]time.Time
	// Ops records every Put and Delete as "put key" or "delete key".
	Ops []string
}

var _ Store = (*Memory)(nil)

// Describe names the store.
func (m *Memory) Describe() string { return "memory store " + m.Name }

// Set stores an object without recording it in Ops.
func (m *Memory) Set(key string, data []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.objects == nil {
		m.objects, m.times = map[string][]byte{}, map[string]time.Time{}
	}
	m.objects[key] = append([]byte(nil), data...)
	m.times[key] = time.Now()
}

// Get returns an object's content.
func (m *Memory) Get(key string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objects[key]
	return b, ok
}

// List returns the objects under the prefix.
func (m *Memory) List(_ context.Context, prefix string) ([]Object, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Object
	for k, v := range m.objects {
		if strings.HasPrefix(k, prefix) {
			sum := md5.Sum(v)
			out = append(out, Object{Key: k, Size: int64(len(v)), ETag: hex.EncodeToString(sum[:]), LastModified: m.times[k]})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// Open returns an object's content.
func (m *Memory) Open(_ context.Context, key string) (io.ReadCloser, error) {
	b, ok := m.Get(key)
	if !ok {
		return nil, fmt.Errorf("no object %s in %s", key, m.Describe())
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

// Put stores the reader's bytes; nothing is stored when reading fails.
func (m *Memory) Put(_ context.Context, key string, r io.Reader, _ Entry) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	m.Set(key, b)
	m.mu.Lock()
	m.Ops = append(m.Ops, "put "+key)
	m.mu.Unlock()
	return nil
}

// Delete removes an object.
func (m *Memory) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, key)
	m.Ops = append(m.Ops, "delete "+key)
	return nil
}
