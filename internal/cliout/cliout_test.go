package cliout

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/darkodemic/smith/internal/ops"
)

func TestWriteJSONEnvelope(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteJSON(&buf, "sandboxes", []string{"demo\x1b[31m"}); err != nil {
		t.Fatal(err)
	}
	var env Envelope
	if err := json.Unmarshal(buf.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Schema != Schema || env.Kind != "sandboxes" || env.Error != nil {
		t.Fatalf("envelope = %+v", env)
	}
	if bytes.Contains(buf.Bytes(), []byte{0x1b}) {
		t.Fatal("raw escape byte leaked into JSON output")
	}
}

func TestWriteJSONError(t *testing.T) {
	var buf bytes.Buffer
	err := ops.New(ops.CategoryPolicy, "denied").WithRemediation("do not").WithOperation("op-1")
	if err := WriteJSONError(&buf, err); err != nil {
		t.Fatal(err)
	}
	var env Envelope
	if err := json.Unmarshal(buf.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Kind != "error" || env.Error == nil || env.Error.Category != ops.CategoryPolicy || env.Error.OperationID != "op-1" {
		t.Fatalf("envelope = %+v", env)
	}
}
