package mcpgateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// message is the part of a JSON-RPC message the gateway reads.
type message struct {
	ID     json.RawMessage
	Method string
	Params json.RawMessage
}

// batch is a request body: one message or an array of them.
type batch struct {
	array bool
	msgs  []message
}

// parseBatch reads a request body the way a strict JSON-RPC server does:
// keys are matched exactly (encoding/json would match struct fields case
// insensitively) and a body with a duplicate key anywhere is refused, so the
// gateway never checks a different tool name than the server would call.
func parseBatch(body []byte) (*batch, error) {
	if err := checkDuplicateKeys(body); err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(body)
	b := &batch{}
	var raws []json.RawMessage
	if len(trimmed) > 0 && trimmed[0] == '[' {
		b.array = true
		if err := json.Unmarshal(trimmed, &raws); err != nil {
			return nil, err
		}
	} else {
		raws = []json.RawMessage{trimmed}
	}
	for _, raw := range raws {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, err
		}
		m := message{ID: obj["id"], Params: obj["params"]}
		if v, ok := obj["method"]; ok {
			if err := json.Unmarshal(v, &m.Method); err != nil {
				return nil, err
			}
		}
		b.msgs = append(b.msgs, m)
	}
	return b, nil
}

// errDuplicateKey refuses a JSON object that names a key twice.
var errDuplicateKey = errors.New("a JSON object names a key twice")

// checkDuplicateKeys walks a JSON document and refuses any object with a
// key it already holds.
func checkDuplicateKeys(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	type frame struct {
		object bool
		keys   map[string]bool
		key    bool // the next string token in an object is a key
	}
	var stack []*frame
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		var top *frame
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		switch v := tok.(type) {
		case json.Delim:
			switch v {
			case '{':
				if top != nil && top.object {
					top.key = true
				}
				stack = append(stack, &frame{object: true, keys: map[string]bool{}, key: true})
			case '[':
				if top != nil && top.object {
					top.key = true
				}
				stack = append(stack, &frame{})
			default:
				stack = stack[:len(stack)-1]
			}
		case string:
			if top != nil && top.object && top.key {
				if top.keys[v] {
					return errDuplicateKey
				}
				top.keys[v] = true
				top.key = false
				continue
			}
			if top != nil && top.object {
				top.key = true
			}
		default:
			if top != nil && top.object {
				top.key = true
			}
		}
	}
}

// isRequest reports whether a message expects an answer: it has a method
// and an id that is not null.
func (m message) isRequest() bool {
	return m.Method != "" && len(m.ID) > 0 && string(m.ID) != "null"
}

func (b *batch) methods() []string {
	if b == nil {
		return nil
	}
	var out []string
	for _, m := range b.msgs {
		if m.Method != "" {
			out = append(out, m.Method)
		}
	}
	return out
}

// toolName is params.name of a tools/call, matched exactly; anything else
// is the empty name, which no allowlist holds.
func toolName(m message) string {
	var p map[string]json.RawMessage
	if json.Unmarshal(m.Params, &p) != nil {
		return ""
	}
	var name string
	if json.Unmarshal(p["name"], &name) != nil {
		return ""
	}
	return name
}

func (b *batch) calledTools() []string {
	if b == nil {
		return nil
	}
	var out []string
	for _, m := range b.msgs {
		if m.Method == "tools/call" {
			out = append(out, toolName(m))
		}
	}
	return out
}

// deniedTools lists the tools/call targets the allowlist does not name; an
// empty allowlist allows every tool. A method that only a lenient server
// would read as tools/call ("Tools/Call", " tools/call") is denied too, so
// that the check never depends on how strict the server is.
func (b *batch) deniedTools(allowed []string) []string {
	if b == nil || len(allowed) == 0 {
		return nil
	}
	var out []string
	for _, m := range b.msgs {
		switch {
		case m.Method == "tools/call":
			if t := toolName(m); !slices.Contains(allowed, t) {
				out = append(out, t)
			}
		case strings.EqualFold(strings.TrimSpace(m.Method), "tools/call"):
			out = append(out, "method "+strconv.Quote(m.Method))
		}
	}
	return out
}

