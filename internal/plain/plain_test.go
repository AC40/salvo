package plain

import (
	"testing"
	"time"
)

func TestTextTakesOutWhatATerminalObeys(t *testing.T) {
	for in, want := range map[string]string{
		"Ubuntu 24.04 · 8 CPUs\n\tfine":                     "Ubuntu 24.04 · 8 CPUs\n\tfine",
		"\x1b[31mred\x1b[0m":                                "red",
		"a\x1b]52;c;ZXZpbA==\x07b":                          "ab",
		"\x1b]8;;https://evil.example\x1b\\x\x1b]8;;\x1b\\": "x",
		"cut\x1b]0;title":                                   "cut",
		"up\x1b[1A\x1b[2Kover":                              "upover",
		"safe\rfake":                                        "safefake",
		"c1\u009b31m":                                       "c131m",
		"bidi\u202egnp.exe":                                 "bidignp.exe",
		"\x1b":                                              "",
	} {
		if got := Text(in); got != want {
			t.Errorf("Text(%q) = %q, want %q", in, got, want)
		}
	}
	if got := Line("one\ntwo\x1b[2K"); got != "one two" {
		t.Errorf("Line: %q", got)
	}
}

func TestLinesReachesEveryString(t *testing.T) {
	type inner struct{ Name string }
	type doc struct {
		Title string
		When  time.Time
		In    inner
		Ptr   *inner
		List  []inner
		Words []string
		Map   map[string]string
	}
	const evil, good = "a\x1b[2J\nb", "a b"
	now := time.Now()
	d := &doc{evil, now, inner{evil}, &inner{evil}, []inner{{evil}}, []string{evil}, map[string]string{"k": evil}}
	Lines(d)
	for i, got := range []string{d.Title, d.In.Name, d.Ptr.Name, d.List[0].Name, d.Words[0], d.Map["k"]} {
		if got != good {
			t.Errorf("string %d: %q", i, got)
		}
	}
	if !d.When.Equal(now) {
		t.Error("the time changed")
	}
}
