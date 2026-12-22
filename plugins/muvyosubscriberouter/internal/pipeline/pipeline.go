package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/completion"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/config"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/mvclient"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/redaction"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/selector"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/subgate"
)

var (
	seasonDirRe     = regexp.MustCompile(`(?i)^(?:season[\s._-]*\d+|s\d{1,3}|specials?|第\s*\d+\s*季)$`)
	unsafeSegCharRe = regexp.MustCompile(`[\\/:*?"<>|\s]+`)
	multiUnderscore = regexp.MustCompile(`_+`)

	ErrSubscribeDrifted = errors.New("subscribe_state_drifted")
	ErrStopped          = errors.New("plugin_stopped")
)

type MuvyoClient interface {
	selector.SearchClient
	APIKey() string
	Ensure115Folder(ctx context.Context, targetPath string, shouldStop func() bool) (mvclient.EnsureFolderResult, error)
	ReceiveShare(ctx context.Context, shareCode string, fileIDs []string, targetPath, receiveCode string) (mvclient.ReceiveShareResult, error)
	BrowseCloudFolder(ctx context.Context, folderID, cloudPath string, limit int) (mvclient.BrowseResult, error)
	OrganizeTransfer(ctx context.Context, req mvclient.OrganizeRequest) (mvclient.OrganizeResult, error)
	GenerateStrm(ctx context.Context, req mvclient.GenerateStrmRequest) (mvclient.GenerateStrmResult, error)
	BuildRedirectProbeURL(cloudPath, pickcode string) string
}

type RouterConfig struct {
	StagingRoot           string
	CloudOrganizeRoot     string
	MV3StrmRoot           string
	LocalStrmRoot         string
	EmbyStrmRoot          string
	AutoRefreshEmby       bool
	SubtitlePolicy        string
	FFprobeBinary         string
	FFprobeTimeout        time.Duration
	FFprobeConcurrency    int
	SearchChannels        []string
	SearchEngines         []string
	MaxCandidates         int
	MaxDrillDepth         int
	MaxReceiveCandidates  int
	TriggerStrmGenerate   bool
	DryRun                bool
	StagingSettleAttempts int
	StagingSettleInterval time.Duration
	StrmSettleAttempts    int
	StrmSettleInterval    time.Duration
}

func RouterConfigFromPluginConfig(cfg config.Config, dryRunOverride *bool) RouterConfig {
	dryRun := bool(cfg.DryRun)
	if dryRunOverride != nil {
		dryRun = *dryRunOverride
	}
	return RouterConfig{
		StagingRoot:           cfg.StagingRoot,
		CloudOrganizeRoot:     cfg.CloudOrganizeRoot,
		MV3StrmRoot:           cfg.MV3StrmRoot,
		LocalStrmRoot:         cfg.LocalStrmRoot,
		EmbyStrmRoot:          cfg.EmbyStrmRoot,
		AutoRefreshEmby:       bool(cfg.AutoRefreshEmby),
		SubtitlePolicy:        cfg.SubtitlePolicy,
		FFprobeBinary:         cfg.FFprobeBinary,
		FFprobeTimeout:        time.Duration(cfg.FFprobeTimeout) * time.Second,
		FFprobeConcurrency:    int(cfg.FFprobeConcurrency),
		SearchChannels:        append([]string(nil), cfg.SearchChannels...),
		SearchEngines:         append([]string(nil), cfg.SearchEngines...),
		MaxCandidates:         int(cfg.MaxCandidates),
		MaxDrillDepth:         int(cfg.MaxDrillDepth),
		MaxReceiveCandidates:  3,
		TriggerStrmGenerate:   bool(cfg.TriggerStrmGenerate),
		DryRun:                dryRun,
		StagingSettleAttempts: 6,
		StagingSettleInterval: 2 * time.Second,
		StrmSettleAttempts:    5,
		StrmSettleInterval:    2 * time.Second,
	}
}

type Result struct {
	Status        string         `json:"status"`
	Reason        string         `json:"reason"`
	StagingPath   string         `json:"staging_path"`
	VideoCount    int            `json:"video_count"`
	Episodes      []int          `json:"episodes"`
	SubtitleAudit map[string]any `json:"subtitle_audit,omitempty"`
	Diagnostics   map[string]any `json:"diagnostics,omitempty"`
}

func (r Result) Sanitized(extraSecrets ...string) map[string]any {
	out := map[string]any{
		"status":       r.Status,
		"reason":       redaction.Text(r.Reason, 300, extraSecrets...),
		"staging_path": redaction.Text(r.StagingPath, 300, extraSecrets...),
		"video_count":  r.VideoCount,
		"episodes":     append([]int(nil), r.Episodes...),
	}
	if len(r.SubtitleAudit) > 0 {
		out["subtitle_audit"] = redaction.Data(r.SubtitleAudit, extraSecrets...)
	}
	if len(r.Diagnostics) > 0 {
		out["diagnostics"] = redaction.Data(r.Diagnostics, extraSecrets...)
	}
	return out
}

