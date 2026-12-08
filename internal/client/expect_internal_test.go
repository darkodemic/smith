package client

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
)

// TestAnOlderDaemonsRefusalOfTheExpectationIsKnown: what a daemon from
// before ExpectRevision answers, decoding the parameters into its own type
// the way control.Call.Params does, is told apart from every other
// refusal of the parameters.
func TestAnOlderDaemonsRefusalOfTheExpectationIsKnown(t *testing.T) {
	type olderGrantParams struct {
		Name    string `json:"name"`
		Agent   string `json:"agent"`
		Alias   string `json:"alias"`
		Default bool   `json:"default,omitempty"`
	}
	refusal := func(params any, into any) error {
		data, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		err = dec.Decode(into)
		if err == nil {
			return nil
		}
		// The wording of control.Call.Params, carried to the client as the
		// error's message, and what Session.Call makes of it.
		answer := ops.Wrap(ops.CategoryInvalidInput, err, "invalid parameters for "+controlapi.MethodProjectAuthAllow+": "+err.Error()).AsAnswer()
		if skew := SkewError(controlapi.MethodProjectAuthAllow, answer); skew != nil {
			return skew
		}
		return answer
	}
	older := refusal(controlapi.ProjectGrantParams{Name: "p", Agent: "claude", Alias: "a", ExpectRevision: 3}, &olderGrantParams{})
	if older == nil || !unknownExpectField(controlapi.MethodProjectAuthAllow, older) {
		t.Fatalf("the refusal of an older daemon = %v", older)
	}
	// A daemon that knows the revision but not the profile, if one ever
	// existed, names the profile field.
	if older := refusal(map[string]any{"name": "p", "expect_profile_id": "x"}, &olderGrantParams{}); older == nil || !unknownExpectField(controlapi.MethodProjectAuthAllow, older) {
		t.Fatalf("the refusal of the profile field = %v", older)
	}
	if err := refusal(map[string]any{"name": "p", "other": 1}, &olderGrantParams{}); err == nil || unknownExpectField(controlapi.MethodProjectAuthAllow, err) {
		t.Fatalf("another unknown field = %v", err)
	}
	if unknownExpectField(controlapi.MethodProjectAuthAllow, ops.New(ops.CategoryPrecondition, "the running smithd does not know the parameter expect_revision of "+controlapi.MethodProjectAuthAllow)) {
		t.Fatal("the same words without the code were taken for the older daemon's")
	}
	if unknownExpectField(controlapi.MethodProjectSet, older) {
		t.Fatal("the refusal of another method's parameter was taken for this one's")
	}
	// The daemon of this tree knows the field.
	if err := refusal(controlapi.ProjectGrantParams{Name: "p", ExpectRevision: 3}, &controlapi.ProjectGrantParams{}); err != nil {
		t.Fatal(err)
	}
}
