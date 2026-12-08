package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// The self-test is how a build is checked in the real webview without a
// person: started with SMITH_DESKTOP_SELFTEST=1 the application opens the
// page with ?selftest=1, the page walks its screens and reports what it
// sees through this service, the process prints each report as a line
// "SELFTEST <stage> <json>" and exits after the last one. Without the
// variable the service is not bound and the page never asks for it.

// Selftest receives the page's reports.
type Selftest struct {
	done chan struct{}
}

func newSelftest() *Selftest {
	if os.Getenv("SMITH_DESKTOP_SELFTEST") == "" {
		return nil
	}
	st := &Selftest{done: make(chan struct{})}
	// A page that never reports must not leave the process running.
	limit := 60 * time.Second
	if n, err := strconv.Atoi(os.Getenv("SMITH_DESKTOP_SELFTEST_TIMEOUT")); err == nil && n > 0 {
		limit = time.Duration(n) * time.Second
	}
	go func() {
		select {
		case <-st.done:
			os.Exit(0)
		case <-time.After(limit):
			fmt.Println(`SELFTEST timeout {}`)
			os.Exit(2)
		}
	}()
	return st
}

// Report prints one stage of the self-test. The stage "done" ends the
// process.
func (s *Selftest) Report(stage, payload string) {
	fmt.Printf("SELFTEST %s %s\n", stage, payload)
	if stage == "done" {
		select {
		case <-s.done:
		default:
			close(s.done)
		}
	}
}

// startURL is the page the window opens. SMITH_DESKTOP_DEMO=1 opens it on
// the fixed data of the frontend's fake API: nothing is read from a daemon,
// so the screens can be looked at on any machine. SMITH_DESKTOP_DEMO=hostile
// is the same demo with the hostile strings of the screen tests in the data,
// to see in the real webview that markup from outside stays text.
// SMITH_DESKTOP_ROUTE names the screen to open on ("/host") and
// SMITH_DESKTOP_THEME the theme (light or dark), for a screenshot of one
// screen in one theme.
func startURL() string {
	url := "/"
	switch {
	case os.Getenv("SMITH_DESKTOP_SELFTEST") != "":
		url = "/?selftest=1"
	case os.Getenv("SMITH_DESKTOP_DEMO") == "hostile":
		url = "/?demo=1&hostile=1"
	case os.Getenv("SMITH_DESKTOP_DEMO") != "":
		url = "/?demo=1"
	}
	if theme := os.Getenv("SMITH_DESKTOP_THEME"); theme == "light" || theme == "dark" {
		if strings.Contains(url, "?") {
			url += "&theme=" + theme
		} else {
			url += "?theme=" + theme
		}
	}
	if route := os.Getenv("SMITH_DESKTOP_ROUTE"); strings.HasPrefix(route, "/") {
		url += "#" + route
	}
	return url
}
