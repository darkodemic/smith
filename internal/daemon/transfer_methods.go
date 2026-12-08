package daemon

import (
	"context"

	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
)

// registerTransferMethods wires the file transfer record (ADR-0016 F1). The
// bytes of a transfer never pass through the daemon in this phase: the CLI
// moves them over SFTP through the sandbox's SSH alias and reports only the
// metadata here. Both operator roles may record, because a transfer from a
// laptop through `--remote` is the very case the record exists for.
func (d *Daemon) registerTransferMethods() {
	both := control.WithRoles(control.RoleOperator, control.RoleRemoteOperator)
	d.server.Handle(controlapi.MethodSandboxTransferRecord, func(ctx context.Context, call *control.Call) (any, error) {
		var p controlapi.SandboxTransferRecordParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		res, err := d.service.RecordTransfers(ctx, p)
		if err != nil {
			return nil, err
		}
		d.logger.Info("transfer recorded", "principal", uploadPrincipal(call), "sandbox", p.Name, "direction", p.Direction, "transport", p.Transport, "files", res.Recorded)
		return res, nil
	}, both)
}
