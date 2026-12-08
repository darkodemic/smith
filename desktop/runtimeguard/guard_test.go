package runtimeguard

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOnlyCallsReachTheRuntime(t *testing.T) {
	var passed []string
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		passed = append(passed, r.URL.RequestURI()+" "+string(body))
	}))
	do := func(method, target, body string, headers ...string) int {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}

	// A call and its cancellation pass, with the body as it was sent.
	call := `{"object":0,"method":0,"args":{"call-id":"a","methodID":1}}`
	if code := do("POST", RuntimePath, call); code != http.StatusOK || len(passed) != 1 || passed[0] != RuntimePath+" "+call {
		t.Fatalf("a call: %d, passed %q", code, passed)
	}
	if code := do("POST", RuntimePath, `{"object":10,"method":0}`); code != http.StatusOK || len(passed) != 2 {
		t.Fatalf("a cancellation: %d", code)
	}
	// The form WebKitGTK may send: no body, the request in the query.
	if code := do("POST", RuntimePath+"?object=0&method=0&args=%7B%7D", ""); code != http.StatusOK || len(passed) != 3 {
		t.Fatalf("a call in the query: %d", code)
	}
	// Everything that is not the runtime passes untouched.
	if code := do("GET", "/assets/index.js", ""); code != http.StatusOK || len(passed) != 4 {
		t.Fatalf("an asset: %d", code)
	}

	// The rest of the runtime: clipboard 1, application 2, events 3, context
	// menu 4, dialog 5, window 6, screens 7, system 8, browser 9, and the
	// mobile ones.
	for _, object := range []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "11", "12", "-1", "99"} {
		if code := do("POST", RuntimePath, `{"object":`+object+`,"method":0,"args":{"url":"https://example.com"}}`); code != http.StatusForbidden {
			t.Errorf("object %s in the body: %d", object, code)
		}
		if code := do("POST", RuntimePath+"?object="+object+"&method=0", ""); code != http.StatusForbidden {
			t.Errorf("object %s in the query: %d", object, code)
		}
	}
	// A body decides, as it does for the toolkit: a query that names a
	// call does not carry another object past the guard.
	if code := do("POST", RuntimePath+"?object=0", `{"object":9,"method":0}`); code != http.StatusForbidden {
		t.Errorf("a browser request behind a call in the query: %d", code)
	}
	// A request in chunks cannot be read for its object.
	if code := do("POST", RuntimePath, `{"obj`, "x-wails-chunk-id", "c", "x-wails-chunk-index", "0", "x-wails-chunk-total", "2"); code != http.StatusForbidden {
		t.Errorf("a chunk: %d", code)
	}
	for name, body := range map[string]string{"no object": `{"method":0}`, "not JSON": `object=9`, "an object that is no number": `{"object":"9"}`, "nothing": ""} {
		if code := do("POST", RuntimePath, body); code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, code)
		}
	}
	if code := do("POST", RuntimePath, `{"object":0,"pad":"`+strings.Repeat("x", maxBody)+`"}`); code != http.StatusRequestEntityTooLarge {
		t.Errorf("a request beyond the limit: %d", code)
	}
	if len(passed) != 4 {
		t.Fatalf("a refused request reached the toolkit: %q", passed[4:])
	}
}
