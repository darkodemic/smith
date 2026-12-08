package engine

import (
	"github.com/darkodemic/smith/internal/ops"
)

// wrapBackend wraps a low-level failure as a backend error with context.
func wrapBackend(err error, context string) error {
	return ops.Wrap(ops.CategoryBackend, err, context+": "+err.Error())
}

func newBackendError(msg string) error {
	return ops.New(ops.CategoryBackend, msg)
}