type EmbyRefreshFunc func(ctx context.Context, embyPaths []string) (map[string]any, error)

type RunOptions struct {
	TMDBID            int
	Config            RouterConfig
	RunID             string
	ProbeRunner       subgate.ProbeRunner
	ShouldStop        func() bool
	OnBeforeReceive   func() error
	SleepFunc         func(time.Duration)
	EmbyRefreshRunner EmbyRefreshFunc
	PathExistsFunc    func(string) bool
}

type StrmTarget struct {
	ScrapeDir        string
	LocalRefreshDirs []string
	EmbyRefreshDirs  []string
}

func ResolvePostProcessStrmTargets(resolvedStrmDirs, resolvedTargetDirs []string, mv3StrmRoot, cloudOrganizeRoot, localStrmRoot, embyStrmRoot, mediaKind string) ([]StrmTarget, []string, []string) {
	normMV3 := config.NormalizeCloudPath(mv3StrmRoot)
	normOrg := config.NormalizeCloudPath(cloudOrganizeRoot)
	normLocal := config.NormalizeCloudPath(localStrmRoot)
	normEmby := config.NormalizeCloudPath(embyStrmRoot)
	if normEmby == "" {
		normEmby = normLocal
	}

	if normEmby == "" {
		return nil, nil, []string{"strm_post_process_skipped_emby_and_local_strm_root_empty"}
	}

	var relPaths []string
	for _, raw := range resolvedStrmDirs {
		if rel := extractSafeRelPath(raw, normMV3); rel != "" && !config.IsPureCategoryRelPath(rel) {
			relPaths = appendUnique(relPaths, rel)
		}
	}
	if len(relPaths) == 0 {
		for _, raw := range resolvedTargetDirs {
			if rel := extractSafeRelPath(raw, normOrg); rel != "" && !config.IsPureCategoryRelPath(rel) {
				relPaths = appendUnique(relPaths, rel)
			}
		}
	}

	kindNorm := strings.ToLower(strings.TrimSpace(mediaKind))
	if kindNorm == "" {
		kindNorm = "tv"
	}

	byKey := make(map[string]*StrmTarget)
	var order []string
	for _, rel := range relPaths {
		if config.IsPureCategoryRelPath(rel) {
			continue
		}
		segs := strings.Split(rel, "/")
		scrapeRel := rel
		refreshRels := []string{rel}
		if kindNorm == "tv" && len(segs) >= 2 && seasonDirRe.MatchString(strings.TrimSpace(segs[len(segs)-1])) {
			parentSegs := segs[:len(segs)-1]
			parentTail := strings.ToLower(strings.TrimSpace(parentSegs[len(parentSegs)-1]))
			parentRel := strings.Join(parentSegs, "/")
			if parentTail != "" && !config.IsNonShowCategoryDir(parentTail) && !config.IsPureCategoryRelPath(parentRel) {
				scrapeRel = parentRel
				refreshRels = []string{scrapeRel, rel}
			}
		}

		baseLocal := normLocal
		if baseLocal == "" {
			baseLocal = normEmby
		}
		scrapeDir := baseLocal + "/" + scrapeRel
		var localDirs, embyDirs []string
		for _, r := range refreshRels {
			if normLocal != "" {
				localDirs = append(localDirs, normLocal+"/"+r)
			}
			embyDirs = append(embyDirs, normEmby+"/"+r)
		}

		entry, exists := byKey[scrapeDir]
		if !exists {
			entry = &StrmTarget{ScrapeDir: scrapeDir}
			byKey[scrapeDir] = entry
			order = append(order, scrapeDir)
		}
		for _, d := range localDirs {
			entry.LocalRefreshDirs = appendUnique(entry.LocalRefreshDirs, d)
		}
		for _, d := range embyDirs {
			entry.EmbyRefreshDirs = appendUnique(entry.EmbyRefreshDirs, d)
		}
	}

	var targets []StrmTarget
	var embyRefreshDirs []string
	for _, k := range order {
		t := *byKey[k]
		targets = append(targets, t)
		for _, p := range t.EmbyRefreshDirs {
			embyRefreshDirs = appendUnique(embyRefreshDirs, p)
		}
	}
	if len(targets) == 0 {
		return nil, nil, []string{"strm_post_process_skipped_missing_scoped_target_dir"}
	}
	return targets, embyRefreshDirs, nil
}

func extractSafeRelPath(fullPath, prefixRoot string) string {
	raw := strings.TrimSpace(fullPath)
	if raw == "" || prefixRoot == "" || config.HasControlChars(raw) || config.HasDotSegments(raw) {
		return ""
	}
	normP := config.NormalizeCloudPath(raw)
	if normP == "" || !strings.HasPrefix(normP, prefixRoot+"/") {
		return ""
	}
	rel := strings.Trim(normP[len(prefixRoot)+1:], "/")
	if rel == "" || config.HasControlChars(rel) || config.HasDotSegments(rel) {
		return ""
	}
	var segs []string
	for _, s := range strings.Split(rel, "/") {
		if s == "." || s == ".." {
			return ""
		}
		if s != "" {
			segs = append(segs, s)
		}
	}
	if len(segs) == 0 {
		return ""
	}
	return strings.Join(segs, "/")
}

