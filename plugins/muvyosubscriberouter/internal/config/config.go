package config

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const SecretMask = "********"

// StringList unmarshals either a comma-separated string (Python v0.3.1 format) or a JSON string slice.
type StringList []string

func (s *StringList) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*s = nil
		return nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var raw []string
		if err := json.Unmarshal(data, &raw); err != nil {
			return err
		}
		*s = splitClean(raw)
		return nil
	}
	var str string
	if err := json.Unmarshal(data, &str); err != nil {
		return err
	}
	*s = SplitCSV(str)
	return nil
}

func (s StringList) MarshalJSON() ([]byte, error) {
	if s == nil {
		return []byte("[]"), nil
	}
	return json.Marshal([]string(s))
}

// FlexBool accepts JSON booleans, numbers (0/1), or strings ("true"/"false"/"1"/"0"/"yes"/"no").
type FlexBool bool

func (b *FlexBool) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var bv bool
	if err := json.Unmarshal(data, &bv); err == nil {
		*b = FlexBool(bv)
		return nil
	}
	var iv int64
	if err := json.Unmarshal(data, &iv); err == nil {
		*b = FlexBool(iv != 0)
		return nil
	}
	var sv string
	if err := json.Unmarshal(data, &sv); err == nil {
		switch strings.ToLower(strings.TrimSpace(sv)) {
		case "true", "1", "yes", "on":
			*b = true
		case "false", "0", "no", "off", "":
			*b = false
		}
		return nil
	}
	return nil
}

// FlexInt accepts JSON numbers or numeric strings.
type FlexInt int

func (i *FlexInt) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var iv int
	if err := json.Unmarshal(data, &iv); err == nil {
		*i = FlexInt(iv)
		return nil
	}
	var fv float64
	if err := json.Unmarshal(data, &fv); err == nil {
		*i = FlexInt(int(fv))
		return nil
	}
	var sv string
	if err := json.Unmarshal(data, &sv); err == nil {
		sv = strings.TrimSpace(sv)
		if sv == "" {
			return nil
		}
		if parsed, err := strconv.Atoi(sv); err == nil {
			*i = FlexInt(parsed)
		}
	}
	return nil
}

// Config preserves 100% JSON key compatibility with Python plugin.MuvyoSubscribeRouter
// and adds TMDB v3 + polling interval fields for MoviePilot-Neo-Go.
type Config struct {
	Enabled                     FlexBool   `json:"enabled"`
	MVBaseURL                   string     `json:"mv_base_url"`
	MVAPIKey                    string     `json:"mv_api_key"`
	MVAuthScheme                string     `json:"mv_auth_scheme"`
	MVStorage                   string     `json:"mv_storage"`
	MVTimeout                   FlexInt    `json:"mv_timeout"`
	TMDBAPIKey                  string     `json:"tmdb_api_key"`
	TMDBAPIDomain               string     `json:"tmdb_api_domain"`
	TMDBProxyURL                string     `json:"tmdb_proxy_url"`
	PollIntervalSec             FlexInt    `json:"poll_interval_sec"`
	HandleMovies                FlexBool   `json:"handle_movies"`
	SkipBestVersion             FlexBool   `json:"skip_best_version"`
	SkipVersionRules            FlexBool   `json:"skip_version_rules"`
	AllowUnverifiedVersionRules FlexBool   `json:"allow_unverified_version_rules"`
	AllowCompletedLatestSeason  FlexBool   `json:"allow_completed_latest_season"`
	LatestSeasonQuietDays       FlexInt    `json:"latest_season_quiet_days"`
	UserAllowlist               StringList `json:"user_allowlist"`
	UserBlocklist               StringList `json:"user_blocklist"`
	StagingRoot                 string     `json:"staging_root"`
	CloudOrganizeRoot           string     `json:"cloud_organize_root"`
	MV3StrmRoot                 string     `json:"mv3_strm_root"`
	LocalStrmRoot               string     `json:"local_strm_root"`
	EmbyStrmRoot                string     `json:"emby_strm_root"`
	AutoScrapeStrm              FlexBool   `json:"auto_scrape_strm"`
	AutoRefreshEmby             FlexBool   `json:"auto_refresh_emby"`
	SubtitlePolicy              string     `json:"subtitle_policy"`
	FFprobeBinary               string     `json:"ffprobe_binary"`
	FFprobeTimeout              FlexInt    `json:"ffprobe_timeout"`
	FFprobeConcurrency          FlexInt    `json:"ffprobe_concurrency"`
	SearchChannels              StringList `json:"search_channels"`
	SearchEngines               StringList `json:"search_engines"`
	MaxCandidates               FlexInt    `json:"max_candidates"`
	MaxDrillDepth               FlexInt    `json:"max_drill_depth"`
	TriggerStrmGenerate         FlexBool   `json:"trigger_strm_generate"`
	OnSubtitleGateFail          string     `json:"on_subtitle_gate_fail"`
	OnSuccessAction             string     `json:"on_success_action"`
	TriggerPTSearchOnFallback   FlexBool   `json:"trigger_pt_search_on_fallback"`
	Notify                      FlexBool   `json:"notify"`
	DryRun                      FlexBool   `json:"dry_run"`
}

