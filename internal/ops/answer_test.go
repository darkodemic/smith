package ops

import (
	"encoding/json"
	"errors"
	"testing"
)

// TestAnAnswerIsMarkedOnlyWhereItWasReceived: an error is an answer of the
// other end only when the receiving side marks it; the mark does not
// travel in the encoding, and an error that wraps an answer is not one.
func TestAnAnswerIsMarkedOnlyWhereItWasReceived(t *testing.T) {
	if IsAnswer(nil) || IsAnswer(errors.New("plain")) || IsAnswer(New(CategoryConflict, "made here")) {
		t.Fatal("an error that nobody marked counts as an answer")
	}
	got := New(CategoryBackend, "refused").AsAnswer()
	if !IsAnswer(got) {
		t.Fatal("a marked error is no answer")
	}
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Error
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if IsAnswer(&decoded) {
		t.Fatalf("the mark travelled in the encoding: %s", data)
	}
	if IsAnswer(Wrap(CategoryBackend, got, "the call failed")) {
		t.Fatal("an error that wraps an answer counts as the answer")
	}
}
