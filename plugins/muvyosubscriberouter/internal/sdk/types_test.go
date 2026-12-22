package sdk

import (
	"encoding/json"
	"testing"
)

func TestHostSubscribeUnmarshalVersionRulesPresence(t *testing.T) {
	t.Run("missing version_rules sets VersionRulesPresent=false", func(t *testing.T) {
		raw := []byte(`{"id":1,"name":"Show","type":"电视剧","best_version_full":true,"hold_for_best_version":true}`)
		var s HostSubscribe
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if s.VersionRulesPresent || s.VersionRules != "" {
			t.Fatalf("expected VersionRulesPresent=false, got present=%v rules=%q", s.VersionRulesPresent, s.VersionRules)
		}
		if !s.BestVersionFull || !s.HoldForBestVersion {
			t.Fatalf("expected extended best_version flags parsed, got %+v", s)
		}
	})

	t.Run("empty string or empty array version_rules sets Present=true and empty rules", func(t *testing.T) {
		for _, raw := range [][]byte{
			[]byte(`{"id":2,"name":"Show","version_rules":""}`),
			[]byte(`{"id":3,"name":"Show","version_rules":[]}`),
			[]byte(`{"id":4,"name":"Show","version_rules":null}`),
		} {
			var s HostSubscribe
			if err := json.Unmarshal(raw, &s); err != nil {
				t.Fatalf("unmarshal error: %v", err)
			}
			if !s.VersionRulesPresent || s.VersionRules != "" {
				t.Fatalf("raw=%s -> present=%v rules=%q", string(raw), s.VersionRulesPresent, s.VersionRules)
			}
		}
	})

	t.Run("non-empty string or array version_rules sets Present=true and non-empty rules", func(t *testing.T) {
		for _, raw := range [][]byte{
			[]byte(`{"id":5,"name":"Show","version_rules":"4K,1080P"}`),
			[]byte(`{"id":6,"name":"Show","version_rules":["4K","1080P"]}`),
		} {
			var s HostSubscribe
			if err := json.Unmarshal(raw, &s); err != nil {
				t.Fatalf("unmarshal error: %v", err)
			}
			if !s.VersionRulesPresent || s.VersionRules == "" {
				t.Fatalf("raw=%s -> present=%v rules=%q", string(raw), s.VersionRulesPresent, s.VersionRules)
			}
		}
	})
}
