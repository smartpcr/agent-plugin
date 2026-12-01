package transcript_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/transcript"
)

func TestQuoteRoundTrips(t *testing.T) {
	for _, s := range []string{
		"one line",
		"",
		"two\nlines",
		"trailing\n",
		"a blank\n\nline between",
		"```\nfenced inside a quote\n```",
		"> already quoted",
		"   indented\r\nwith a carriage return",
	} {
		got := transcript.RecognizeQuotes(transcript.Quote(s))
		want := []transcript.Segment{{Quote: true, Text: s}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("RecognizeQuotes(Quote(%q)) = %#v, want %#v", s, got, want)
		}
	}
}

func TestRecognizeQuotes(t *testing.T) {
	q := func(s string) transcript.Segment { return transcript.Segment{Quote: true, Text: s} }
	p := func(s string) transcript.Segment { return transcript.Segment{Text: s} }
	for _, c := range []struct {
		name string
		in   string
		want []transcript.Segment
	}{
		{"leading spaces up to three", ">a\n > b\n  >c\n   > d", []transcript.Segment{q("a\nb\nc\nd")}},
		{"four spaces is not a quote", "    > code", []transcript.Segment{p("    > code")}},
		{"one optional space is dropped", ">  two spaces", []transcript.Segment{q(" two spaces")}},
		{"no lazy continuation", "> quoted\nnot quoted\n> again", []transcript.Segment{q("quoted"), p("not quoted"), q("again")}},
		{"wording is never a quote", "He said \"hello\" > there", []transcript.Segment{p("He said \"hello\" > there")}},
		{"nothing in a backtick fence", "```\n> not a quote\n```\n> quote", []transcript.Segment{p("```\n> not a quote\n```"), q("quote")}},
		{"nothing in a tilde fence", "~~~~ md\n> a\n~~~\n> b\n~~~~", []transcript.Segment{p("~~~~ md\n> a\n~~~\n> b\n~~~~")}},
		{"an unclosed fence runs to the end", "```go\n> a\n> b", []transcript.Segment{p("```go\n> a\n> b")}},
		{"a shorter fence does not close", "````\n```\n> a\n````\n> b", []transcript.Segment{p("````\n```\n> a\n````"), q("b")}},
		{"a backtick info string with a backtick is no fence", "``` a`b\n> q", []transcript.Segment{p("``` a`b"), q("q")}},
	} {
		if got := transcript.RecognizeQuotes(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: RecognizeQuotes(%q) = %#v, want %#v", c.name, c.in, got, c.want)
		}
	}
}

func TestQuoteMarksEveryLine(t *testing.T) {
	if got, want := transcript.Quote("a\n\nb"), "> a\n>\n> b"; got != want {
		t.Fatalf("Quote = %q, want %q", got, want)
	}
	if strings.Contains(transcript.Quote("x"), "\r") {
		t.Fatal("Quote added a carriage return")
	}
}
