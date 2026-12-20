package presence

import (
	"strings"
	"testing"
)

func TestFormatParseRoundTrip(t *testing.T) {
	for _, p := range []Presence{
		{Kind: Desktop, Idle: 42, HasIdle: true, Focus: "ses_0123abcd"},
		{Kind: Desktop, Idle: 0, HasIdle: true},
		{Kind: Phone, Focus: "ses_x"},
		{Kind: Phone},
		{Gone: true},
	} {
		got, ok := Parse(Format(p))
		if !ok || got != p {
			t.Errorf("Parse(Format(%+v)) = %+v, %v (header %q)", p, got, ok, Format(p))
		}
	}
}

func TestFormat(t *testing.T) {
	if got := Format(Presence{Kind: Desktop, Idle: 42, HasIdle: true, Focus: "ses_1"}); got != "v1;kind=desktop;idle=42;focus=ses_1" {
		t.Errorf("Format = %q", got)
	}
	if got := Format(Presence{Kind: Desktop, Focus: "bad id;kind=phone"}); got != "v1;kind=desktop" {
		t.Errorf("an invalid focus must be left out, got %q", got)
	}
	if got := Format(Presence{Idle: MaxIdle * 2, HasIdle: true}); got != "v1;idle=604800" {
		t.Errorf("idle must be capped, got %q", got)
	}
}

func TestParseRefusesWhatIsntAReport(t *testing.T) {
	for _, s := range []string{
		"", "v2;kind=desktop", "kind=desktop", "v1;kind=watch", "v1;idle=-1", "v1;idle=abc",
		"v1;focus=", "v1;focus=a b", "v1;gone=1", "v1;focus=" + strings.Repeat("a", 65),
		"v1;kind=desktop;" + strings.Repeat("x", MaxLen),
	} {
		if p, ok := Parse(s); ok {
			t.Errorf("Parse(%q) = %+v, want not ok", s, p)
		}
	}
}

func TestParseSkipsUnknownFields(t *testing.T) {
	p, ok := Parse("v1;kind=desktop;later=1;idle=3")
	if !ok || p.Kind != Desktop || p.Idle != 3 {
		t.Errorf("Parse = %+v, %v", p, ok)
	}
}

// The check must not pay for presence: reading a header allocates nothing.
func TestParseDoesNotAllocate(t *testing.T) {
	h := "v1;kind=desktop;idle=42;focus=ses_0123abcd"
	if n := testing.AllocsPerRun(1000, func() { _, _ = Parse(h) }); n != 0 {
		t.Errorf("Parse allocates %v times per call, want 0", n)
	}
}

func BenchmarkParse(b *testing.B) {
	h := "v1;kind=desktop;idle=42;focus=ses_0123abcd"
	b.ReportAllocs()
	for b.Loop() {
		_, _ = Parse(h)
	}
}

func FuzzParse(f *testing.F) {
	f.Add("v1;kind=desktop;idle=42;focus=ses_1")
	f.Add("v1;gone")
	f.Fuzz(func(t *testing.T, s string) {
		p, ok := Parse(s)
		if !ok {
			return
		}
		if len(p.Focus) > maxFocus || p.Idle < 0 || p.Idle > MaxIdle {
			t.Fatalf("Parse(%q) = %+v out of bounds", s, p)
		}
		if q, ok := Parse(Format(p)); !ok || q != p {
			t.Fatalf("round trip of %+v: %+v, %v", p, q, ok)
		}
	})
}