// Default returns the default plugin configuration matching Python v0.3.1 + Go additions.
func Default() Config {
	return Config{
		Enabled:                     false,
		MVBaseURL:                   "",
		MVAPIKey:                    "",
		MVAuthScheme:                "x-api-key",
		MVStorage:                   "115-default",
		MVTimeout:                   30,
		TMDBAPIKey:                  "",
		TMDBAPIDomain:               "api.themoviedb.org",
		TMDBProxyURL:                "",
		PollIntervalSec:             10,
		HandleMovies:                false,
		SkipBestVersion:             true,
		SkipVersionRules:            true,
		AllowUnverifiedVersionRules: false,
		AllowCompletedLatestSeason:  true,
		LatestSeasonQuietDays:       30,
		UserAllowlist:               StringList{},
		UserBlocklist:               StringList{},
		StagingRoot:                 "/mv_staging",
		CloudOrganizeRoot:           "/已整理",
		MV3StrmRoot:                 "/strm",
		LocalStrmRoot:               "",
		EmbyStrmRoot:                "",
		AutoScrapeStrm:              true,
		AutoRefreshEmby:             true,
		SubtitlePolicy:              "auto",
		FFprobeBinary:               "",
		FFprobeTimeout:              45,
		FFprobeConcurrency:          2,
		SearchChannels:              StringList{},
		SearchEngines:               StringList{},
		MaxCandidates:               8,
		MaxDrillDepth:               3,
		TriggerStrmGenerate:         false,
		OnSubtitleGateFail:          "keep_paused",
		OnSuccessAction:             "complete",
		TriggerPTSearchOnFallback:   false,
		Notify:                      true,
		DryRun:                      false,
	}
}

// ParseJSON unmarshals partial or full JSON config on top of Default() and normalizes bounds.
func ParseJSON(raw []byte) (Config, error) {
	return ParseJSONOverlay(Default(), raw)
}

// ParseJSONOverlay unmarshals partial or full JSON config on top of base and normalizes bounds.
func ParseJSONOverlay(base Config, raw []byte) (Config, error) {
	cfg := base
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return cfg, err
		}
	}
	cfg.Normalize()
	return cfg, nil
}

