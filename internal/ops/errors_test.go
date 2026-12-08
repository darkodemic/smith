package ops

import (
	"errors"
	"fmt"
	"testing"
)

func TestErrorRendering(t *testing.T) {
	e := New(CategoryPolicy, "privileged mode is not allowed").
		WithRemediation("remove privileged from the request").
		WithOperation("op-123")
	want := "policy_denied: privileged mode is not allowed (remediation: remove privileged from the request) [operation op-123]"
	if got := e.Error(); got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}

func TestWrapKeepsCause(t *testing.T) {
	cause := errors.New("connection refused")
	e := Wrap(CategoryBackend, cause, "docker daemon unreachable")
	if !errors.Is(e, cause) {
		t.Fatal("wrapped cause must be reachable through errors.Is")
	}
	wrapped := fmt.Errorf("outer: %w", e)
	got, ok := As(wrapped)
	if !ok || got.Category != CategoryBackend {
		t.Fatalf("As() = %v, %v; want backend error", got, ok)
	}
}

func TestCategoryOf(t *testing.T) {
	if got := CategoryOf(nil); got != "" {
		t.Fatalf("CategoryOf(nil) = %q, want empty", got)
	}
	if got := CategoryOf(errors.New("plain")); got != CategoryInternal {
		t.Fatalf("CategoryOf(plain) = %q, want internal", got)
	}
	if got := CategoryOf(New(CategoryTimeout, "slow")); got != CategoryTimeout {
		t.Fatalf("CategoryOf(timeout) = %q", got)
	}
}

func TestExitCodesAreStableAndNonZero(t *testing.T) {
	seen := map[int]Category{}
	for _, c := range []Category{CategoryInvalidInput, CategoryNotFound, CategoryConflict, CategoryUnauthorized,
		CategoryPolicy, CategoryUnsupported, CategoryPrecondition, CategoryBackend, CategoryTimeout, CategoryInternal} {
		code := c.ExitCode()
		if code == 0 {
			t.Fatalf("%s maps to exit code 0", c)
		}
		if prev, dup := seen[code]; dup {
			t.Fatalf("%s and %s share exit code %d", c, prev, code)
		}
		seen[code] = c
	}
}

func TestCoerce(t *testing.T) {
	if Coerce(nil) != nil {
		t.Fatal("Coerce(nil) must be nil")
	}
	plain := errors.New("boom")
	c := Coerce(plain)
	if c.Category != CategoryInternal || !errors.Is(c, plain) {
		t.Fatalf("Coerce(plain) = %+v", c)
	}
	structured := New(CategoryNotFound, "missing")
	if Coerce(structured) != structured {
		t.Fatal("Coerce must return structured errors unchanged")
	}
}

func TestAsRejectsTypedNil(t *testing.T) {
	// A helper that returns Coerce(nil) as an error hands the caller a
	// non-nil interface holding a nil pointer; treating it as structured
	// would panic on the next WithOperation.
	var typed *Error
	var err error = typed
	if e, ok := As(err); ok || e != nil {
		t.Fatalf("As on a typed nil = %v %v", e, ok)
	}
	if got := CategoryOf(err); got != CategoryInternal {
		t.Fatalf("CategoryOf on a typed nil = %q", got)
	}
	if c := Coerce(err); c == nil || c.Category != CategoryInternal {
		t.Fatalf("Coerce on a typed nil = %+v", c)
	}
}
