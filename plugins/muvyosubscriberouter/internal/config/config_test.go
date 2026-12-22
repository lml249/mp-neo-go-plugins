package config

import (
	"slices"
	"testing"
)

func TestValidateRouterPaths(t *testing.T) {
	// Valid default paths
	if errs := ValidateRouterPaths("/mv_staging", "/已整理", "/strm", "/mnt/cloud-strm", "/emby-strm"); len(errs) != 0 {
		t.Fatalf("expected valid paths, got errors: %v", errs)
	}

	// Bare /series is NOT a valid STRM root
	errs := ValidateRouterPaths("/mv_staging", "/已整理", "/series", "", "")
	if !slices.Contains(errs, "mv3_strm_root_must_be_explicit_strm_path") {
		t.Errorf("expected bare /series rejection, got: %v", errs)
	}
	if !slices.Contains(errs, "mv3_strm_root_must_not_append_category") {
		t.Errorf("expected category suffix rejection, got: %v", errs)
	}

	// Cloud organize root must not be STRM side or append /series
	errs = ValidateRouterPaths("/mv_staging", "/已整理/series", "/strm", "", "")
	if !slices.Contains(errs, "cloud_organize_root_must_not_append_category") {
		t.Errorf("expected /已整理/series rejection, got: %v", errs)
	}

	// Cloud organize root and STRM root mixed
	errs = ValidateRouterPaths("/mv_staging", "/strm", "/strm", "", "")
	if !slices.Contains(errs, "cloud_organize_root_must_not_be_strm_side") {
		t.Errorf("expected mixed organize/strm rejection, got: %v", errs)
	}

	// Dot segments
	errs = ValidateRouterPaths("/mv_staging/../evil", "/已整理", "/strm/../etc", "/mnt/strm/..", "")
	for _, want := range []string{
		"staging_root_must_not_contain_dot_segments",
		"mv3_strm_root_must_not_contain_dot_segments",
		"local_strm_root_must_not_contain_dot_segments",
	} {
		if !slices.Contains(errs, want) {
			t.Errorf("expected %s, got: %v", want, errs)
		}
	}
}

func TestConfigParseAndSecretMerge(t *testing.T) {
	raw := []byte(`{
		"enabled": "true",
		"mv_base_url": "http://mv3.local:7811/",
		"mv_api_key": "secret_mv_1",
		"tmdb_api_key": "secret_tmdb_1",
		"user_allowlist": "alice, bob，carol",
		"search_engines": ["pansou"],
		"poll_interval_sec": "3"
	}`)
	cfg, err := ParseJSON(raw)
	if err != nil {
		t.Fatalf("ParseJSON error: %v", err)
	}
	if !bool(cfg.Enabled) {
		t.Errorf("expected enabled=true")
	}
	if cfg.MVBaseURL != "http://mv3.local:7811" {
		t.Errorf("MVBaseURL = %q", cfg.MVBaseURL)
	}
	if cfg.PollIntervalSec != 5 {
		t.Errorf("PollIntervalSec = %d, want clamped min 5", cfg.PollIntervalSec)
	}
	if len(cfg.UserAllowlist) != 3 || cfg.UserAllowlist[1] != "bob" || cfg.UserAllowlist[2] != "carol" {
		t.Errorf("UserAllowlist = %v", cfg.UserAllowlist)
	}

	masked := cfg.Masked()
	if masked.MVAPIKey != SecretMask || masked.TMDBAPIKey != SecretMask {
		t.Errorf("expected masked secrets, got %q / %q", masked.MVAPIKey, masked.TMDBAPIKey)
	}

	// Merging masked/empty update preserves original secrets
	updated := masked
	updated.TMDBAPIKey = ""
	updated.MergeSecrets(cfg)
	if updated.MVAPIKey != "secret_mv_1" || updated.TMDBAPIKey != "secret_tmdb_1" {
		t.Errorf("MergeSecrets failed: %q / %q", updated.MVAPIKey, updated.TMDBAPIKey)
	}
}

func TestTMDBProxyURLMaskAndMerge(t *testing.T) {
	cfg := Default()
	cfg.TMDBProxyURL = "http://alice:super_pass_123@192.0.2.10:8888"

	masked := cfg.Masked()
	if masked.TMDBProxyURL != "http://***:***@192.0.2.10:8888" {
		t.Fatalf("Masked TMDBProxyURL = %q, want http://***:***@192.0.2.10:8888", masked.TMDBProxyURL)
	}

	// Submitting masked proxy URL retains original credentials
	roundtrip := masked
	roundtrip.MergeSecrets(cfg)
	if roundtrip.TMDBProxyURL != cfg.TMDBProxyURL {
		t.Fatalf("MergeSecrets lost proxy credentials: got %q", roundtrip.TMDBProxyURL)
	}

	// Submitting explicit empty clears proxy URL
	cleared := Default()
	cleared.TMDBProxyURL = ""
	cleared.MergeSecrets(cfg)
	if cleared.TMDBProxyURL != "" {
		t.Fatalf("expected explicit empty to clear proxy URL, got %q", cleared.TMDBProxyURL)
	}

	// Submitting plain proxy URL without credentials keeps it as-is
	plain := Default()
	plain.TMDBProxyURL = "http://192.0.2.10:8888"
	if plain.Masked().TMDBProxyURL != "http://192.0.2.10:8888" {
		t.Fatalf("plain proxy URL should not be altered: %q", plain.Masked().TMDBProxyURL)
	}
	plain.MergeSecrets(cfg)
	if plain.TMDBProxyURL != "http://192.0.2.10:8888" {
		t.Fatalf("explicit new plain proxy URL should overwrite old: %q", plain.TMDBProxyURL)
	}

	// Unparseable or ambiguous URL containing '@' conservatively returns SecretMask and merges back
	for _, rawProxy := range []string{
		"http://user:p@ss#bad@192.0.2.10:8888",
		"http://user:pass@192.0.2.10:badport",
		"user:pass@192.0.2.10:8888",
		"http://user:123#abc@192.0.2.10:8888",
	} {
		badProxy := Default()
		badProxy.TMDBProxyURL = rawProxy
		if got := badProxy.Masked().TMDBProxyURL; got != SecretMask {
			t.Fatalf("ambiguous/unparseable proxy URL %q -> %q, want %q", rawProxy, got, SecretMask)
		}
		overlay, err := ParseJSONOverlay(badProxy, []byte(`{"tmdb_proxy_url":"********"}`))
		if err != nil {
			t.Fatalf("ParseJSONOverlay error: %v", err)
		}
		overlay.MergeSecrets(badProxy)
		if overlay.TMDBProxyURL != badProxy.TMDBProxyURL {
			t.Fatalf("MergeSecrets did not retain proxy URL %q: got %q", rawProxy, overlay.TMDBProxyURL)
		}
	}
}