// Normalize enforces default values and safe numeric/enum bounds.
func (c *Config) Normalize() {
	c.MVBaseURL = strings.TrimRight(strings.TrimSpace(c.MVBaseURL), "/")
	c.MVAPIKey = strings.TrimSpace(c.MVAPIKey)
	scheme := strings.ToLower(strings.TrimSpace(c.MVAuthScheme))
	if scheme != "x-api-key" && scheme != "bearer" {
		scheme = "x-api-key"
	}
	c.MVAuthScheme = scheme

	if strings.TrimSpace(c.MVStorage) == "" {
		c.MVStorage = "115-default"
	} else {
		c.MVStorage = strings.TrimSpace(c.MVStorage)
	}
	if c.MVTimeout < 5 {
		if c.MVTimeout == 0 {
			c.MVTimeout = 30
		} else {
			c.MVTimeout = 5
		}
	}

	c.TMDBAPIKey = strings.TrimSpace(c.TMDBAPIKey)
	c.TMDBAPIDomain = strings.TrimSpace(c.TMDBAPIDomain)
	if c.TMDBAPIDomain == "" {
		c.TMDBAPIDomain = "api.themoviedb.org"
	}
	c.TMDBProxyURL = strings.TrimSpace(c.TMDBProxyURL)

	if c.PollIntervalSec == 0 {
		c.PollIntervalSec = 10
	} else if c.PollIntervalSec < 5 {
		c.PollIntervalSec = 5
	} else if c.PollIntervalSec > 3600 {
		c.PollIntervalSec = 3600
	}

	if c.LatestSeasonQuietDays == 0 {
		c.LatestSeasonQuietDays = 30
	} else if c.LatestSeasonQuietDays < 7 {
		c.LatestSeasonQuietDays = 7
	} else if c.LatestSeasonQuietDays > 365 {
		c.LatestSeasonQuietDays = 365
	}

	c.UserAllowlist = splitClean(c.UserAllowlist)
	c.UserBlocklist = splitClean(c.UserBlocklist)
	c.SearchChannels = splitClean(c.SearchChannels)
	c.SearchEngines = splitClean(c.SearchEngines)

	c.StagingRoot = strings.TrimSpace(c.StagingRoot)
	if c.StagingRoot == "" {
		c.StagingRoot = "/mv_staging"
	}
	c.CloudOrganizeRoot = strings.TrimSpace(c.CloudOrganizeRoot)
	if c.CloudOrganizeRoot == "" {
		c.CloudOrganizeRoot = "/已整理"
	}
	c.MV3StrmRoot = strings.TrimSpace(c.MV3StrmRoot)
	if c.MV3StrmRoot == "" {
		c.MV3StrmRoot = "/strm"
	}
	c.LocalStrmRoot = strings.TrimSpace(c.LocalStrmRoot)
	c.EmbyStrmRoot = strings.TrimSpace(c.EmbyStrmRoot)

	pol := strings.ToLower(strings.TrimSpace(c.SubtitlePolicy))
	if pol != "auto" && pol != "required" {
		pol = "auto"
	}
	c.SubtitlePolicy = pol

	c.FFprobeBinary = strings.TrimSpace(c.FFprobeBinary)
	if c.FFprobeTimeout == 0 {
		c.FFprobeTimeout = 45
	} else if c.FFprobeTimeout < 5 {
		c.FFprobeTimeout = 5
	}
	if c.FFprobeConcurrency == 0 {
		c.FFprobeConcurrency = 2
	} else if c.FFprobeConcurrency < 1 {
		c.FFprobeConcurrency = 1
	} else if c.FFprobeConcurrency > 4 {
		c.FFprobeConcurrency = 4
	}

	if c.MaxCandidates == 0 {
		c.MaxCandidates = 8
	} else if c.MaxCandidates < 1 {
		c.MaxCandidates = 1
	} else if c.MaxCandidates > 20 {
		c.MaxCandidates = 20
	}
	if c.MaxDrillDepth == 0 {
		c.MaxDrillDepth = 3
	} else if c.MaxDrillDepth < 1 {
		c.MaxDrillDepth = 1
	} else if c.MaxDrillDepth > 6 {
		c.MaxDrillDepth = 6
	}

	failAct := strings.ToLower(strings.TrimSpace(c.OnSubtitleGateFail))
	if failAct != "keep_paused" && failAct != "fallback_pt" {
		failAct = "keep_paused"
	}
	c.OnSubtitleGateFail = failAct

	okAct := strings.ToLower(strings.TrimSpace(c.OnSuccessAction))
	if okAct != "complete" && okAct != "pause" {
		okAct = "complete"
	}
	c.OnSuccessAction = okAct
}

