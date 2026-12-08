// Package secrets stores credential bytes for auth profiles. The interface
// separates import and rotation from resolution for an authorized launch;
// listing values is deliberately impossible. Values travel as Secret, which
// refuses default JSON and text serialization so that a stray log or journal
// write prints a placeholder instead of the credential.
package secrets

import (
	"context"
	"errors"
	"regexp"
)

// MaxSecretBytes bounds one credential.
const MaxSecretBytes = 64 << 10

// refRE constrains references to a safe file-name alphabet.
var refRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// ValidRef reports whether ref is an acceptable secret reference.
func ValidRef(ref string) bool { return refRE.MatchString(ref) }

// Sentinel errors returned by every backend.
var (
	ErrNotFound       = errors.New("secret not found")
	ErrGenerationGone = errors.New("secret generation is no longer current")
	ErrInvalidRef     = errors.New("secret reference is not valid")
	ErrTooLarge       = errors.New("secret exceeds the size limit")
	ErrEmpty          = errors.New("secret is empty")
)

// Secret carries credential bytes. It never marshals to JSON or text.
type Secret struct {
	value []byte
}

// New wraps bytes; the caller should not retain the slice.
func New(b []byte) Secret {
	cp := make([]byte, len(b))
	copy(cp, b)
	return Secret{value: cp}
}

// Bytes exposes the credential to the one place that materializes a launch.
func (s Secret) Bytes() []byte { return s.value }

// Len is the credential length.
func (s Secret) Len() int { return len(s.value) }

// String implements fmt.Stringer with a placeholder.
func (s Secret) String() string { return "[REDACTED]" }

// GoString hides the value from %#v as well.
func (s Secret) GoString() string { return "secrets.Secret{[REDACTED]}" }

// MarshalJSON writes a placeholder, never the value.
func (s Secret) MarshalJSON() ([]byte, error) { return []byte(`"[REDACTED]"`), nil }

// MarshalText writes a placeholder, never the value.
func (s Secret) MarshalText() ([]byte, error) { return []byte("[REDACTED]"), nil }

// Store is the backend contract (handover chapter 8, ADR-0011).
type Store interface {
	// Import stores the first generation of a reference. An existing
	// reference is a conflict; use Replace to rotate.
	Import(ctx context.Context, ref string, value []byte) (generation int, err error)
	// Replace stores a new generation and retires the previous one.
	Replace(ctx context.Context, ref string, value []byte) (generation int, err error)
	// Resolve returns the value of exactly the given generation.
	Resolve(ctx context.Context, ref string, generation int) (Secret, error)
	// Current reports the current generation, ErrNotFound when absent.
	Current(ctx context.Context, ref string) (int, error)
	// Remove deletes every generation of a reference.
	Remove(ctx context.Context, ref string) error
	// Health checks the backend without touching values.
	Health(ctx context.Context) error
	// Kind names the backend for diagnostics.
	Kind() string
}

func validate(ref string, value []byte) error {
	if !ValidRef(ref) {
		return ErrInvalidRef
	}
	if len(value) == 0 {
		return ErrEmpty
	}
	if len(value) > MaxSecretBytes {
		return ErrTooLarge
	}
	return nil
}
