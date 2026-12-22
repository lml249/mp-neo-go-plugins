package webui

import (
	"strings"
	"testing"
)

func TestMDTableHelpers(t *testing.T) {
	if got := MDCell("a|b\nc", 0); got != "a／b c" {
		t.Fatalf("unexpected MDCell: %q", got)
	}
	if got := MDCell("1234567890", 5); got != "12345…" {
		t.Fatalf("unexpected truncated MDCell: %q", got)
	}
	if got := MDLink("[Test] Show", "https://example.com/1", 20); got != "[【Test】 Show](https://example.com/1)" {
		t.Fatalf("unexpected MDLink: %q", got)
	}
	tbl := MDTable([]string{"列1", "列2"}, [][]string{{"值1", ""}})
	if !strings.Contains(tbl, "| 列1 | 列2 |\n| --- | --- |\n| 值1 | - |\n") {
		t.Fatalf("unexpected MDTable:\n%s", tbl)
	}
}