func safeFolderSegment(text string, maxLen int) string {
	cleaned := unsafeSegCharRe.ReplaceAllString(strings.TrimSpace(text), "_")
	cleaned = strings.Trim(multiUnderscore.ReplaceAllString(cleaned, "_"), "_")
	if cleaned == "" {
		cleaned = "media"
	}
	runes := []rune(cleaned)
	if len(runes) > maxLen {
		return string(runes[:maxLen])
	}
	return cleaned
}

// Run executes the end-to-end Muvyo routing pipeline for a single eligible subscription.
// CRITICAL: Never deletes staging files on failure; subtitle gate failure always stops in staging.
func Run(ctx context.Context, client MuvyoClient, decision completion.Decision, opts RunOptions) Result {
	stopped := func() bool {
		if opts.ShouldStop != nil && opts.ShouldStop() {
			return true
		}
		return ctx.Err() != nil
	}

	if stopped() {
		return Result{Status: "aborted_stopped", Reason: "plugin_stopped_before_start"}
	}

	cfg := opts.Config
	pathErrors := config.ValidateRouterPaths(cfg.StagingRoot, cfg.CloudOrganizeRoot, cfg.MV3StrmRoot, cfg.LocalStrmRoot, cfg.EmbyStrmRoot)
	if len(pathErrors) > 0 {
		return Result{
			Status:      "config_error",
			Reason:      "invalid_router_paths:" + strings.Join(pathErrors, ","),
			Diagnostics: map[string]any{"path_errors": pathErrors},
		}
	}

	stagingWarnings := config.InspectStagingRootWarnings(cfg.StagingRoot)
	withStagingWarnings := func(diag map[string]any) map[string]any {
		if len(stagingWarnings) == 0 {
			return diag
		}
		cp := make(map[string]any, len(diag)+1)
		for k, v := range diag {
			cp[k] = v
		}
		var merged []string
		merged = append(merged, stagingWarnings...)
		if existing, ok := cp["warnings"].([]string); ok {
			merged = append(merged, existing...)
		}
		cp["warnings"] = dedupeOrder(merged)
		return cp
	}

	if opts.TMDBID <= 0 {
		return Result{Status: "fallback_pt", Reason: "tmdb_id_missing"}
	}

	extraSecrets := []string{}
	if client != nil && client.APIKey() != "" {
		extraSecrets = append(extraSecrets, client.APIKey())
	}

	maxReceive := cfg.MaxReceiveCandidates
	if maxReceive < 1 {
		maxReceive = 3
	}
	var searchChannels []string
	if len(cfg.SearchEngines) == 0 {
		searchChannels = cfg.SearchChannels
	}

	plans, searchDiag, err := selector.SelectShareCandidates(ctx, client, selector.SelectOptions{
		Title:            decision.Title,
		OriginalTitle:    decision.OriginalTitle,
		Year:             decision.Year,
		MediaKind:        decision.MediaKind,
		Season:           decision.Season,
		ExpectedEpisodes: decision.ExpectedEpisodes,
		Channels:         searchChannels,
		Engines:          cfg.SearchEngines,
		MaxCandidates:    cfg.MaxCandidates,
		MaxDrillDepth:    cfg.MaxDrillDepth,
		MaxPlans:         maxReceive,
	})
	if err != nil {
		return Result{
			Status:      "fallback_pt",
			Reason:      "mv3_search_error:" + redaction.Error(err, 300, extraSecrets...),
			Diagnostics: map[string]any{"stage": "search"},
		}
	}
	if len(plans) == 0 {
		return Result{
			Status:      "fallback_pt",
			Reason:      "no_suitable_share_candidate",
			Diagnostics: map[string]any{"stage": "select", "attempts": len(searchDiag)},
		}
	}

	plan := plans[0]
	if cfg.DryRun {
		return Result{
			Status:     "dry_run_matched",
			Reason:     "dry_run_selected_candidate",
			VideoCount: plan.VideoCount,
			Episodes:   append([]int(nil), plan.Episodes...),
			Diagnostics: map[string]any{
				"stage":                   "dry_run",
				"title_hash":              plan.TitleHash,
				"score":                   plan.Score,
				"matched_keyword":         redaction.Text(plan.MatchedKeyword, 200, extraSecrets...),
				"excluded_metadata_count": plan.ExcludedMetadataCount,
				"candidate_count":         len(plans),
				"receive_code_inferred":   plan.ReceiveCodeInferred,
			},
		}
	}

	if stopped() {
		return Result{Status: "aborted_stopped", Reason: "plugin_stopped_before_receive"}
	}
	if opts.OnBeforeReceive != nil {
		if err := opts.OnBeforeReceive(); err != nil {
			if errors.Is(err, ErrSubscribeDrifted) {
				return Result{
					Status: "aborted_drifted",
					Reason: "before_receive_drifted:" + redaction.Error(err, 200, extraSecrets...),
				}
			}
			if errors.Is(err, ErrStopped) || stopped() {
				return Result{
					Status: "aborted_stopped",
					Reason: "plugin_stopped_before_receive",
				}
			}
			return Result{
				Status: "fallback_pt",
				Reason: "before_receive_check_error:" + redaction.Error(err, 200, extraSecrets...),
			}
		}
	}

	rid := opts.RunID
	if rid == "" {
		rid = redaction.ShortHash(fmt.Sprintf("%d:%d:%d", opts.TMDBID, decision.Season, time.Now().UnixNano()))
	}
	redactedTitle := strings.ReplaceAll(redaction.Text(decision.Title, 200, extraSecrets...), redaction.RedactedPlaceholder, " ")
	titleSeg := safeFolderSegment(redactedTitle, 40)
	seasonSeg := "movie"
	if decision.MediaKind == "tv" {
		seasonSeg = fmt.Sprintf("s%02d", decision.Season)
	}
	stagingBase := config.NormalizeCloudPath(cfg.StagingRoot)
	baseStagingPath := fmt.Sprintf("%s/%s_tmdb%d_%s_%s", stagingBase, titleSeg, opts.TMDBID, seasonSeg, rid)

	var receiveAttempts []map[string]any
	stagingPath := baseStagingPath
	stagingFolderID := ""
	received := false
	lastFailReason := ""
	lastFailStagingPath := baseStagingPath

	candSecrets := func(c selector.SelectedSharePlan) []string {
		s := append([]string(nil), extraSecrets...)
		if c.ShareCode != "" {
			s = append(s, c.ShareCode)
		}
		if c.ReceiveCode != "" {
			s = append(s, c.ReceiveCode)
		}
		return s
	}
	recordAttempt := func(idx int, c selector.SelectedSharePlan, reason, errMsg string) {
		receiveAttempts = append(receiveAttempts, map[string]any{
			"candidate_index":       idx,
			"title_hash":            c.TitleHash,
			"reason":                reason,
			"error_message":         redaction.Text(errMsg, 300, candSecrets(c)...),
			"receive_code_inferred": c.ReceiveCodeInferred,
		})
	}
	fallbackDiag := func() map[string]any {
		return map[string]any{
			"stage":            "receive",
			"candidate_count":  len(plans),
			"receive_attempts": receiveAttempts,
		}
	}

	for i, cand := range plans {
		idx := i + 1
		if idx > 1 && stopped() {
			return Result{
				Status:      "aborted_stopped",
				Reason:      "plugin_stopped_before_receive",
				StagingPath: lastFailStagingPath,
				Diagnostics: fallbackDiag(),
			}
		}
		if idx == 1 {
			stagingPath = baseStagingPath
		} else {
			stagingPath = fmt.Sprintf("%s_c%d", baseStagingPath, idx)
		}
		lastFailStagingPath = stagingPath
		cSecs := candSecrets(cand)

		ensureRes, err := client.Ensure115Folder(ctx, stagingPath, stopped)
		if err != nil {
			msg := redaction.Error(err, 300, cSecs...)
			lastFailReason = "ensure_staging_failed:" + msg
			recordAttempt(idx, cand, "ensure_staging_failed", msg)
			continue
		}
		if ensureRes.Aborted || stopped() {
			return Result{
				Status:      "aborted_stopped",
				Reason:      "plugin_stopped_during_ensure_staging",
				StagingPath: stagingPath,
				Diagnostics: fallbackDiag(),
			}
		}
		if !ensureRes.OK || ensureRes.FinalFolderID == "" {
			lastFailReason = "ensure_staging_folder_not_ok"
			recordAttempt(idx, cand, lastFailReason, ensureRes.ErrorMessage)
			continue
		}
		if stopped() {
			return Result{
				Status:      "aborted_stopped",
				Reason:      "plugin_stopped_before_receive",
				StagingPath: stagingPath,
				Diagnostics: fallbackDiag(),
			}
		}

		recvRes, err := client.ReceiveShare(ctx, cand.ShareCode, cand.FileIDs, stagingPath, cand.ReceiveCode)
		if err != nil {
			msg := redaction.Error(err, 300, cSecs...)
			lastFailReason = "share_receive_failed:" + msg
			recordAttempt(idx, cand, "share_receive_failed", msg)
			continue
		}
		if !recvRes.OK {
			lastFailReason = "share_receive_not_ok"
			recordAttempt(idx, cand, lastFailReason, recvRes.ErrorMessage)
			continue
		}

		recordAttempt(idx, cand, "ok", "")
		plan = cand
		stagingFolderID = ensureRes.FinalFolderID
		received = true
		break
	}

	if !received {
		if lastFailReason == "" {
			lastFailReason = "share_receive_not_ok"
		}
		return Result{
			Status:      "fallback_pt",
			Reason:      lastFailReason,
			StagingPath: lastFailStagingPath,
			Diagnostics: fallbackDiag(),
		}
	}

	postResult := func(r Result) Result {
		if r.Diagnostics == nil {
			r.Diagnostics = make(map[string]any)
		}
		if _, exists := r.Diagnostics["receive_attempts"]; !exists {
			r.Diagnostics["receive_attempts"] = receiveAttempts
		}
		if _, exists := r.Diagnostics["receive_code_inferred"]; !exists {
			r.Diagnostics["receive_code_inferred"] = plan.ReceiveCodeInferred
		}
		return r
	}

	// Step E: Staging settle polling
	maxAttempts := cfg.StagingSettleAttempts
	if maxAttempts < 1 {
		maxAttempts = 6
	}
	settleInterval := cfg.StagingSettleInterval
	if settleInterval < 0 {
		settleInterval = 0
	}
	sleeper := opts.SleepFunc
	if sleeper == nil {
		sleeper = func(d time.Duration) {
			timer := time.NewTimer(d)
			defer timer.Stop()
			select {
			case <-ctx.Done():
			case <-timer.C:
			}
		}
	}

	expectedMinVideos := plan.VideoCount
	if expectedMinVideos < 1 {
		expectedMinVideos = 1
	}
	expectedEpSet := make(map[int]struct{})
	if decision.MediaKind == "tv" && decision.ExpectedEpisodes > 0 {
		for e := 1; e <= decision.ExpectedEpisodes; e++ {
			expectedEpSet[e] = struct{}{}
		}
	}

	var stagedVideos []map[string]any
	var stagedSubSidecars []map[string]any
	var stagedEpisodes []int
	hasBrowseOK := false
	var lastBrowseErr error
	var lastBrowseNotOK any
	browseAttempts := 0

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		browseAttempts = attempt
		browseRes, err := client.BrowseCloudFolder(ctx, stagingFolderID, stagingPath, 1150)
		if err != nil {
			lastBrowseErr = err
		} else {
			lastBrowseErr = nil
			if browseRes.OK {
				hasBrowseOK = true
				lastBrowseNotOK = nil
				var curVideos, curSubs []map[string]any
				var curEps []int
				for _, row := range browseRes.Items {
					if selector.ItemIsFolder(row) {
						continue
					}
					fname := selector.ItemName(row)
					switch selector.ClassifyMediaKind(fname) {
					case "video":
						curVideos = append(curVideos, row)
						_, _, ep, hasEp := selector.ExtractSeasonAndEpisode(fname)
						if hasEp && ep > 0 {
							curEps = append(curEps, ep)
						}
					case "subtitle_sidecar":
						curSubs = append(curSubs, row)
					}
				}
				stagedVideos = curVideos
				stagedSubSidecars = curSubs
				stagedEpisodes = curEps

				if stopped() {
					return postResult(Result{
						Status:      "manual_review_staging",
						Reason:      "plugin_stopped_during_staging_settle",
						StagingPath: stagingPath,
						VideoCount:  len(stagedVideos),
						Episodes:    uniqueSortedInts(stagedEpisodes),
						Diagnostics: map[string]any{"stage": "staging_settle", "staging_browse_attempts": browseAttempts},
					})
				}

				if len(stagedVideos) >= expectedMinVideos && containsAllEpisodes(stagedEpisodes, expectedEpSet) {
					break
				}
			} else {
				if browseRes.Status != 0 {
					lastBrowseNotOK = browseRes.Status
				} else if browseRes.Error != "" {
					lastBrowseNotOK = redaction.Text(browseRes.Error, 200, extraSecrets...)
				} else {
					lastBrowseNotOK = "not_ok"
				}
			}
		}

		if attempt < maxAttempts {
			if stopped() {
				return postResult(Result{
					Status:      "manual_review_staging",
					Reason:      "plugin_stopped_during_staging_settle",
					StagingPath: stagingPath,
					VideoCount:  len(stagedVideos),
					Episodes:    uniqueSortedInts(stagedEpisodes),
					Diagnostics: map[string]any{"stage": "staging_settle", "staging_browse_attempts": attempt},
				})
			}
			if settleInterval > 0 {
				sleeper(settleInterval)
			}
		}
	}

	if !hasBrowseOK && lastBrowseErr != nil {
		return postResult(Result{
			Status:      "manual_review_staging",
			Reason:      "staging_browse_failed:" + redaction.Error(lastBrowseErr, 300, extraSecrets...),
			StagingPath: stagingPath,
			Diagnostics: withStagingWarnings(map[string]any{"stage": "staging_settle", "staging_browse_attempts": browseAttempts}),
		})
	}
	if len(stagedVideos) == 0 {
		diag := map[string]any{"stage": "staging_settle", "staging_browse_attempts": browseAttempts}
		if lastBrowseNotOK != nil {
			diag["last_browse_not_ok"] = lastBrowseNotOK
		}
		return postResult(Result{
			Status:      "manual_review_staging",
			Reason:      "staging_contains_no_videos",
			StagingPath: stagingPath,
			Diagnostics: withStagingWarnings(diag),
		})
	}

	probeTargets := make([]subgate.ProbeTarget, 0, len(stagedVideos))
	organizeFiles := make([]mvclient.OrganizeFile, 0, len(stagedVideos))
	for _, row := range stagedVideos {
		fname := selector.ItemName(row)
		fid := selector.ItemFileID(row)
		pickcode := strings.TrimSpace(mvclient.StringField(row, "pc", "pickcode", "pick_code", "pickCode"))
		cloudFilePath := stagingPath + "/" + fname
		_, _, ep, _ := selector.ExtractSeasonAndEpisode(fname)
		probeURL := client.BuildRedirectProbeURL(cloudFilePath, pickcode)
		probeTargets = append(probeTargets, subgate.ProbeTarget{
			Name:     fname,
			Episode:  ep,
			ProbeURL: probeURL,
		})
		organizeFiles = append(organizeFiles, mvclient.OrganizeFile{
			Name:          fname,
			SourcePath:    cloudFilePath,
			SourceFileID:  fid,
			IsCloudSource: true,
		})
	}

	if len(expectedEpSet) > 0 && !containsAllEpisodes(stagedEpisodes, expectedEpSet) {
		diag := map[string]any{"stage": "staging_settle", "staging_browse_attempts": browseAttempts}
		if lastBrowseNotOK != nil {
			diag["last_browse_not_ok"] = lastBrowseNotOK
		}
		return postResult(Result{
			Status:      "manual_review_staging",
			Reason:      "staging_episode_coverage_incomplete",
			StagingPath: stagingPath,
			VideoCount:  len(stagedVideos),
			Episodes:    uniqueSortedInts(stagedEpisodes),
			Diagnostics: withStagingWarnings(diag),
		})
	}

	if stopped() {
		return postResult(Result{
			Status:      "manual_review_staging",
			Reason:      "plugin_stopped_before_subtitle_gate",
			StagingPath: stagingPath,
			VideoCount:  len(stagedVideos),
			Episodes:    uniqueSortedInts(stagedEpisodes),
			Diagnostics: map[string]any{"stage": "staging_settle", "staging_browse_attempts": browseAttempts},
		})
	}

	// Step E.2: Embedded Chinese Subtitle Gate
	subAudit := subgate.Evaluate(ctx, probeTargets, subgate.Options{
		Policy:      cfg.SubtitlePolicy,
		ProbeBinary: cfg.FFprobeBinary,
		Timeout:     cfg.FFprobeTimeout,
		MaxWorkers:  cfg.FFprobeConcurrency,
		ProbeRunner: opts.ProbeRunner,
	})
	auditSummary := map[string]any{
		"ok":                         subAudit.OK,
		"policy":                     subAudit.Policy,
		"passed_count":               subAudit.PassedCount,
		"failed_count":               subAudit.FailedCount,
		"exempt_chinese_audio_count": subAudit.ExemptChineseAudioCount,
		"blockers":                   subAudit.Blockers,
	}
	if !subAudit.OK {
		// CRITICAL: Stop in staging; NEVER organize, NEVER generate STRM, NEVER delete staging!
		var safeBlockers []string
		for _, b := range subAudit.Blockers {
			safeBlockers = append(safeBlockers, redaction.Text(b, 200, extraSecrets...))
		}
		auditSummary["blockers"] = safeBlockers
		return postResult(Result{
			Status:        "manual_review_staging",
			Reason:        "subtitle_gate_blocked:" + strings.Join(safeBlockers, ","),
			StagingPath:   stagingPath,
			VideoCount:    len(stagedVideos),
			Episodes:      uniqueSortedInts(stagedEpisodes),
			SubtitleAudit: auditSummary,
			Diagnostics:   map[string]any{"stage": "subtitle_gate", "staging_browse_attempts": browseAttempts},
		})
	}

	if stopped() {
		return postResult(Result{
			Status:        "manual_review_staging",
			Reason:        "plugin_stopped_before_organize",
			StagingPath:   stagingPath,
			VideoCount:    len(stagedVideos),
			Episodes:      uniqueSortedInts(stagedEpisodes),
			SubtitleAudit: auditSummary,
			Diagnostics:   map[string]any{"staging_browse_attempts": browseAttempts},
		})
	}

	// Step F: Organize Transfer
	orgRoot := config.NormalizeCloudPath(cfg.CloudOrganizeRoot)
	strmRoot := config.NormalizeCloudPath(cfg.MV3StrmRoot)
	orgRes, err := client.OrganizeTransfer(ctx, mvclient.OrganizeRequest{
		Files:                   organizeFiles,
		TargetDir:               orgRoot,
		StrmDir:                 strmRoot,
		TMDBID:                  opts.TMDBID,
		Mode:                    "move",
		IsCloudTarget:           true,
		CopySubtitles:           len(stagedSubSidecars) > 0,
		EnablePrimaryCategory:   true,
		EnableSecondaryCategory: true,
		Background:              false,
	})
	if err != nil {
		return postResult(Result{
			Status:        "manual_review_staging",
			Reason:        "organize_transfer_failed:" + redaction.Error(err, 300, extraSecrets...),
			StagingPath:   stagingPath,
			VideoCount:    len(stagedVideos),
			Episodes:      uniqueSortedInts(stagedEpisodes),
			SubtitleAudit: auditSummary,
			Diagnostics:   map[string]any{"staging_browse_attempts": browseAttempts},
		})
	}
	if !orgRes.OK {
		reason := "organize_transfer_not_ok"
		if len(orgRes.Blockers) > 0 {
			reason = "organize_transfer_blocked:" + strings.Join(orgRes.Blockers, ",")
		}
		return postResult(Result{
			Status:        "manual_review_staging",
			Reason:        reason,
			StagingPath:   stagingPath,
			VideoCount:    len(stagedVideos),
			Episodes:      uniqueSortedInts(stagedEpisodes),
			SubtitleAudit: auditSummary,
			Diagnostics:   map[string]any{"stage": "organize_transfer", "blockers": orgRes.Blockers, "staging_browse_attempts": browseAttempts},
		})
	}

	// Optional explicit STRM generate (strictly scoped)
	strmGenerated := false
	var strmWarnings []string
	if cfg.TriggerStrmGenerate {
		if stopped() {
			return postResult(Result{
				Status:        "manual_review_staging",
				Reason:        "plugin_stopped_before_strm_generate",
				StagingPath:   stagingPath,
				VideoCount:    len(stagedVideos),
				Episodes:      uniqueSortedInts(stagedEpisodes),
				SubtitleAudit: auditSummary,
				Diagnostics:   map[string]any{"staging_browse_attempts": browseAttempts},
			})
		}
		var scopedDirs []string
		for _, d := range orgRes.ResolvedTargetDirs {
			nd := config.NormalizeCloudPath(d)
			if nd != "" && nd != orgRoot {
				scopedDirs = appendUnique(scopedDirs, nd)
			}
		}
		if len(scopedDirs) == 0 {
			strmWarnings = append(strmWarnings, "strm_generate_skipped_missing_scoped_target_dir")
		} else {
			for _, sd := range scopedDirs {
				if stopped() {
					return postResult(Result{
						Status:        "manual_review_staging",
						Reason:        "plugin_stopped_before_strm_generate",
						StagingPath:   stagingPath,
						VideoCount:    len(stagedVideos),
						Episodes:      uniqueSortedInts(stagedEpisodes),
						SubtitleAudit: auditSummary,
						Diagnostics:   map[string]any{"staging_browse_attempts": browseAttempts},
					})
				}
				gr, err := client.GenerateStrm(ctx, mvclient.GenerateStrmRequest{
					SourceDir:               sd,
					TargetDir:               strmRoot,
					Cloud:                   true,
					Incremental:             true,
					Overwrite:               false,
					EnablePrimaryCategory:   true,
					EnableSecondaryCategory: true,
				})
				if err != nil {
					return postResult(Result{
						Status:        "manual_review_staging",
						Reason:        "strm_generate_failed:" + redaction.Error(err, 300, extraSecrets...),
						StagingPath:   stagingPath,
						VideoCount:    len(stagedVideos),
						Episodes:      uniqueSortedInts(stagedEpisodes),
						SubtitleAudit: auditSummary,
						Diagnostics:   map[string]any{"staging_browse_attempts": browseAttempts},
					})
				}
				if !gr.OK {
					return postResult(Result{
						Status:        "manual_review_staging",
						Reason:        "strm_generate_not_ok",
						StagingPath:   stagingPath,
						VideoCount:    len(stagedVideos),
						Episodes:      uniqueSortedInts(stagedEpisodes),
						SubtitleAudit: auditSummary,
						Diagnostics:   map[string]any{"staging_browse_attempts": browseAttempts},
					})
				}
				strmGenerated = true
			}
		}
	}

	// Step G: Fault-isolated scoped Emby refresh (failure NEVER rolls back to PT)
	allWarnings := append(append([]string(nil), stagingWarnings...), strmWarnings...)
	postDiag := map[string]any{
		"emby_refresh_enabled": cfg.AutoRefreshEmby,
		"emby_refresh_dirs":    []string{},
		"emby_refresh_called":  false,
		"emby_refresh_ok":      nil,
		"skipped_reason":       "",
	}

	if !cfg.AutoRefreshEmby {
		postDiag["skipped_reason"] = "emby_refresh_disabled"
	} else if stopped() {
		postDiag["skipped_reason"] = "plugin_stopped_before_post_process"
		allWarnings = append(allWarnings, "post_process_skipped_plugin_stopped")
	} else if cfg.TriggerStrmGenerate && !strmGenerated {
		postDiag["skipped_reason"] = "strm_generate_not_run"
		allWarnings = append(allWarnings, "strm_post_process_skipped_strm_generate_not_run")
	} else {
		targets, embyDirs, resolveWarns := ResolvePostProcessStrmTargets(
			orgRes.ResolvedStrmDirs,
			orgRes.ResolvedTargetDirs,
			strmRoot,
			orgRoot,
			cfg.LocalStrmRoot,
			cfg.EmbyStrmRoot,
			decision.MediaKind,
		)
		allWarnings = append(allWarnings, resolveWarns...)

		normLocal := config.NormalizeCloudPath(cfg.LocalStrmRoot)
		var approvedEmbyDirs []string
		for _, t := range targets {
			if normLocal != "" {
				safe := true
				for _, ldir := range t.LocalRefreshDirs {
					if !config.IsPathStrictlyWithinRoot(ldir, normLocal) {
						safe = false
						break
					}
				}
				if !safe {
					allWarnings = append(allWarnings, "emby_refresh_blocked_symlink_or_escape")
					continue
				}
			}
			for _, edir := range t.EmbyRefreshDirs {
				approvedEmbyDirs = appendUnique(approvedEmbyDirs, edir)
			}
		}
		if len(approvedEmbyDirs) == 0 && len(embyDirs) > 0 && normLocal == "" {
			approvedEmbyDirs = embyDirs
		}
		postDiag["emby_refresh_dirs"] = approvedEmbyDirs

		// Optional settle wait when local_strm_root is configured and exists
		if normLocal != "" && len(approvedEmbyDirs) > 0 {
			existsFn := opts.PathExistsFunc
			if existsFn == nil {
				existsFn = func(p string) bool {
					st, err := os.Stat(p)
					return err == nil && st.IsDir()
				}
			}
			attempts := cfg.StrmSettleAttempts
			if attempts < 1 {
				attempts = 1
			}
			for a := 1; a <= attempts; a++ {
				if stopped() {
					break
				}
				allVisible := true
				for _, t := range targets {
					for _, ldir := range t.LocalRefreshDirs {
						if !existsFn(ldir) {
							allVisible = false
							break
						}
					}
				}
				if allVisible {
					break
				}
				if a < attempts && cfg.StrmSettleInterval > 0 {
					sleeper(cfg.StrmSettleInterval)
				}
			}
		}

		if opts.EmbyRefreshRunner == nil {
			allWarnings = append(allWarnings, "emby_refresh_skipped_runner_unavailable")
		} else if len(approvedEmbyDirs) == 0 {
			allWarnings = append(allWarnings, "emby_refresh_skipped_no_safe_target_dir")
		} else {
			postDiag["emby_refresh_called"] = true
			refreshRes, err := opts.EmbyRefreshRunner(ctx, approvedEmbyDirs)
			if err != nil {
				postDiag["emby_refresh_ok"] = false
				postDiag["emby_refresh_result"] = map[string]any{"ok": false, "error": redaction.Error(err, 300, extraSecrets...)}
				allWarnings = append(allWarnings, "emby_refresh_failed")
			} else {
				safeRes := redaction.Data(refreshRes, extraSecrets...)
				postDiag["emby_refresh_result"] = safeRes
				okVal, _ := refreshRes["ok"].(bool)
				if !okVal {
					postDiag["emby_refresh_ok"] = false
					allWarnings = append(allWarnings, "emby_refresh_failed")
				} else {
					postDiag["emby_refresh_ok"] = true
				}
			}
		}
	}

	return postResult(Result{
		Status:        "routed_ok",
		Reason:        "muvyo_routed_and_organized",
		StagingPath:   stagingPath,
		VideoCount:    len(stagedVideos),
		Episodes:      uniqueSortedInts(stagedEpisodes),
		SubtitleAudit: auditSummary,
		Diagnostics: map[string]any{
			"stage":                   "done",
			"title_hash":              plan.TitleHash,
			"excluded_metadata_count": plan.ExcludedMetadataCount,
			"receive_code_inferred":   plan.ReceiveCodeInferred,
			"receive_attempts":        receiveAttempts,
			"staging_browse_attempts": browseAttempts,
			"strm_generate_called":    strmGenerated,
			"post_process":            postDiag,
			"warnings":                dedupeOrder(allWarnings),
		},
	})
}

func containsAllEpisodes(found []int, expected map[int]struct{}) bool {
	if len(expected) == 0 {
		return true
	}
	set := make(map[int]struct{}, len(found))
	for _, ep := range found {
		set[ep] = struct{}{}
	}
	for ep := range expected {
		if _, ok := set[ep]; !ok {
			return false
		}
	}
	return true
}

func uniqueSortedInts(items []int) []int {
	if len(items) == 0 {
		return []int{}
	}
	seen := make(map[int]struct{}, len(items))
	out := make([]int, 0, len(items))
	for _, n := range items {
		if _, ok := seen[n]; !ok {
			seen[n] = struct{}{}
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out
}

func appendUnique(slice []string, val string) []string {
	for _, s := range slice {
		if s == val {
			return slice
		}
	}
	return append(slice, val)
}

func dedupeOrder(items []string) []string {
	var out []string
	for _, s := range items {
		if s != "" {
			out = appendUnique(out, s)
		}
	}
	return out
}
