package redaction

import (
	"errors"
	"strings"
	"testing"
)

func TestRedactSensitiveText(t *testing.T) {
	cases := []struct {
		name     string
		in       string
		secrets  []string
		mustHide []string
		mustKeep []string
	}{
		{
			name:     "redirect url",
			in:       "probing http://mv3.local:7811/redirect?path=/a/b.mkv&pickcode=abc123456 failed",
			mustHide: []string{"abc123456", "/redirect?path="},
			mustKeep: []string{"<redacted-redirect-url>", "failed"},
		},
		{
			name:     "share path url",
			in:       "share https://115cdn.com/s/sw3abcd1234?password=9x8y failed",
			mustHide: []string{"sw3abcd1234", "9x8y"},
			mustKeep: []string{"https://115cdn.com/s/[REDACTED]"},
		},
		{
			name:     "query params",
			in:       "GET https://api.themoviedb.org/3/tv/123?api_key=tmdb_secret_999&token=tok_xyz&pickcode=pc888",
			mustHide: []string{"tmdb_secret_999", "tok_xyz", "pc888"},
			mustKeep: []string{"api_key=[REDACTED]", "token=[REDACTED]", "pickcode=[REDACTED]"},
		},
		{
			name:     "auth headers and bearer",
			in:       "Authorization: Bearer super_secret_token_123\nX-API-Key: mv_key_abc\nCookie: UID=12345; CID=67890; Secure",
			mustHide: []string{"super_secret_token_123", "mv_key_abc", "12345", "67890"},
			mustKeep: []string{"[REDACTED]"},
		},
		{
			name:     "json quoted fields",
			in:       `{"mv_api_key":"mv_sec_1","tmdb_api_key":"tm_sec_2","share_code":"sw9999","receive_code":"ab12","pickcode":"pc777","title":"ok"}`,
			mustHide: []string{"mv_sec_1", "tm_sec_2", "sw9999", "ab12", "pc777"},
			mustKeep: []string{`"title":"ok"`, `"[REDACTED]"`},
		},
		{
			name:     "extra secrets literal replacement",
			in:       "upstream error with custom_key_val_42 in message",
			secrets:  []string{"custom_key_val_42"},
			mustHide: []string{"custom_key_val_42"},
			mustKeep: []string{"[REDACTED]"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := Text(tc.in, 1000, tc.secrets...)
			for _, h := range tc.mustHide {
				if strings.Contains(out, h) {
					t.Errorf("expected %q to be redacted, got: %s", h, out)
				}
			}
			for _, k := range tc.mustKeep {
				if !strings.Contains(out, k) {
					t.Errorf("expected %q to remain in output, got: %s", k, out)
				}
			}
		})
	}
}

func TestRedactSensitiveData(t *testing.T) {
	in := map[string]any{
		"mv_api_key":   "secret_mv",
		"tmdb_api_key": "secret_tmdb",
		"share_code":   "sw12345",
		"receive_code": "a1b2",
		"pickcode":     "pc12345",
		"cookie":       "SID=xyz",
		"nested": map[string]any{
			"token":    "tok123",
			"safe_msg": "url https://115.com/s/sw8888?pwd=1234",
		},
		"items": []any{"ok", "Authorization: Bearer abc999"},
	}

	out := Data(in).(map[string]any)
	for _, k := range []string{"mv_api_key", "tmdb_api_key", "share_code", "receive_code", "pickcode", "cookie"} {
		if out[k] != RedactedPlaceholder {
			t.Errorf("key %s = %v, want %s", k, out[k], RedactedPlaceholder)
		}
	}
	nested := out["nested"].(map[string]any)
	if nested["token"] != RedactedPlaceholder {
		t.Errorf("nested token = %v", nested["token"])
	}
	if strings.Contains(nested["safe_msg"].(string), "sw8888") {
		t.Errorf("nested safe_msg leaked share code: %v", nested["safe_msg"])
	}
	items := out["items"].([]any)
	if strings.Contains(items[1].(string), "abc999") {
		t.Errorf("items[1] leaked bearer token: %v", items[1])
	}
}

func TestShortHashAndError(t *testing.T) {
	if got := ShortHash(""); got != "" {
		t.Fatalf("ShortHash empty = %q", got)
	}
	h := ShortHash("test")
	if len(h) != 8 {
		t.Fatalf("ShortHash len = %d, want 8", len(h))
	}
	errStr := Error(errors.New("failed with api_key=my_secret_123"), 400)
	if strings.Contains(errStr, "my_secret_123") {
		t.Fatalf("Error leaked secret: %s", errStr)
	}
}
