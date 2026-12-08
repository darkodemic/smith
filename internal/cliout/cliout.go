// Package cliout renders command output for humans and machines. JSON output
// is a versioned envelope; text output passes every untrusted string through
// terminal sanitization so that sandbox names or agent output cannot inject
// escape sequences into the operator's terminal.
package cliout

import (
	"encoding/json"
	"io"

	"github.com/darkodemic/smith/internal/ops"
)

// Schema identifies the JSON envelope version. It only changes on
// incompatible envelope changes; payload kinds evolve independently.
const Schema = "smith.cli.v1"

// Envelope wraps every JSON response.
type Envelope struct {
	Schema string     `json:"schema"`
	Kind   string     `json:"kind"`
	Data   any        `json:"data,omitempty"`
	Error  *ops.Error `json:"error,omitempty"`
}

// WriteJSON writes a success envelope. encoding/json escapes control
// characters, so the output never carries raw terminal sequences.
func WriteJSON(w io.Writer, kind string, data any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(Envelope{Schema: Schema, Kind: kind, Data: data})
}

// WriteJSONError writes an error envelope.
func WriteJSONError(w io.Writer, err error) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(Envelope{Schema: Schema, Kind: "error", Error: ops.Coerce(err)})
}
