package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"runtime/debug"
	"sync"
	"time"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// ---- operation runner -------------------------------------------------------

type opFunc func(ctx context.Context, op *store.Operation) (any, error)

// run journals and serializes one operation. A repeated idempotency key
// returns the recorded outcome without touching the backend again.
func (s *Service) run(ctx context.Context, oc OpContext, kind, sandboxID string, request any, out any, fn opFunc) error {
	if oc.Sensitive {
		request = map[string]any{"redacted": "sensitive"}
	}
	reqJSON, err := json.Marshal(request)
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "request is not serializable")
	}
	if oc.IdempotencyKey != "" {
		prev, err := s.store.GetOperationByKey(ctx, oc.IdempotencyKey)
		switch {
		case err == nil:
			if prev.Kind != kind || (prev.SandboxID != sandboxID && kind != "create") {
				return ops.Newf(ops.CategoryConflict, "idempotency key was already used for a %s operation on another sandbox", prev.Kind).
					WithRemediation("use a fresh idempotency key for every distinct request").WithOperation(prev.ID)
			}
			// A create has no sandbox id to compare yet; the request itself
			// must match, or a reused key would hand back another
			// sandbox's result as if it were this one's.
			if kind == "create" && !oc.Sensitive && len(prev.Request) > 0 && !bytes.Equal(prev.Request, reqJSON) {
				return ops.New(ops.CategoryConflict, "idempotency key was already used for a different create request").
					WithRemediation("use a fresh idempotency key for every distinct request").WithOperation(prev.ID)
			}
			return replay(prev, out)
		case ops.CategoryOf(err) != ops.CategoryNotFound:
			return err
		}
	}
	if !oc.Deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, oc.Deadline)
		defer cancel()
	}
	now := s.now()
	op := &store.Operation{ID: s.newID(), Kind: kind, SandboxID: sandboxID, Principal: oc.Principal, IdempotencyKey: oc.IdempotencyKey,
		State: store.OpQueued, Request: reqJSON, CreatedAt: now, UpdatedAt: now}
	if !oc.Deadline.IsZero() {
		d := oc.Deadline
		op.Deadline = &d
	}
	if err := s.store.CreateOperation(ctx, op); err != nil {
		if ops.CategoryOf(err) == ops.CategoryConflict && oc.IdempotencyKey != "" {
			if prev, gerr := s.store.GetOperationByKey(ctx, oc.IdempotencyKey); gerr == nil {
				return replay(prev, out)
			}
		}
		return err
	}
	unlock, err := s.lock(ctx, sandboxID, op.ID)
	if err != nil {
		s.finish(ctx, op, nil, err)
		return ops.Coerce(err).WithOperation(op.ID)
	}
	defer unlock()
	_ = s.store.UpdateOperation(ctx, op.ID, store.OpRunning, nil, nil, s.now())
	result, err := s.runGuarded(ctx, op, kind, fn)
	if err != nil {
		e := ops.Coerce(err).WithOperation(op.ID)
		s.finish(ctx, op, nil, e)
		return e
	}
	resJSON, merr := json.Marshal(result)
	if merr != nil {
		e := ops.Wrap(ops.CategoryInternal, merr, "result is not serializable").WithOperation(op.ID)
		s.finish(ctx, op, nil, e)
		return e
	}
	s.finish(ctx, op, resJSON, nil)
	if out != nil && len(resJSON) > 0 {
		return json.Unmarshal(resJSON, out)
	}
	return nil
}

// runGuarded runs the operation body and turns a panic in it into the
// operation's failure. The control server recovers panics too, but by then
// the journal would say "running" until the next daemon start, and a retry
// with the same idempotency key would be refused as still in progress.
func (s *Service) runGuarded(ctx context.Context, op *store.Operation, kind string, fn opFunc) (result any, err error) {
	defer func() {
		if r := recover(); r != nil {
			s.log.Error("operation panicked", "kind", kind, "operation", op.ID, "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
			result, err = nil, ops.Newf(ops.CategoryInternal, "operation %s failed with an internal error (%v)", kind, r).
				WithRemediation("the daemon log carries the stack; inspect the sandbox and retry")
		}
	}()
	return fn(ctx, op)
}

func (s *Service) finish(ctx context.Context, op *store.Operation, result json.RawMessage, err error) {
	// A cancelled or expired request context must not leave the operation
	// journalled as running forever.
	ctx = context.WithoutCancel(ctx)
	if err != nil {
		errJSON, _ := json.Marshal(ops.Coerce(err))
		_ = s.store.UpdateOperation(ctx, op.ID, store.OpFailed, nil, errJSON, s.now())
		return
	}
	_ = s.store.UpdateOperation(ctx, op.ID, store.OpSucceeded, result, nil, s.now())
}

func replay(prev *store.Operation, out any) error {
	switch prev.State {
	case store.OpSucceeded:
		if out != nil && len(prev.Result) > 0 {
			return json.Unmarshal(prev.Result, out)
		}
		return nil
	case store.OpFailed:
		var e ops.Error
		if len(prev.Error) > 0 && json.Unmarshal(prev.Error, &e) == nil && e.Category != "" {
			if e.OperationID == "" {
				e.OperationID = prev.ID
			}
			return &e
		}
		return ops.New(ops.CategoryInternal, "operation failed earlier without a recorded error").WithOperation(prev.ID)
	default:
		return ops.Newf(ops.CategoryConflict, "operation %s with this idempotency key is still %s", prev.ID, prev.State).
			WithRemediation("wait for the operation to finish and query its result").WithOperation(prev.ID)
	}
}

// lockGrace is how long an operation waits for the in-process lock of a
// sandbox before it reports another operation in progress. A report of the
// agent holds that lock for a few registry writes (adoptReport), which must
// not fail an operation.
const lockGrace = 200 * time.Millisecond

func tryLockFor(ctx context.Context, mu *sync.Mutex, grace time.Duration) bool {
	for deadline := time.Now().Add(grace); ; {
		if mu.TryLock() {
			return true
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// lock takes the in-process and persisted per-sandbox locks.
func (s *Service) lock(ctx context.Context, sandboxID, opID string) (func(), error) {
	v, _ := s.locks.LoadOrStore(sandboxID, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	if !tryLockFor(ctx, mu, lockGrace) {
		return nil, ops.Newf(ops.CategoryConflict, "another operation is in progress on sandbox %s", sandboxID).
			WithRemediation("retry once the running operation has finished")
	}
	holder := s.holder + "/" + opID
	if err := s.store.AcquireLock(ctx, sandboxID, holder, s.now(), s.lockTTL); err != nil {
		mu.Unlock()
		return nil, err
	}
	return func() {
		_ = s.store.ReleaseLock(context.Background(), sandboxID, holder)
		mu.Unlock()
	}, nil
}
