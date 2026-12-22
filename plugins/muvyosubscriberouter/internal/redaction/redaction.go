package redaction

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

const RedactedPlaceholder = "[REDACTED]"

var (
	redirectURLRe  = regexp.MustCompile(`(?i)https?://[^\s"'<>]*/redirect\?[^\s"'<>]+`)
	sharePathURLRe = regexp.MustCompile(
		`(?i)((?:https?://[^\s"'<>]*?|(?:[a-z0-9-]+(?:\.[a-z0-9-]+)+|localhost)(?::\d+)?(?:/[^\s"'<>]*?)?)/(?:s|share[_-]?code)/)[^\s/?#"'<>()\[\]]+(?:\?[^\s"'<>()\[\]]*)?`,
	)
	sensitiveQueryRe = regexp.MustCompile(
		`(?i)([?&](?:token|api[_-]?key|apikey|tmdb[_-]?api[_-]?key|mv[_-]?api[_-]?key|password|passwd|secret|cookie|` +
			`authorization|access[_-]?key|access[_-]?token|refresh[_-]?token|` +
			`pick[_-]?code|pickcode|pc|receive[_-]?code|share[_-]?code|pwd|sign)=)[^&#\s"'<>]+`,
	)
	authHeaderRe = regexp.MustCompile(
		`(?im)^(\s*(?:authorization|cookie|x-api-key|x-emby-token|x-mediabrowser-token|x-plugin-token|x-mp-plugin-token)\s*[:=]\s*)[^\r\n]+`,
	)
	inlineAuthRe = regexp.MustCompile(
		`(?i)\b((?:authorization|x-api-key|x-emby-token|x-mediabrowser-token|x-plugin-token|x-mp-plugin-token)[ \t]*[:=][ \t]*)(?:bearer[ \t]+)?[^\s,;'"<>]+`,
	)
	bearerTokenRe  = regexp.MustCompile(`(?i)\bbearer[ \t]+[^\s,;'"<>]+`)
	inlineCookieRe = regexp.MustCompile(
		`(?is)\b(cookie[ \t]*[:=][ \t]*)(?:[^\s=;,\"'<>]+=(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^;\s\r\n]*)|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^;\s\r\n]+)(?:[ \t]*;[ \t]*(?:[^\s=;,\"'<>]+=(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^;\s\r\n]*)|HttpOnly|Secure))*`,
	)
	tokenAssignmentRe = regexp.MustCompile(
		`(?is)\b(token|api[_-]?key|apikey|mv[_-]?api[_-]?key|tmdb[_-]?api[_-]?key|password|passwd|secret|` +
			`authorization|cookie|access[_-]?key|access[_-]?token|refresh[_-]?token|` +
			`pick[_-]?code|pickcode|receive[_-]?code|share[_-]?code)([ \t]*[:=]\s*)(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\s,&;'"}\]]+)`,
	)
	doubleQuotedSensitiveRe = regexp.MustCompile(
		`(?i)("(?:token|api[_-]?key|apikey|mv[_-]?api[_-]?key|tmdb[_-]?api[_-]?key|password|passwd|secret|` +
			`authorization|cookie|access[_-]?key|access[_-]?token|refresh[_-]?token|` +
			`pick[_-]?code|pickcode|pc|receive[_-]?code|share[_-]?code|pwd)"\s*:\s*)"(?:\\.|[^"\\])*"`,
	)
	singleQuotedSensitiveRe = regexp.MustCompile(
		`(?i)('(?:token|api[_-]?key|apikey|mv[_-]?api[_-]?key|tmdb[_-]?api[_-]?key|password|passwd|secret|` +
			`authorization|cookie|access[_-]?key|access[_-]?token|refresh[_-]?token|` +
			`pick[_-]?code|pickcode|pc|receive[_-]?code|share[_-]?code|pwd)'\s*:\s*)'(?:\\.|[^'\\])*'`,
	)
	nonAlnumRe = regexp.MustCompile(`[^a-z0-9]`)
)

