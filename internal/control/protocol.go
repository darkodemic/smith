// Package control implements the smithd control channel: newline-delimited
// JSON requests and responses over a Unix socket authenticated with
// SO_PEERCRED, or over a stdio pair when relayed through the SSH forced
// command. Authorization is decided server-side from the peer credentials;
// nothing the client sends about itself is trusted.
package control

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/darkodemic/smith/internal/ops"
)

// ProtocolVersion is bumped on incompatible changes to the framing or the
// envelope. Method payloads carry their own compatibility rules.
const ProtocolVersion = 1

// MaxLineBytes bounds one request or response line.
const MaxLineBytes = 1 << 20

// Role is the authorization role derived from peer credentials.
type Role string

// Roles. The runtime account itself never acts as a client.
const (
	// RoleOperator is a local operator connected through the control group.
	RoleOperator Role = "operator"
	// RoleRemoteOperator is the smith-operator account behind the SSH relay.
	// It can manage sandboxes but cannot change host setup.
	RoleRemoteOperator Role = "remote_operator"
)

// Principal is the authenticated caller.
type Principal struct {
	UID  uint32 `json:"uid"`
	GID  uint32 `json:"gid"`
	PID  int32  `json:"pid"`
	Role Role   `json:"role"`
}

// Request is one client message.
type Request struct {
	ID             string          `json:"id"`
	Protocol       int             `json:"protocol"`
	Method         string          `json:"method"`
	Params         json.RawMessage `json:"params,omitempty"`
	IdempotencyKey string          `json:"idempotency_key,omitempty"`
}

// ResponseType distinguishes streamed progress from the final answer.
type ResponseType string

// Response types.
const (
	TypeProgress ResponseType = "progress"
	TypeResult   ResponseType = "result"
	TypeError    ResponseType = "error"
)

// Progress is an intermediate update for a long-running request.
type Progress struct {
	OperationID string `json:"operation_id,omitempty"`
	Stage       string `json:"stage"`
	Message     string `json:"message,omitempty"`
	Percent     int    `json:"percent,omitempty"`
}

// Response is one server message. Exactly one of Result, Progress or Error is
// set depending on Type.
type Response struct {
	ID       string          `json:"id"`
	Type     ResponseType    `json:"type"`
	Result   json.RawMessage `json:"result,omitempty"`
	Progress *Progress       `json:"progress,omitempty"`
	Error    *ops.Error      `json:"error,omitempty"`
}

// Call is what a handler receives: the authenticated principal, the raw
// parameters and a way to emit progress.
type Call struct {
	Principal      Principal
	Method         string
	RequestID      string
	IdempotencyKey string
	// Sensitive is set for methods registered with Sensitive(): the
	// parameters carry secrets and must not be logged or journalled.
	Sensitive bool
	params    json.RawMessage
	progress  func(Progress) error
}

// Params decodes the request parameters into v. Unknown fields are rejected
// so that a newer client cannot silently pass options an older daemon
// ignores.
func (c *Call) Params(v any) error {
	if len(c.params) == 0 {
		c.params = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytesReader(c.params))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return ops.Wrap(ops.CategoryInvalidInput, err, "invalid parameters for "+c.Method+": "+err.Error())
	}
	return nil
}

// RawParams returns the undecoded parameters.
func (c *Call) RawParams() json.RawMessage { return c.params }

// Progress sends an intermediate update to the client. Errors are returned
// so that a handler can stop work when the client went away.
func (c *Call) Progress(p Progress) error {
	if c.progress == nil {
		return nil
	}
	return c.progress(p)
}

// Handler processes one call and returns a JSON-serializable result.
type Handler func(ctx context.Context, call *Call) (any, error)

// SocketPath extracts the filesystem path from a configured control
// endpoint ("unix:///run/smith/control.sock"). It lives here, next to Dial
// and ListenUnix, so that a client can name the socket without importing
// the daemon.
func SocketPath(endpoint string) string {
	return strings.TrimPrefix(endpoint, "unix://")
}
