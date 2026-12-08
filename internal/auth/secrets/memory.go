package secrets

import (
	"context"
	"errors"
	"sync"
)

// Memory is the in-process backend for tests.
type Memory struct {
	mu   sync.Mutex
	gens map[string]int
	vals map[string][]byte
}

// NewMemory returns an empty memory store.
func NewMemory() *Memory { return &Memory{gens: map[string]int{}, vals: map[string][]byte{}} }

// Kind implements Store.
func (m *Memory) Kind() string { return "memory" }

// Import implements Store.
func (m *Memory) Import(_ context.Context, ref string, value []byte) (int, error) {
	if err := validate(ref, value); err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.gens[ref]; ok {
		return 0, errors.New("secret reference already exists")
	}
	m.gens[ref] = 1
	m.vals[ref] = append([]byte(nil), value...)
	return 1, nil
}

// Replace implements Store.
func (m *Memory) Replace(_ context.Context, ref string, value []byte) (int, error) {
	if err := validate(ref, value); err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	gen, ok := m.gens[ref]
	if !ok {
		return 0, ErrNotFound
	}
	m.gens[ref] = gen + 1
	m.vals[ref] = append([]byte(nil), value...)
	return gen + 1, nil
}

// Resolve implements Store.
func (m *Memory) Resolve(_ context.Context, ref string, generation int) (Secret, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	gen, ok := m.gens[ref]
	if !ok {
		return Secret{}, ErrNotFound
	}
	if gen != generation {
		return Secret{}, ErrGenerationGone
	}
	return New(m.vals[ref]), nil
}

// Current implements Store.
func (m *Memory) Current(_ context.Context, ref string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	gen, ok := m.gens[ref]
	if !ok {
		return 0, ErrNotFound
	}
	return gen, nil
}

// Remove implements Store.
func (m *Memory) Remove(_ context.Context, ref string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.gens, ref)
	delete(m.vals, ref)
	return nil
}

// Health implements Store.
func (m *Memory) Health(context.Context) error { return nil }

var _ Store = (*Memory)(nil)
