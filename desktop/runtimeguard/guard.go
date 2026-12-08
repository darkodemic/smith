// Package runtimeguard narrows what the page of smith-desktop can ask the
// toolkit for.
//
// Wails serves a runtime to every page it shows: besides the calls of the
// bound services, a page can ask it to open any address in the person's
// browser, read and write the clipboard, show dialogs, move windows and
// more, all over POST /wails/runtime with the number of an "object". The
// application uses two of those objects: the call of a bound method and
// its cancellation. ADR-0041 D6 promises that the page reaches the narrow
// services and nothing else, so everything else is refused here, before
// the toolkit sees the request.
//
// The guard matters on the day the page is not ours any more: markup from
// a sandbox that got past the rendering rules could otherwise read the
// clipboard, where a forge token sits while a profile is being added, or
// open an address of its choosing.
package runtimeguard

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
)

// RuntimePath is where the toolkit serves its runtime to the page.
const RuntimePath = "/wails/runtime"

// The runtime objects the application uses (the numbers are the toolkit's:
// pkg/application/messageprocessor.go; a bump of Wails checks them again,
// and the self-test of a build fails when a call no longer gets through).
const (
	objectCall       = 0
	objectCancelCall = 10
)

// maxBody bounds a runtime request of the page. The largest one the
// application sends is a form with a credential and a list of
// repositories.
const maxBody = 1 << 20

// The headers of a request the toolkit's JavaScript splits into chunks.
// A chunk cannot be read for its object, and nothing the application sends
// is large enough to be split.
var chunkHeaders = []string{"x-wails-chunk-id", "x-wails-chunk-index", "x-wails-chunk-total"}

// Middleware refuses every request to the toolkit's runtime that is not a
// call of a bound method or its cancellation, and passes everything else
// on unchanged.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != RuntimePath {
			next.ServeHTTP(w, r)
			return
		}
		for _, h := range chunkHeaders {
			if r.Header.Get(h) != "" {
				http.Error(w, "smith-desktop takes no chunked runtime request", http.StatusForbidden)
				return
			}
		}
		var body []byte
		if r.Body != nil {
			var err error
			body, err = io.ReadAll(io.LimitReader(r.Body, maxBody+1))
			_ = r.Body.Close()
			if err != nil {
				http.Error(w, "the runtime request could not be read", http.StatusBadRequest)
				return
			}
			if len(body) > maxBody {
				http.Error(w, "the runtime request is too large", http.StatusRequestEntityTooLarge)
				return
			}
		}
		object, ok := objectOf(body, r)
		if !ok {
			http.Error(w, "the runtime request names no object", http.StatusBadRequest)
			return
		}
		if object != objectCall && object != objectCancelCall {
			http.Error(w, "smith-desktop does not offer this part of the runtime to its page", http.StatusForbidden)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		next.ServeHTTP(w, r)
	})
}

// objectOf reads the object of a runtime request the way the toolkit does:
// from the JSON body, and from the query only when there is no body.
func objectOf(body []byte, r *http.Request) (int, bool) {
	if len(body) > 0 {
		var req struct {
			Object *int `json:"object"`
		}
		if err := json.Unmarshal(body, &req); err != nil || req.Object == nil {
			return 0, false
		}
		return *req.Object, true
	}
	n, err := strconv.Atoi(r.URL.Query().Get("object"))
	if err != nil {
		return 0, false
	}
	return n, true
}