// MaskProxyURL masks embedded userinfo (user:pass@) in a proxy URL while keeping host/port visible.
func MaskProxyURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		if strings.Contains(trimmed, "@") {
			return SecretMask
		}
		return trimmed
	}
	if strings.Contains(u.Fragment, "@") || (!strings.Contains(trimmed, "://") && strings.Contains(trimmed, "@")) {
		return SecretMask
	}
	if u.User == nil {
		return trimmed
	}
	if strings.Count(trimmed, "@") > 1 {
		return SecretMask
	}
	var b strings.Builder
	if u.Scheme != "" {
		b.WriteString(u.Scheme)
		b.WriteString("://")
	}
	b.WriteString("***:***@")
	b.WriteString(u.Host)
	if u.Path != "" {
		b.WriteString(u.Path)
	}
	if u.RawQuery != "" {
		b.WriteByte('?')
		b.WriteString(u.RawQuery)
	}
	if u.Fragment != "" {
		b.WriteByte('#')
		b.WriteString(u.Fragment)
	}
	return b.String()
}

// Masked returns a copy safe for API responses where non-empty secrets and proxy credentials are masked.
func (c Config) Masked() Config {
	out := c
	if out.MVAPIKey != "" {
		out.MVAPIKey = SecretMask
	}
	if out.TMDBAPIKey != "" {
		out.TMDBAPIKey = SecretMask
	}
	out.TMDBProxyURL = MaskProxyURL(out.TMDBProxyURL)
	return out
}

// MergeSecrets retains previous secrets when the incoming value is empty or the mask string.
func (c *Config) MergeSecrets(prev Config) {
	if c.MVAPIKey == "" || c.MVAPIKey == SecretMask {
		c.MVAPIKey = prev.MVAPIKey
	}
	if c.TMDBAPIKey == "" || c.TMDBAPIKey == SecretMask {
		c.TMDBAPIKey = prev.TMDBAPIKey
	}
	if prev.TMDBProxyURL != "" && c.TMDBProxyURL != "" {
		prevMasked := MaskProxyURL(prev.TMDBProxyURL)
		if prevMasked != prev.TMDBProxyURL && (c.TMDBProxyURL == prevMasked || c.TMDBProxyURL == SecretMask || strings.Contains(c.TMDBProxyURL, "***:***@")) {
			c.TMDBProxyURL = prev.TMDBProxyURL
		}
	}
}

// Secrets returns all configured non-empty secrets for redaction.
func (c Config) Secrets() []string {
	var out []string
	if c.MVAPIKey != "" {
		out = append(out, c.MVAPIKey)
	}
	if c.TMDBAPIKey != "" {
		out = append(out, c.TMDBAPIKey)
	}
	if c.TMDBProxyURL != "" {
		if u, err := url.Parse(c.TMDBProxyURL); err == nil && u.User != nil {
			if pwd, ok := u.User.Password(); ok && pwd != "" {
				out = append(out, pwd)
			}
			if user := u.User.Username(); user != "" {
				out = append(out, user+":"+func() string { p, _ := u.User.Password(); return p }())
			}
		}
	}
	return out
}

// UserAllowed checks allowlist/blocklist rules matching Python v0.3.1.
func (c Config) UserAllowed(username string) bool {
	u := strings.TrimSpace(username)
	if len(c.UserAllowlist) > 0 && !containsString(c.UserAllowlist, u) {
		return false
	}
	if len(c.UserBlocklist) > 0 && containsString(c.UserBlocklist, u) {
		return false
	}
	return true
}

func containsString(list []string, target string) bool {
	for _, v := range list {
		if v == target {
			return true
		}
	}
	return false
}

func SplitCSV(raw string) []string {
	replaced := strings.ReplaceAll(raw, "，", ",")
	parts := strings.Split(replaced, ",")
	return splitClean(parts)
}

