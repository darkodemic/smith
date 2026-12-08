package client

import (
	"context"
	"time"

	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
)

// The daemon's own maintenance, as a front end asks for it: what no
// sandbox refers to any more and its removal, the comparison of the
// registry with the backend, and the refresh of the sandbox image.

// GCItem is one resource of Smith's that no live sandbox refers to
// (sandbox.GCItem). Kind is runtime, helper, volume, port-lease, image,
// guest-image, tools-generation or docker-disk.
type GCItem struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	SandboxID string `json:"sandbox_id,omitempty"`
	Backend   string `json:"backend,omitempty"`
	Reason    string `json:"reason"`
	Removed   bool   `json:"removed,omitempty"`
	Error     string `json:"error,omitempty"`
}

// GCReport is what a collection would remove and, after it was applied,
// what it did (sandbox.GCReport). Kept are the images it saw and left,
// each with its reason.
type GCReport struct {
	Items    []GCItem `json:"items"`
	Kept     []GCItem `json:"kept,omitempty"`
	Applied  bool     `json:"applied"`
	Warnings []string `json:"warnings,omitempty"`
}

// CollectGarbage lists the resources no live sandbox refers to: runtimes
// and volumes of sandboxes that are gone, port leases, images a refresh
// built that nothing names. With apply the daemon removes what its own
// list holds at that moment.
func CollectGarbage(ctx context.Context, s *Session, apply bool) (*GCReport, error) {
	var out GCReport
	if err := s.Call(ctx, controlapi.MethodSystemGC, controlapi.GCParams{Apply: apply}, &out, nil, LifecycleTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

// SandboxReconcile is what a reconcile found for one sandbox
// (sandbox.SandboxReconcile).
type SandboxReconcile struct {
	SandboxID      string `json:"sandbox_id"`
	Name           string `json:"name"`
	Previous       string `json:"previous"`
	Observed       string `json:"observed"`
	RuntimeMissing bool   `json:"runtime_missing,omitempty"`
	AgentObserved  string `json:"agent_observed"`
	AccessObserved string `json:"access_observed,omitempty"`
}

// OrphanRuntime is a runtime of the backend that no sandbox of the
// registry owns (backend.RuntimeRef, which travels under its Go names).
type OrphanRuntime struct {
	ID        string `json:"ID"`
	SandboxID string `json:"SandboxID"`
	Backend   string `json:"Backend"`
}

// ReconcileReport is the comparison of the registry with the backend
// (sandbox.ReconcileReport): the state each sandbox was recorded in and
// the one that was observed, and what was cleared on the way.
type ReconcileReport struct {
	Sandboxes         []SandboxReconcile `json:"sandboxes"`
	Orphans           []OrphanRuntime    `json:"orphans,omitempty"`
	OperationsFailed  int                `json:"operations_failed"`
	LocksExpired      int                `json:"locks_expired"`
	EgressTokensSwept int                `json:"egress_tokens_swept,omitempty"`
}

// Reconcile has the daemon compare its registry with the backend and
// record what it observes: a sandbox whose runtime is gone is recorded as
// such, operations of a daemon that died are marked failed, locks nobody
// holds expire. Nothing is started, stopped or removed.
func Reconcile(ctx context.Context, s *Session) (*ReconcileReport, error) {
	var out ReconcileReport
	if err := s.Call(ctx, controlapi.MethodSystemReconcile, nil, &out, nil, LifecycleTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

// ImageRefreshTimeout bounds an image refresh: the daemon asks the
// official sources, downloads and verifies what is newer, and builds.
const ImageRefreshTimeout = 35 * time.Minute

// RefreshImage has the daemon refresh the agents in the sandbox image from
// their official sources, within what the image lock allows. With check
// nothing is built: the result says what a refresh would change. New
// sandboxes get a refreshed image; existing ones keep theirs until they
// are upgraded.
func RefreshImage(ctx context.Context, s *Session, check bool, progress func(control.Progress)) (*controlapi.ImageRefreshResult, error) {
	var out controlapi.ImageRefreshResult
	if err := s.Call(ctx, controlapi.MethodImageRefresh, controlapi.ImageRefreshParams{Check: check}, &out, progress, ImageRefreshTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}
