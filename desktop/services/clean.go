package services

import (
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/redact"
)

// clean prepares a value this package hands to the window: v is a pointer
// to it. Every string reachable from it loses terminal escapes, control
// characters and disguising format characters (ADR-0041 D6: text passes
// through redact before it reaches the frontend); line breaks and tabs
// survive, so a log keeps its lines. A field tagged `redact:"secrets"`
// holds free text that can quote what a sandbox or a tool wrote (a log, an
// error, a reason), and known secret shapes in it are replaced as well.
// Names, paths, versions and identifiers are not tagged: a sandbox named
// like a key would otherwise become a placeholder and stop being
// addressable.
//
// It walks the value by reflection instead of being called per field, so
// that a field added to a screen type is covered without anyone
// remembering to clean it. What the walk cannot reach makes it panic
// rather than pass text through unseen: a value that is not a pointer, a
// map, a string or a struct held in an interface.
func clean(v any) {
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		panic("services: clean needs a pointer to the value it cleans")
	}
	cleanValue(rv.Elem(), false)
}

func cleanValue(v reflect.Value, secrets bool) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			cleanValue(v.Elem(), secrets)
		}
	case reflect.Interface:
		// The contents of an interface cannot be changed in place; no
		// screen type has one, and one that gains one must come here.
		if !v.IsNil() {
			panic("services: clean does not handle interface values; give the screen type a concrete field")
		}
	case reflect.String:
		if !v.CanSet() {
			panic("services: clean reached a string it cannot change")
		}
		text := redact.Terminal(v.String())
		if secrets {
			text = redact.Secrets(text)
		}
		v.SetString(text)
	case reflect.Struct:
		if v.Type() == timeType {
			return
		}
		for i := 0; i < v.NumField(); i++ {
			f := v.Type().Field(i)
			if f.IsExported() {
				cleanValue(v.Field(i), f.Tag.Get("redact") == "secrets")
			}
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			cleanValue(v.Index(i), secrets)
		}
	case reflect.Map:
		// No screen type has a map; one that gains a map must come here
		// with a decision about its keys.
		panic("services: clean does not handle maps; give the screen type a slice")
	}
}

var timeType = reflect.TypeOf(time.Time{})

// problemOf turns an error into what the window shows. The text is cleaned
// like any other: an error can quote what a sandbox said.
func problemOf(err error) *Problem {
	if err == nil {
		return nil
	}
	e := ops.Coerce(err)
	p := &Problem{Category: string(e.Category), Message: e.Message, Remediation: e.Remediation}
	clean(p)
	return p
}

// Error is the error a bound method returns: a Problem the window can show
// with its remediation. The application marshals it to JSON for the
// frontend (MarshalError in main.go).
type Error struct {
	Problem Problem
}

func (e *Error) Error() string { return e.Problem.Category + ": " + e.Problem.Message }

// fail wraps err for the window; nil stays nil.
func fail(err error) error {
	if err == nil {
		return nil
	}
	return &Error{Problem: *problemOf(err)}
}

// scrubMin is the shortest beginning of a secret that scrub still removes.
const scrubMin = 8

// scrubText removes secret from text, and a beginning of it too: a third
// party that quotes its input back may cut the quote off, and the first
// half of a credential is not text for a window either. The longest
// beginning found is removed, down to scrubMin characters.
func scrubText(text, secret string) string {
	for n := len(secret); n >= scrubMin && n > 0; n-- {
		if part := secret[:n]; strings.Contains(text, part) {
			return strings.ReplaceAll(text, part, "[redacted]")
		}
	}
	return text
}

// scrub removes one known secret from every string of v, a pointer to a
// screen type. It is for a call that holds a credential in hand while it
// talks to a third party: what that party answers is the one way the
// credential could come back, and no pattern has to recognise it.
func scrub(v any, secret string) {
	if len(strings.TrimSpace(secret)) < scrubMin {
		return
	}
	var walk func(reflect.Value)
	walk = func(rv reflect.Value) {
		switch rv.Kind() {
		case reflect.Pointer:
			if !rv.IsNil() {
				walk(rv.Elem())
			}
		case reflect.String:
			if rv.CanSet() {
				rv.SetString(scrubText(rv.String(), secret))
			}
		case reflect.Struct:
			if rv.Type() == timeType {
				return
			}
			for i := 0; i < rv.NumField(); i++ {
				if rv.Type().Field(i).IsExported() {
					walk(rv.Field(i))
				}
			}
		case reflect.Slice, reflect.Array:
			for i := 0; i < rv.Len(); i++ {
				walk(rv.Index(i))
			}
		}
	}
	walk(reflect.ValueOf(v))
}

// withoutSecret is scrub for the error of such a call.
func withoutSecret(err error, secret string) error {
	var e *Error
	if errors.As(err, &e) {
		scrub(&e.Problem, secret)
	}
	return err
}
