// Package plain makes text from a server safe to show in a terminal.
//
// A terminal obeys control characters in what it prints: a hidden sequence
// can rewrite the lines above it, change the clipboard or draw a link that
// goes somewhere else. The user adds servers to Salvo that Salvo does not
// control, so text from a server passes through here where it comes in.
package plain

import (
	"reflect"
	"regexp"
	"strings"
	"unicode/utf8"
)

// sequence matches whole escape sequences, so that their readable rest, such
// as "[31m", goes with them.
var sequence = regexp.MustCompile(`\x1b\[[0-9;:<=>?]*[ -/]*[@-~]|\x1b[\]PX^_][^\x07\x1b\n]*(\x07|\x1b\\)?|\x1b[ -/]*[0-~]`)

// Text takes out escape sequences and every control character but the line
// end and the tab. It also takes out the marks that change the direction of
// writing, because they make a line read differently from what it is.
func Text(s string) string {
	if clean(s) {
		return s
	}
	s = sequence.ReplaceAllString(s, "")
	return strings.Map(func(r rune) rune {
		if bad(r) {
			return -1
		}
		return r
	}, s)
}

// Line is Text on one line: a line end and a tab become a space.
func Line(s string) string {
	s = Text(s)
	if !strings.ContainsAny(s, "\n\t") {
		return s
	}
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return ' '
		}
		return r
	}, s)
}

func bad(r rune) bool {
	switch {
	case r == '\n' || r == '\t':
		return false
	case r < 0x20, r >= 0x7f && r < 0xa0:
		return true
	case r == 0x200e || r == 0x200f || r == 0x061c, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}

func clean(s string) bool {
	for _, r := range s {
		if bad(r) || r == utf8.RuneError {
			return false
		}
	}
	return true
}

// Lines runs Line over every string in the value that v points to: in its
// fields, lists and maps. It is for a JSON document from a server.
func Lines(v any) { walk(reflect.ValueOf(v)) }

func walk(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			walk(v.Elem())
		}
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() {
				walk(v.Field(i))
			}
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			walk(v.Index(i))
		}
	case reflect.Map:
		if v.Type().Elem().Kind() != reflect.String || !v.CanInterface() {
			return
		}
		for _, k := range v.MapKeys() {
			v.SetMapIndex(k, reflect.ValueOf(Line(v.MapIndex(k).String())).Convert(v.Type().Elem()))
		}
	case reflect.String:
		if v.CanSet() {
			v.SetString(Line(v.String()))
		}
	}
}