func (b *batch) requestIDs() []json.RawMessage {
	if b == nil {
		return nil
	}
	var out []json.RawMessage
	for _, m := range b.msgs {
		if m.isRequest() {
			out = append(out, m.ID)
		}
	}
	return out
}

// hasList reports whether the batch asks for the tool list.
func (b *batch) hasList() bool {
	if b == nil {
		return false
	}
	for _, m := range b.msgs {
		if m.Method == "tools/list" && m.isRequest() {
			return true
		}
	}
	return false
}

// filterMessage removes the tools the allowlist does not name from every
// response in data that carries a tool list, whatever request it answers:
// an event stream resumed with Last-Event-ID replays answers to requests
// this exchange never saw. Anything it cannot parse is returned unchanged.
func filterMessage(data []byte, allowed []string) []byte {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var arr []json.RawMessage
		if json.Unmarshal(trimmed, &arr) != nil {
			return data
		}
		for i, m := range arr {
			arr[i] = filterOne(m, allowed)
		}
		out, err := json.Marshal(arr)
		if err != nil {
			return data
		}
		return out
	}
	return filterOne(trimmed, allowed)
}

func filterOne(data []byte, allowed []string) []byte {
	var msg map[string]json.RawMessage
	if json.Unmarshal(data, &msg) != nil {
		return data
	}
	if _, ok := msg["result"]; !ok {
		return data
	}
	var result map[string]json.RawMessage
	if json.Unmarshal(msg["result"], &result) != nil {
		return data
	}
	var tools []json.RawMessage
	if raw, ok := result["tools"]; !ok || json.Unmarshal(raw, &tools) != nil {
		return data
	}
	kept := make([]json.RawMessage, 0, len(tools))
	for _, t := range tools {
		var tool map[string]json.RawMessage
		var name string
		if json.Unmarshal(t, &tool) == nil && json.Unmarshal(tool["name"], &name) == nil && slices.Contains(allowed, name) {
			kept = append(kept, t)
		}
	}
	var err error
	if result["tools"], err = json.Marshal(kept); err != nil {
		return data
	}
	if msg["result"], err = json.Marshal(result); err != nil {
		return data
	}
	out, err := json.Marshal(msg)
	if err != nil {
		return data
	}
	return out
}

// filterEvents relays an event stream event by event, rewriting the data of
// an event that answers a tools/list request.
func filterEvents(w http.ResponseWriter, body io.Reader, allowed []string) {
	rc := http.NewResponseController(w)
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64<<10), MaxListBytes)
	var lines []string
	flush := func() bool {
		var data []string
		for _, l := range lines {
			if v, ok := strings.CutPrefix(l, "data:"); ok {
				data = append(data, strings.TrimPrefix(v, " "))
			}
		}
		var filtered []byte
		if len(data) > 0 {
			joined := strings.Join(data, "\n")
			if f := filterMessage([]byte(joined), allowed); string(f) != joined {
				filtered = f
			}
		}
		var out strings.Builder
		wrote := false
		for _, l := range lines {
			if filtered != nil && strings.HasPrefix(l, "data:") {
				// The rewritten message replaces all data lines of the
				// event, at the place of the first.
				if !wrote {
					out.WriteString("data: ")
					out.Write(filtered)
					out.WriteByte('\n')
					wrote = true
				}
				continue
			}
			out.WriteString(l)
			out.WriteByte('\n')
		}
		out.WriteByte('\n')
		lines = lines[:0]
		if _, err := io.WriteString(w, out.String()); err != nil {
			return false
		}
		_ = rc.Flush()
		return true
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if !flush() {
				return
			}
			continue
		}
		lines = append(lines, line)
	}
	if len(lines) > 0 {
		flush()
	}
}
