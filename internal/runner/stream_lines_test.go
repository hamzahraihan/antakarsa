package runner

import (
	"strings"
	"testing"
)

// collectLines runs streamLines over input and returns the delivered lines.
func collectLines(t *testing.T, input string) []lineRecord {
	t.Helper()
	var got []lineRecord
	streamLines(strings.NewReader(input), StreamStdout, func(stream Stream, line []byte) {
		got = append(got, lineRecord{stream: stream, text: string(line)})
	})
	return got
}

// TestStreamLinesBoundsAnOversizedLine proves an endless line cannot grow the
// reader without bound: it is delivered truncated, with a marker, and the next
// line still arrives normally.
func TestStreamLinesBoundsAnOversizedLine(t *testing.T) {
	huge := strings.Repeat("a", 3*maxLineBytes)
	got := collectLines(t, huge+"\nshort\n")
	if len(got) != 2 {
		t.Fatalf("lines = %d, want 2: %+v", len(got), got)
	}
	if len(got[0].text) > maxLineBytes+len(lineTruncatedMarker) {
		t.Fatalf("oversized line = %d bytes, want <= %d", len(got[0].text), maxLineBytes+len(lineTruncatedMarker))
	}
	if !strings.HasSuffix(got[0].text, lineTruncatedMarker) {
		t.Fatalf("oversized line has no truncation marker: %q", got[0].text[len(got[0].text)-40:])
	}
	if got[1].text != "short" {
		t.Fatalf("line after truncation = %q, want short", got[1].text)
	}
}

// TestStreamLinesBoundsAnOversizedFinalLine covers a child that exits in the
// middle of a huge line, with no newline at all.
func TestStreamLinesBoundsAnOversizedFinalLine(t *testing.T) {
	got := collectLines(t, strings.Repeat("b", 2*maxLineBytes))
	if len(got) != 1 {
		t.Fatalf("lines = %d, want 1", len(got))
	}
	if len(got[0].text) > maxLineBytes+len(lineTruncatedMarker) {
		t.Fatalf("final line = %d bytes, want <= %d", len(got[0].text), maxLineBytes+len(lineTruncatedMarker))
	}
	if !strings.HasSuffix(got[0].text, lineTruncatedMarker) {
		t.Fatal("final oversized line has no truncation marker")
	}
}
