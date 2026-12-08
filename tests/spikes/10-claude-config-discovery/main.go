// fakegw is a stand-in Anthropic Messages endpoint for the AP0 spike: it logs
// which credential header and path each request carries (fake tokens only)
// and answers /v1/messages with a minimal streaming reply so that
// `claude -p` completes without any real provider.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8089", "address")
	name := flag.String("name", "gw", "log prefix")
	markers := flag.String("markers", "", "comma-separated strings whose presence in request bodies is logged")
	flag.Parse()
	var markerList []string
	if *markers != "" {
		markerList = strings.Split(*markers, ",")
	}
	l := log.New(os.Stdout, *name+" ", 0)
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		auth := "none"
		if v := r.Header.Get("Authorization"); v != "" {
			auth = "bearer:" + strings.TrimPrefix(v, "Bearer ")
		}
		if v := r.Header.Get("x-api-key"); v != "" {
			auth += " x-api-key:" + v
		}
		var req struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		_ = json.Unmarshal(body, &req)
		found := []string{}
		for _, m := range markerList {
			if strings.Contains(string(body), m) {
				found = append(found, m)
			}
		}
		l.Printf("REQ %s %s auth=%s model=%s stream=%v markers=%v bodyBytes=%d", r.Method, r.URL.Path, auth, req.Model, req.Stream, found, len(body))
		switch {
		case r.URL.Path == "/v1/messages/count_tokens":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"input_tokens":12}`)
		case r.URL.Path == "/v1/messages" && req.Stream:
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			ev := func(t, data string) { fmt.Fprintf(w, "event: %s\ndata: %s\n\n", t, data) }
			ev("message_start", `{"type":"message_start","message":{"id":"msg_fake","type":"message","role":"assistant","model":"`+req.Model+`","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":1}}}`)
			ev("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
			ev("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"pong"}}`)
			ev("content_block_stop", `{"type":"content_block_stop","index":0}`)
			ev("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}`)
			ev("message_stop", `{"type":"message_stop"}`)
		case r.URL.Path == "/v1/messages":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"msg_fake","type":"message","role":"assistant","model":"`+req.Model+`","content":[{"type":"text","text":"pong"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":1}}`)
		default:
			w.WriteHeader(404)
			fmt.Fprint(w, `{"type":"error","error":{"type":"not_found_error","message":"fake gateway: unknown path"}}`)
		}
	})
	l.Printf("listening on %s", *listen)
	log.Fatal(http.ListenAndServe(*listen, nil)) //nolint:gosec // G114: a spike program, not shipped
}
