package sandbox

import (
	"context"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
	"github.com/darkodemic/smith/internal/transfer"
)

// inspectTransferLimit is how many recent transfers Inspect carries.
const inspectTransferLimit = 20

var sha256HexRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// RecordTransfers stores the metadata of a finished transfer (ADR-0016). The
// bytes never come through the daemon: for a running interactive sandbox
// they went over SFTP through the sandbox's own SSH endpoint, so this is an
// audit record, not a lifecycle operation. It takes no sandbox lock and is
// not journaled; every field is validated again here, because the registry
// is the authority on what it holds.
func (s *Service) RecordTransfers(ctx context.Context, p controlapi.SandboxTransferRecordParams) (*controlapi.SandboxTransferRecordResult, error) {
	sess, err := s.sandboxByName(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	if p.Direction != controlapi.TransferDirectionPut && p.Direction != controlapi.TransferDirectionGet {
		return nil, ops.New(ops.CategoryInvalidInput, "transfer direction must be put or get")
	}
	if p.Transport != controlapi.TransferTransportSSH && p.Transport != controlapi.TransferTransportControl {
		return nil, ops.New(ops.CategoryInvalidInput, "transfer transport must be ssh or control")
	}
	if len(p.Items) == 0 {
		return nil, ops.New(ops.CategoryInvalidInput, "a transfer record needs at least one item")
	}
	if len(p.Items) > controlapi.MaxTransferItems {
		return nil, ops.Newf(ops.CategoryInvalidInput, "a transfer record carries at most %d items", controlapi.MaxTransferItems)
	}
	now := s.now()
	rows := make([]*store.SandboxTransfer, 0, len(p.Items))
	ids := make([]string, 0, len(p.Items))
	for _, it := range p.Items {
		rp, err := transfer.ResolveRemote(it.RemotePath)
		if err != nil {
			return nil, err
		}
		if rp.Path != it.RemotePath || rp.IsRoot() {
			return nil, ops.New(ops.CategoryInvalidInput, "transfer remote path must be a clean absolute file path: "+it.RemotePath)
		}
		if err := validLocalName(it.LocalName); err != nil {
			return nil, err
		}
		if it.Bytes < 0 {
			return nil, ops.New(ops.CategoryInvalidInput, "transfer size must not be negative")
		}
		if !sha256HexRE.MatchString(it.SHA256) {
			return nil, ops.New(ops.CategoryInvalidInput, "transfer sha256 must be 64 lowercase hex digits")
		}
		id := uuid.NewString()
		ids = append(ids, id)
		rows = append(rows, &store.SandboxTransfer{
			ID: id, SandboxID: sess.ID, Direction: p.Direction, RemotePath: it.RemotePath, LocalName: it.LocalName,
			Bytes: it.Bytes, SHA256: it.SHA256, Transport: p.Transport, CreatedAt: now,
		})
	}
	if err := s.store.InsertSandboxTransfers(ctx, rows); err != nil {
		return nil, err
	}
	return &controlapi.SandboxTransferRecordResult{SandboxID: sess.ID, Recorded: len(rows), IDs: ids}, nil
}

// validLocalName accepts a base name only: no path separators, no `.` or
// `..`, nothing longer than a filesystem allows. Host paths stay on the host.
func validLocalName(name string) error {
	switch {
	case name == "", name == ".", name == "..":
		return ops.New(ops.CategoryInvalidInput, "transfer local name must be a file name")
	case strings.ContainsAny(name, "/\x00"), len(name) > 255:
		return ops.New(ops.CategoryInvalidInput, "transfer local name must be a base name without path separators: "+name)
	}
	return transfer.CheckPathText(name)
}

// transfers loads the recent transfer records of a sandbox for Inspect.
func (s *Service) transfers(ctx context.Context, sandboxID string) ([]*store.SandboxTransfer, error) {
	return s.store.ListSandboxTransfers(ctx, sandboxID, inspectTransferLimit)
}
