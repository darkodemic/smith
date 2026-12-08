package access

import (
	"context"
	"hash/fnv"
	"net"
	"strconv"

	"github.com/darkodemic/smith/internal/ops"
)

// LeaseStore records which loopback port belongs to which sandbox.
type LeaseStore interface {
	// Reserved returns the current port to sandbox mapping.
	Reserved(ctx context.Context) (map[int]string, error)
	// Reserve records a lease; it fails with conflict when the port is held
	// by another sandbox.
	Reserve(ctx context.Context, port int, sandboxID string) error
	// Release frees a lease held by the sandbox.
	Release(ctx context.Context, port int, sandboxID string) error
}

// MemoryLeaseStore is an in-memory LeaseStore for tests and the fake
// backend.
type MemoryLeaseStore struct {
	leases map[int]string
}

// NewMemoryLeaseStore creates an empty store.
func NewMemoryLeaseStore() *MemoryLeaseStore {
	return &MemoryLeaseStore{leases: map[int]string{}}
}

// Reserved implements LeaseStore.
func (s *MemoryLeaseStore) Reserved(context.Context) (map[int]string, error) {
	out := make(map[int]string, len(s.leases))
	for k, v := range s.leases {
		out[k] = v
	}
	return out, nil
}

// Reserve implements LeaseStore.
func (s *MemoryLeaseStore) Reserve(_ context.Context, port int, sandboxID string) error {
	if holder, ok := s.leases[port]; ok && holder != sandboxID {
		return ops.Newf(ops.CategoryConflict, "port %d is leased to another sandbox", port)
	}
	s.leases[port] = sandboxID
	return nil
}

// Release implements LeaseStore.
func (s *MemoryLeaseStore) Release(_ context.Context, port int, sandboxID string) error {
	if holder, ok := s.leases[port]; ok && holder == sandboxID {
		delete(s.leases, port)
	}
	return nil
}

// BindProbe reports whether a loopback port can currently be bound.
func BindProbe(port int) bool {
	l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return false
	}
	_ = l.Close()
	return true
}

// AllocatePort chooses a port for the sandbox: the preferred port when it is
// free or already leased to the same sandbox, otherwise the first free port
// scanning the pool from a position derived from the sandbox ID so that
// sandboxes spread out and a stale lease does not cause repeated collisions.
// The chosen port is reserved before it is returned.
func AllocatePort(ctx context.Context, store LeaseStore, pool [2]int, sandboxID string, preferred int, probe func(int) bool) (int, error) {
	if probe == nil {
		probe = BindProbe
	}
	reserved, err := store.Reserved(ctx)
	if err != nil {
		return 0, err
	}
	candidate := func(port int) bool {
		if port < pool[0] || port > pool[1] {
			return false
		}
		if holder, ok := reserved[port]; ok && holder != sandboxID {
			return false
		}
		return probe(port)
	}
	// Two sandboxes starting at once see the same snapshot and may both
	// pick the same free port; the store's reservation is the arbiter, and
	// the loser moves on to the next candidate instead of failing its start.
	reserve := func(port int) (bool, error) {
		err := store.Reserve(ctx, port, sandboxID)
		switch {
		case err == nil:
			return true, nil
		case ops.CategoryOf(err) == ops.CategoryConflict:
			reserved[port] = "another sandbox"
			return false, nil
		default:
			return false, err
		}
	}
	if preferred != 0 && candidate(preferred) {
		if ok, err := reserve(preferred); ok || err != nil {
			return preferred, err
		}
	}
	size := pool[1] - pool[0] + 1
	h := fnv.New32a()
	_, _ = h.Write([]byte(sandboxID))
	start := int(h.Sum32() % uint32(size)) //nolint:gosec // G115: the value is bounded before the conversion
	for i := 0; i < size; i++ {
		port := pool[0] + (start+i)%size
		if !candidate(port) {
			continue
		}
		if ok, err := reserve(port); ok || err != nil {
			return port, err
		}
	}
	return 0, ops.New(ops.CategoryPrecondition, "no free port in the access port pool").
		WithRemediation("stop unused sandboxes or widen access.host_port_pool")
}