var sensitiveFieldNames = map[string]struct{}{
	"token":              {},
	"apikey":             {},
	"mvapikey":           {},
	"tmdbapikey":         {},
	"password":           {},
	"passwd":             {},
	"pwd":                {},
	"secret":             {},
	"authorization":      {},
	"cookie":             {},
	"accesskey":          {},
	"accesstoken":        {},
	"refreshtoken":       {},
	"pickcode":           {},
	"pc":                 {},
	"receivecode":        {},
	"sharecode":          {},
	"xapikey":            {},
	"xembytoken":         {},
	"xmediabrowsertoken": {},
	"xplugintoken":       {},
	"xmpplugintoken":     {},
	"probetarget":        {},
	"probeurl":           {},
	"redirecturl":        {},
	"directurl":          {},
	"playurl":            {},
	"streamurl":          {},
	"shareurl":           {},
	"sharelink":          {},
}

// ShortHash returns the first 8 hex characters of SHA-256 for audit logging.
func ShortHash(value string) string {
	if value == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])[:8]
}

// IsSensitiveField reports whether a JSON/map key name holds sensitive material.
func IsSensitiveField(key string) bool {
	norm := nonAlnumRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(key)), "")
	_, ok := sensitiveFieldNames[norm]
	return ok
}

// Text redacts secrets, tokens, cookies, share/receive/pickcodes and auth URLs from text.
func Text(value string, maxLength int, extraSecrets ...string) string {
	text := value
	for _, secret := range extraSecrets {
		if len(secret) >= 3 && strings.Contains(text, secret) {
			text = strings.ReplaceAll(text, secret, RedactedPlaceholder)
		}
	}
	redacted := redirectURLRe.ReplaceAllString(text, "<redacted-redirect-url>")
	redacted = sharePathURLRe.ReplaceAllString(redacted, "${1}"+RedactedPlaceholder)
	redacted = sensitiveQueryRe.ReplaceAllString(redacted, "${1}"+RedactedPlaceholder)
	redacted = authHeaderRe.ReplaceAllString(redacted, "${1}"+RedactedPlaceholder)
	redacted = inlineAuthRe.ReplaceAllString(redacted, "${1}"+RedactedPlaceholder)
	redacted = bearerTokenRe.ReplaceAllString(redacted, "Bearer "+RedactedPlaceholder)
	redacted = inlineCookieRe.ReplaceAllString(redacted, "${1}"+RedactedPlaceholder)
	redacted = tokenAssignmentRe.ReplaceAllStringFunc(redacted, func(match string) string {
		subs := tokenAssignmentRe.FindStringSubmatch(match)
		if len(subs) < 3 {
			return match
		}
		prefix := subs[1] + subs[2]
		val := strings.TrimSpace(match[len(prefix):])
		if val == RedactedPlaceholder || val == `"`+RedactedPlaceholder+`"` || val == `'`+RedactedPlaceholder+`'` {
			return match
		}
		return prefix + RedactedPlaceholder
	})
	redacted = doubleQuotedSensitiveRe.ReplaceAllString(redacted, `${1}"`+RedactedPlaceholder+`"`)
	redacted = singleQuotedSensitiveRe.ReplaceAllString(redacted, `${1}'`+RedactedPlaceholder+`'`)

	if maxLength > 0 {
		runes := []rune(redacted)
		if len(runes) > maxLength {
			return string(runes[:maxLength]) + "...[TRUNCATED]"
		}
	}
	return redacted
}

// Data recursively redacts sensitive keys and string values in arbitrary map/slice structures.
func Data(value any, extraSecrets ...string) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, val := range v {
			if IsSensitiveField(k) {
				out[k] = RedactedPlaceholder
			} else {
				out[k] = Data(val, extraSecrets...)
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = Data(item, extraSecrets...)
		}
		return out
	case []string:
		out := make([]string, len(v))
		for i, item := range v {
			out[i] = Text(item, 1000, extraSecrets...)
		}
		return out
	case string:
		return Text(v, 1000, extraSecrets...)
	default:
		return value
	}
}

// Error returns a sanitized string representation of an error.
func Error(err error, maxLength int, extraSecrets ...string) string {
	if err == nil {
		return ""
	}
	if maxLength <= 0 {
		maxLength = 400
	}
	return Text(fmt.Sprintf("%T: %v", err, err), maxLength, extraSecrets...)
}
