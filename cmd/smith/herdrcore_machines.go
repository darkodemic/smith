package main

import (
	"context"
	"os"

	"github.com/darkodemic/smith/internal/client/machines"

	"github.com/darkodemic/smith/internal/doctor"
	"github.com/darkodemic/smith/internal/hcmachines"
	"github.com/darkodemic/smith/internal/ops"
)

// herdr-core machines (ADR-0038 D8). The engine is in the client core
// (internal/client/machines, hc.go); this file keeps the names the commands
// and the tests use, the wording of its changes, and the doctor's view.

func herdrCoreRecordPath() string { return machines.CoreRecordPath() }

// herdrCoreCLI finds the local hc that the sync drives, and its version; ok
// is false without one. Tests replace it, so that no test reaches the
// operator's own hc.
var herdrCoreCLI = machines.LocalHC

func loadHerdrCoreRecord() (*hcmachines.Record, string, error) { return machines.LoadCoreRecord() }

func saveHerdrCoreRecord(rec *hcmachines.Record, path string) error {
	return machines.SaveCoreRecord(rec, path)
}

type herdrCoreSyncReport = machines.CoreReport

func herdrCoreActionText(act hcmachines.Action) string { return machines.CoreActionText(act) }

// herdrCoreOwned finds the local hc and the machines of it that Smith added
// on this device (see machines.Env.CoreOwned).
func herdrCoreOwned(ctx context.Context) (cli hcmachines.CLI, list []hcmachines.Machine, rec *hcmachines.Record, recPath string) {
	return localMachinesEnv().CoreOwned(ctx)
}

// removeHerdrCoreMachines deletes the given machines from the local hc, for
// `smith herdr off` and the client uninstall.
func removeHerdrCoreMachines(ctx context.Context, cli hcmachines.CLI, list []hcmachines.Machine, rec *hcmachines.Record) *herdrCoreSyncReport {
	return machines.RemoveCore(ctx, cli, list, rec)
}

// herdrCoreDoctor is the state of the herdr-core half for `smith doctor`,
// nil when the doctor runs as root or there is no local hc. It reads the
// record and never calls `hc machine`, which would start the operator's
// core.
func herdrCoreDoctor() *doctor.HerdrCoreMachines {
	if os.Geteuid() == 0 {
		return nil
	}
	_, version, ok := herdrCoreCLI()
	if !ok {
		return nil
	}
	h := &doctor.HerdrCoreMachines{Version: version, On: herdrSyncOn()}
	if !h.On {
		return h
	}
	if err := requireHerdrInclude(); err != nil {
		e := ops.Coerce(err)
		h.Problem, h.Remediation = e.Message, e.Remediation
		return h
	}
	rec, _, err := loadHerdrCoreRecord()
	if err != nil {
		e := ops.Coerce(err)
		h.Problem, h.Remediation = e.Message, e.Remediation
		return h
	}
	h.Machines, h.Declined = len(rec.Machines), len(rec.Declined)
	return h
}
