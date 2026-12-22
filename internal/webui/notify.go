package webui

import (
	"fmt"
	"strings"
)

// MDCell sanitizes a value for safe rendering inside a Markdown table cell
// (prevents broken columns on '|' or newlines and truncates overly long text).
func MDCell(s string, maxRunes int) string {
	cleaned := strings.ReplaceAll(strings.TrimSpace(s), "\r\n", " ")
	cleaned = strings.ReplaceAll(cleaned, "\n", " ")
	cleaned = strings.ReplaceAll(cleaned, "|", "／")
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if cleaned == "" {
		return "-"
	}
	if maxRunes > 0 {
		rs := []rune(cleaned)
		if len(rs) > maxRunes {
			return string(rs[:maxRunes]) + "…"
		}
	}
	return cleaned
}

// MDTable builds a clean standard Markdown table that triggers MP-Go's
// tryRenderMarkdownTablesHTML for compact striped Telegram Rich HTML cards.
func MDTable(headers []string, rows [][]string) string {
	if len(headers) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("| ")
	sb.WriteString(strings.Join(headers, " | "))
	sb.WriteString(" |\n|")
	for range headers {
		sb.WriteString(" --- |")
	}
	sb.WriteString("\n")
	for _, r := range rows {
		cells := make([]string, len(headers))
		for i := range headers {
			if i < len(r) && strings.TrimSpace(r[i]) != "" {
				cells[i] = r[i]
			} else {
				cells[i] = "-"
			}
		}
		sb.WriteString("| ")
		sb.WriteString(strings.Join(cells, " | "))
		sb.WriteString(" |\n")
	}
	return sb.String()
}

// MDLink formats a Markdown link [label](url) safely when url is present.
func MDLink(label, url string, maxRunes int) string {
	text := MDCell(label, maxRunes)
	u := strings.TrimSpace(url)
	if u == "" {
		return text
	}
	// Escape brackets in link label
	text = strings.ReplaceAll(text, "[", "【")
	text = strings.ReplaceAll(text, "]", "】")
	return fmt.Sprintf("[%s](%s)", text, u)
}
