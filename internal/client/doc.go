// Package client is the client core of Smith (ADR-0041 D3): the flows of
// the `smith` command line without the command line. A front end (the CLI,
// the desktop application) collects the complete input of a flow, hands it
// to a function here with a Reporter, and renders the typed result.
//
// Three rules hold for every file in this package:
//
//   - nothing here asks a question or writes to a stream: a missing input is
//     an *ops.Error, progress goes to the Reporter;
//   - nothing here imports server-side code (internal/daemon,
//     internal/sandbox's service, the backends, internal/sessioninit): the
//     package has to build for a client on Windows and macOS, and a test in
//     this package lists the imports and fails on such a package;
//   - a flow that moved here exists only here: cmd/smith calls it and holds
//     no second copy.
package client
