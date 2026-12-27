package claude

import (
	"encoding/json"
	"testing"

	"github.com/darkodemic/smith/internal/agent"
)

func TestEventSettingsJoinTheHooksAndWrapTheStatusline(t *testing.T) {
	a := &Adapter{}
	snap := map[string]any{
		"hooks":      map[string]any{"Stop": []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "operator-stop"}}}}},
		"statusLine": map[string]any{"type": "command", "command": "~/.claude/statusline.sh", "padding": float64(0)},
	}
	inner := a.EventSettings(agent.Spec{EventsCommand: "/home/dev/.smith/bin/smith-event"}, snap)
	if inner != "~/.claude/statusline.sh" {
		t.Fatalf("inner = %q", inner)
	}
	b, _ := json.Marshal(snap)
	var got struct {
		Hooks map[string][]struct {
			Hooks []struct{ Type, Command string } `json:"hooks"`
		} `json:"hooks"`
		StatusLine map[string]any `json:"statusLine"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Hooks["Stop"]) != 2 || got.Hooks["Stop"][0].Hooks[0].Command != "operator-stop" || got.Hooks["Stop"][1].Hooks[0].Command != "/home/dev/.smith/bin/smith-event hook" {
		t.Fatalf("Stop hooks = %+v", got.Hooks["Stop"])
	}
	for _, ev := range []string{"SessionStart", "StopFailure", "UserPromptSubmit"} {
		if len(got.Hooks[ev]) != 1 || got.Hooks[ev][0].Hooks[0].Command != "/home/dev/.smith/bin/smith-event hook" {
			t.Fatalf("%s hooks = %+v", ev, got.Hooks[ev])
		}
	}
	if got.StatusLine["command"] != "/home/dev/.smith/bin/smith-event statusline" || got.StatusLine["padding"] != float64(0) {
		t.Fatalf("statusLine = %v", got.StatusLine)
	}
	// Without a statusline of its own the helper runs alone; without the
	// helper nothing changes.
	empty := map[string]any{}
	if inner := a.EventSettings(agent.Spec{EventsCommand: "/h/smith-event"}, empty); inner != "" || empty["statusLine"] == nil {
		t.Fatalf("no statusline: %q %v", inner, empty)
	}
	none := map[string]any{"statusLine": map[string]any{"type": "command", "command": "x"}}
	if inner := a.EventSettings(agent.Spec{}, none); inner != "" || none["hooks"] != nil {
		t.Fatalf("without a helper: %q %v", inner, none)
	}
}
