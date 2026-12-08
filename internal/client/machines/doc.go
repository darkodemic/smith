// Package machines keeps the operator's terminal clients in step with the
// daemon's sandboxes: the saved machines of the local herdr for the Herdr
// TUI sandboxes (ADR-0028) and the machines of the local hc for the
// herdr-core ones (ADR-0038 D8), and the managed ssh_config both resolve
// the sandbox aliases through. It is the engine behind `smith herdr sync`
// and the sync that follows every command which changes sandboxes; the CLI
// renders its report, the desktop application runs it after its actions.
//
// It is a flow of the client core (internal/client) in a package of its
// own, because it drives programs on the operator's device and links
// helper packages that are written for Unix only (internal/herdrmachines,
// internal/hcmachines). The core itself stays buildable for every client
// platform; a front end on a platform without these clients does not link
// this package.
//
// Like the core it asks nothing and prints nothing: Sync returns a Report.
package machines
