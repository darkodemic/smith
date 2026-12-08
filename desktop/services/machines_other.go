//go:build !unix

package services

import (
	"context"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/ops"
)

// The machine sync and the record of local folders are Unix code
// (internal/client/machines, internal/localrepo). A client on another
// platform has neither herdr nor a sandbox made from a local folder.

func syncsMachines(string) bool { return false }

func syncMachines(context.Context, *client.Session, string) []string { return nil }

func refuseLocalWork(_, _ string, _ bool, _, _ string) error { return nil }

func localRecord(string) (checkouts, folders []string, ok bool) { return nil, nil, false }

func syncRemote(context.Context, *client.Session, string) (RemoteSyncResult, error) {
	return RemoteSyncResult{}, ops.New(ops.CategoryUnsupported, "the managed SSH configuration of sandboxes is not written on this platform yet")
}