func splitClean(items []string) []string {
	out := make([]string, 0, len(items))
	for _, p := range items {
		trimmed := strings.TrimSpace(p)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// Path guard constants & helpers (strictly equivalent to Python pipeline.py)

var categorySuffixes = map[string]struct{}{
	"series": {}, "tv": {}, "movies": {}, "movie": {}, "anime": {}, "电视剧": {}, "电影": {},
}

var nonShowCategoryDirs = map[string]struct{}{
	"anime": {}, "series": {}, "tv": {}, "movies": {}, "movie": {}, "kids": {},
	"documentary": {}, "documentaries": {}, "variety": {},
	"电视剧": {}, "电影": {}, "动漫": {}, "动画": {}, "剧集": {}, "儿童": {}, "综艺": {}, "纪录片": {},
}

func NormalizeCloudPath(p string) string {
	raw := strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	if raw == "" {
		return ""
	}
	var parts []string
	for _, seg := range strings.Split(raw, "/") {
		if seg != "" {
			parts = append(parts, seg)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "/" + strings.Join(parts, "/")
}

func HasDotSegments(p string) bool {
	raw := strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	if raw == "" {
		return false
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

func HasControlChars(text string) bool {
	for _, r := range text {
		if r < 32 || r == 127 {
			return true
		}
	}
	return false
}

func LooksLikeCloudMediaPath(p string) bool {
	norm := NormalizeCloudPath(p)
	if norm == "" {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(norm, "/"), "/")
	lowered := strings.ToLower(norm)
	for _, seg := range parts {
		if seg == "已整理" || seg == "未整理" {
			return true
		}
		lp := strings.ToLower(seg)
		if lp == "cloud-media" || lp == "115-media" {
			return true
		}
	}
	return strings.Contains(lowered, "/media/cloud-media") ||
		strings.Contains(lowered, "/cloud/media") ||
		strings.Contains(lowered, "/115/media")
}

func LooksLikeStrmSidePath(p string) bool {
	norm := NormalizeCloudPath(p)
	if norm == "" || LooksLikeCloudMediaPath(norm) {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(norm, "/"), "/")
	lowered := strings.ToLower(norm)
	for _, seg := range parts {
		lp := strings.ToLower(seg)
		if lp == "strm" ||
			strings.HasPrefix(lp, "strm-") ||
			strings.HasPrefix(lp, "strm_") ||
			strings.HasSuffix(lp, "-strm") ||
			strings.HasSuffix(lp, "_strm") ||
			strings.Contains(lp, "-strm-") ||
			strings.Contains(lp, "_strm_") {
			return true
		}
	}
	return strings.Contains(lowered, "/cloud-strm") || strings.Contains(lowered, "/mv3/strm")
}

func IsPureCategoryRelPath(rel string) bool {
	var segs []string
	for _, s := range strings.Split(rel, "/") {
		trimmed := strings.ToLower(strings.TrimSpace(s))
		if trimmed != "" {
			segs = append(segs, trimmed)
		}
	}
	if len(segs) == 0 {
		return false
	}
	for _, seg := range segs {
		if _, ok := nonShowCategoryDirs[seg]; !ok {
			return false
		}
	}
	return true
}

func IsNonShowCategoryDir(name string) bool {
	_, ok := nonShowCategoryDirs[strings.ToLower(strings.TrimSpace(name))]
	return ok
}

func validateOptionalStrmRoot(rawPath, fieldName string, errs *[]string) {
	raw := strings.TrimSpace(rawPath)
	if raw == "" {
		return
	}
	if HasDotSegments(raw) {
		*errs = append(*errs, fieldName+"_must_not_contain_dot_segments")
	}
	norm := NormalizeCloudPath(raw)
	if norm == "" {
		*errs = append(*errs, fieldName+"_must_be_explicit_strm_path")
		return
	}
	if LooksLikeCloudMediaPath(norm) {
		*errs = append(*errs, fieldName+"_must_not_be_cloud_media_path")
	}
	if !LooksLikeStrmSidePath(norm) {
		*errs = append(*errs, fieldName+"_must_be_explicit_strm_path")
	}
	lastSeg := strings.ToLower(norm[strings.LastIndex(norm, "/")+1:])
	if _, ok := categorySuffixes[lastSeg]; ok {
		*errs = append(*errs, fieldName+"_must_not_append_category")
	}
}

// ValidateRouterPaths enforces strict separation between staging, cloud organize, and STRM roots.
func ValidateRouterPaths(stagingRoot, cloudOrganizeRoot, mv3StrmRoot, localStrmRoot, embyStrmRoot string) []string {
	var errs []string
	if HasDotSegments(stagingRoot) {
		errs = append(errs, "staging_root_must_not_contain_dot_segments")
	}
	if HasDotSegments(cloudOrganizeRoot) {
		errs = append(errs, "cloud_organize_root_must_not_contain_dot_segments")
	}
	if HasDotSegments(mv3StrmRoot) {
		errs = append(errs, "mv3_strm_root_must_not_contain_dot_segments")
	}

	sRoot := NormalizeCloudPath(stagingRoot)
	oRoot := NormalizeCloudPath(cloudOrganizeRoot)
	strmRoot := NormalizeCloudPath(mv3StrmRoot)

	if sRoot == "" {
		errs = append(errs, "staging_root_required")
	} else if LooksLikeStrmSidePath(sRoot) {
		errs = append(errs, "staging_root_must_not_be_strm_side")
	}

	if oRoot == "" {
		errs = append(errs, "cloud_organize_root_required")
	} else {
		if LooksLikeStrmSidePath(oRoot) {
			errs = append(errs, "cloud_organize_root_must_not_be_strm_side")
		}
		lastSeg := strings.ToLower(oRoot[strings.LastIndex(oRoot, "/")+1:])
		if _, ok := categorySuffixes[lastSeg]; ok {
			errs = append(errs, "cloud_organize_root_must_not_append_category")
		}
	}

	if strmRoot == "" {
		errs = append(errs, "mv3_strm_root_required")
	} else {
		if LooksLikeCloudMediaPath(strmRoot) {
			errs = append(errs, "mv3_strm_root_must_not_be_cloud_media_path")
		}
		if !LooksLikeStrmSidePath(strmRoot) {
			errs = append(errs, "mv3_strm_root_must_be_explicit_strm_path")
		}
		lastStrm := strings.ToLower(strmRoot[strings.LastIndex(strmRoot, "/")+1:])
		if _, ok := categorySuffixes[lastStrm]; ok {
			errs = append(errs, "mv3_strm_root_must_not_append_category")
		}
	}

	if oRoot != "" && strmRoot != "" && (oRoot == strmRoot || strings.HasPrefix(oRoot, strmRoot+"/") || strings.HasPrefix(strmRoot, oRoot+"/")) {
		errs = append(errs, "cloud_organize_root_and_mv3_strm_root_must_not_overlap")
	}

	validateOptionalStrmRoot(localStrmRoot, "local_strm_root", &errs)
	validateOptionalStrmRoot(embyStrmRoot, "emby_strm_root", &errs)

	return dedupeSorted(errs)
}

func (c Config) ValidatePaths() []string {
	return ValidateRouterPaths(c.StagingRoot, c.CloudOrganizeRoot, c.MV3StrmRoot, c.LocalStrmRoot, c.EmbyStrmRoot)
}

func InspectStagingRootWarnings(stagingRoot string) []string {
	norm := NormalizeCloudPath(stagingRoot)
	if norm == "" {
		return nil
	}
	parts := strings.Split(strings.TrimPrefix(norm, "/"), "/")
	var warnings []string
	if len(parts) > 0 && parts[0] == "未整理" {
		warnings = append(warnings, "staging_root_under_unorganized_monitor_risk")
	}
	for _, seg := range parts {
		ls := strings.ToLower(seg)
		if ls == "mp-router" || strings.HasSuffix(ls, "-router") {
			warnings = append(warnings, "staging_root_contains_router_suffix_risk")
			break
		}
	}
	return warnings
}

// IsPathStrictlyWithinRoot resolves symlinks (when present) and checks target is strictly inside root.
func IsPathStrictlyWithinRoot(targetPath, rootPath string) bool {
	rawTarget := strings.TrimSpace(targetPath)
	rawRoot := strings.TrimSpace(rootPath)
	if rawTarget == "" || rawRoot == "" {
		return false
	}
	if HasControlChars(rawTarget) || HasControlChars(rawRoot) {
		return false
	}
	if HasDotSegments(rawTarget) || HasDotSegments(rawRoot) {
		return false
	}
	realRoot := evalSymlinksBestEffort(rawRoot)
	realTarget := evalSymlinksBestEffort(rawTarget)
	if realRoot == "" || realTarget == "" || realTarget == realRoot {
		return false
	}
	rel, err := filepath.Rel(realRoot, realTarget)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return false
	}
	return true
}

func evalSymlinksBestEffort(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	// Resolve deepest existing ancestor to catch symlink escapes even before leaf is created.
	cur := abs
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(abs)
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, tail...)
			return filepath.Join(parts...)
		}
	}
}

func dedupeSorted(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, s := range items {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
