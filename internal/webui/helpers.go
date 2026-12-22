package webui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// WriteJSON writes a standard JSON response on a plugin proxy ResponseWriter.
func WriteJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// WriteOK writes {"success":true,"data":data,"message":msg}.
func WriteOK(w http.ResponseWriter, data any, msg string) {
	WriteJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"message": msg,
		"data":    data,
	})
}

// WriteErr writes {"success":false,"message":msg}.
func WriteErr(w http.ResponseWriter, status int, msg string) {
	WriteJSON(w, status, map[string]any{
		"success": false,
		"message": msg,
	})
}

// DecodeBody decodes JSON body into dst.
func DecodeBody(r *http.Request, dst any) error {
	if r == nil || r.Body == nil {
		return nil
	}
	defer r.Body.Close()
	dec := json.NewDecoder(r.Body)
	return dec.Decode(dst)
}

// AsString extracts string from arbitrary config map value.
func AsString(m map[string]any, key, def string) string {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch s := v.(type) {
	case string:
		return s
	case []any:
		parts := make([]string, 0, len(s))
		for _, item := range s {
			parts = append(parts, fmt.Sprint(item))
		}
		return strings.Join(parts, ",")
	default:
		return fmt.Sprint(v)
	}
}

// AsBool extracts bool from arbitrary config map value.
func AsBool(m map[string]any, key string, def bool) bool {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch b := v.(type) {
	case bool:
		return b
	case string:
		l := strings.ToLower(strings.TrimSpace(b))
		if l == "true" || l == "1" || l == "yes" || l == "on" {
			return true
		}
		if l == "false" || l == "0" || l == "no" || l == "off" {
			return false
		}
	case float64:
		return b != 0
	case int:
		return b != 0
	}
	return def
}

// AsInt extracts int from arbitrary config map value.
func AsInt(m map[string]any, key string, def int) int {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
			return parsed
		}
	}
	return def
}

// AsFloat extracts float64 from arbitrary config map value.
func AsFloat(m map[string]any, key string, def float64) float64 {
	if m == nil {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case string:
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil {
			return parsed
		}
	}
	return def
}

// SplitLines splits textarea value into trimmed non-empty lines.
func SplitLines(raw string) []string {
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		if s := strings.TrimSpace(line); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// SplitCSV splits comma/newline separated values into trimmed non-empty tokens.
func SplitCSV(raw string) []string {
	var out []string
	repl := strings.NewReplacer("\r\n", ",", "\n", ",", "，", ",", ";", ",")
	for _, seg := range strings.Split(repl.Replace(raw), ",") {
		if s := strings.TrimSpace(seg); s != "" {
			out = append(out, s)
		}
	}
	return out
}
