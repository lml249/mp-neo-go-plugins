package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/completion"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/config"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/mvclient"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/pipeline"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/redaction"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/sdk"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/subgate"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/tmdb"
)

const (
	PluginID      = "MuvyoSubscribeRouter"
	PluginVersion = "1.0.1"
	APIVersion    = 1

	kvKeyHistory        = "history"
	kvKeyManualReviews  = "manual_reviews"
	kvKeySeenSubs       = "seen_subscribes"
	kvKeyInFlightPaused = "in_flight_paused"

	maxHistoryItems       = 100
	maxManualReviewItems  = 50
	maxSeenSubscribeItems = 500
)

type InFlightPausedRecord struct {
	SubscribeID int    `json:"subscribe_id"`
	TMDBID      int    `json:"tmdb_id"`
	Stage       string `json:"stage"` // "paused" | "receiving"
	PausedAt    string `json:"paused_at"`
}

type HostBridge interface {
	Available() bool
	KVGet(ctx context.Context, key string, out any) (bool, error)
	KVPut(ctx context.Context, key string, value any) error
	GetConfig(ctx context.Context) (json.RawMessage, error)
	PutConfig(ctx context.Context, cfg any) error
	ListSubscribes(ctx context.Context) ([]sdk.HostSubscribe, error)
	UpdateSubscribeState(ctx context.Context, ids []int, state string) (*sdk.SetSubscribeStateResponse, error)
	AddSubscribeHistory(ctx context.Context, req sdk.AddSubscribeRequest) error
	RemoveSubscribes(ctx context.Context, ids []int) (*sdk.RemoveSubscribesResponse, error)
	RefreshMediaServer(ctx context.Context, paths []string, mediaType string) (map[string]any, error)
	SendNotify(ctx context.Context, req sdk.NotifySendRequest) error
}

type Plugin struct {
	env       sdk.Env
	host      HostBridge
	startedAt time.Time

	mu                        sync.RWMutex
	cfg                       config.Config
	tmdbClient                *tmdb.Client
	history                   []map[string]any
	manualReviews             []map[string]any
	seenSubs                  map[int]string
	inFlightPaused            map[int]InFlightPausedRecord
	inflight                  map[int]struct{}
	hostVersionRulesSupported *bool
	recoveryPending           bool
	pollCancel                context.CancelFunc
	lifeCtx                   context.Context
	lifeCancel                context.CancelFunc
	stopping                  bool

	workerSem chan struct{}
	workerWG  sync.WaitGroup

	// Test hooks (nil in production)
	mvClientFactory func(cfg config.Config) (pipeline.MuvyoClient, error)
	probeRunner     subgate.ProbeRunner
	sleepFunc       func(time.Duration)
}

func New(env sdk.Env, host HostBridge) *Plugin {
	if env.PluginID == "" {
		env.PluginID = PluginID
	}
	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	return &Plugin{
		env:            env,
		host:           host,
		startedAt:      time.Now(),
		cfg:            config.Default(),
		seenSubs:       make(map[int]string),
		inFlightPaused: make(map[int]InFlightPausedRecord),
		inflight:       make(map[int]struct{}),
		lifeCtx:        lifeCtx,
		lifeCancel:     lifeCancel,
		workerSem:      make(chan struct{}, 2),
	}
}

func (p *Plugin) SetTestHooks(mvFactory func(config.Config) (pipeline.MuvyoClient, error), probe subgate.ProbeRunner, sleeper func(time.Duration)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.mvClientFactory = mvFactory
	p.probeRunner = probe
	p.sleepFunc = sleeper
}

func (p *Plugin) SetWorkerCapacityForTest(cap int) {
	if cap < 1 {
		cap = 1
	}
	p.mu.Lock()
	p.workerSem = make(chan struct{}, cap)
	p.mu.Unlock()
}

func (p *Plugin) sidebarNav() []sdk.SidebarNavItem {
	return []sdk.SidebarNavItem{
		{Title: "Muvyo 订阅分流", Icon: "cloud", Path: "/plugins/" + p.env.PluginID},
	}
}

func (p *Plugin) cronJobs() []sdk.CronJobSpec {
	return []sdk.CronJobSpec{
		{ID: "poll_subscribes", Name: "兜底扫描新订阅", Schedule: "*/5 * * * *"},
	}
}

func (p *Plugin) HandleHealth(w http.ResponseWriter, _ *http.Request) {
	p.mu.RLock()
	enabled := bool(p.cfg.Enabled)
	p.mu.RUnlock()

	sdk.WriteJSON(w, http.StatusOK, sdk.HealthResponse{
		OK:         true,
		PluginID:   p.env.PluginID,
		Version:    PluginVersion,
		APIVersion: APIVersion,
		Enabled:    enabled,
		UptimeSec:  int64(time.Since(p.startedAt).Seconds()),
		SidebarNav: p.sidebarNav(),
		CronJobs:   p.cronJobs(),
	})
}

func (p *Plugin) HandleInit(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 2*1024*1024))
	if err != nil {
		sdk.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "read_body_failed"})
		return
	}
	var req sdk.InitRequest
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			sdk.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_json"})
			return
		}
	}

	rawCfg := req.Config
	if len(strings.TrimSpace(string(rawCfg))) == 0 && p.host != nil && p.host.Available() {
		if fetched, err := p.host.GetConfig(r.Context()); err == nil && len(fetched) > 0 {
			rawCfg = fetched
		}
	}

	cfg, err := config.ParseJSON(rawCfg)
	if err != nil {
		sdk.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_config"})
		return
	}

	p.loadKVState(r.Context())
	p.mu.Lock()
	p.recoveryPending = true
	p.mu.Unlock()
	p.applyConfig(cfg)

	sdk.WriteJSON(w, http.StatusOK, sdk.InitResponse{
		OK:         true,
		Enabled:    bool(cfg.Enabled),
		Message:    "initialized",
		SidebarNav: p.sidebarNav(),
		CronJobs:   p.cronJobs(),
	})
}

func (p *Plugin) HandleStop(ctx context.Context) error {
	p.mu.Lock()
	p.stopping = true
	pollCancel := p.pollCancel
	p.pollCancel = nil
	lifeCancel := p.lifeCancel
	p.mu.Unlock()

	if pollCancel != nil {
		pollCancel()
	}
	if lifeCancel != nil {
		lifeCancel()
	}

	done := make(chan struct{})
	go func() {
		p.workerWG.Wait()
		close(done)
	}()

	waitBudget := 450 * time.Millisecond
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem < waitBudget {
			if rem > 0 {
				waitBudget = rem
			} else {
				waitBudget = 0
			}
		}
	}
	timer := time.NewTimer(waitBudget)
	defer timer.Stop()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
	case <-timer.C:
	}

	// Best-effort fast orphan recovery within <=300ms budget so total stop stays <=800ms
	restoreCtx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, _, _ = p.recoverOrphanedPaused(restoreCtx)
	return ctx.Err()
}

func (p *Plugin) HandleUISchema(w http.ResponseWriter, _ *http.Request) {
	sdk.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"ui_mode": "hybrid",
		"iframe":  "ui/panel.html",
		"fields": []map[string]any{
			{"key": "enabled", "type": "boolean", "label": "启用插件"},
			{"key": "mv_base_url", "type": "string", "label": "Muvyo/MV3 地址"},
			{"key": "mv_api_key", "type": "password", "label": "Muvyo API Key"},
			{"key": "tmdb_api_key", "type": "password", "label": "TMDB v3 API Key"},
			{"key": "tmdb_api_domain", "type": "string", "label": "TMDB API 域名"},
			{"key": "poll_interval_sec", "type": "number", "label": "轮询间隔（秒）"},
			{"key": "allow_unverified_version_rules", "type": "boolean", "label": "宿主未返回 version_rules 时允许分流"},
			{"key": "staging_root", "type": "string", "label": "115 Staging 根目录"},
			{"key": "cloud_organize_root", "type": "string", "label": "云盘整理根"},
			{"key": "mv3_strm_root", "type": "string", "label": "MV3 STRM 根"},
			{"key": "local_strm_root", "type": "string", "label": "本地 STRM 根"},
			{"key": "emby_strm_root", "type": "string", "label": "Emby STRM 根"},
			{"key": "subtitle_policy", "type": "select", "label": "内封中文字幕门禁", "options": []string{"auto", "required"}},
		},
	})
}

func (p *Plugin) HandleCron(w http.ResponseWriter, r *http.Request, jobID string) {
	if jobID != "" && jobID != "poll_subscribes" {
		sdk.WriteJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "unknown_cron_job"})
		return
	}
	res := p.ScanOnce(r.Context())
	sdk.WriteJSON(w, http.StatusOK, res)
}

func (p *Plugin) HandleProxy(w http.ResponseWriter, r *http.Request, subpath string) {
	clean := "/" + strings.Trim(subpath, "/")
	switch clean {
	case "/config":
		if r.Method == http.MethodGet {
			p.handleGetConfig(w)
			return
		}
		if r.Method == http.MethodPut || r.Method == http.MethodPost {
			p.handlePutConfig(w, r)
			return
		}
		sdk.WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method_not_allowed"})
	case "/health":
		if r.Method != http.MethodGet {
			sdk.WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method_not_allowed"})
			return
		}
		p.handleProxyHealth(w, r)
	case "/dry-run":
		if r.Method != http.MethodPost {
			sdk.WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method_not_allowed"})
			return
		}
		p.handleDryRun(w, r)
	case "/history":
		if r.Method != http.MethodGet {
			sdk.WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method_not_allowed"})
			return
		}
		p.handleGetHistory(w)
	case "/scan-now":
		if r.Method != http.MethodPost {
			sdk.WriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method_not_allowed"})
			return
		}
		res := p.ScanOnce(r.Context())
		sdk.WriteJSON(w, http.StatusOK, res)
	default:
		sdk.WriteJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "not_found"})
	}
}

func (p *Plugin) handleGetConfig(w http.ResponseWriter) {
	p.mu.RLock()
	cfg := p.cfg
	p.mu.RUnlock()

	sdk.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"config":      cfg.Masked(),
		"path_errors": cfg.ValidatePaths(),
		"warnings":    config.InspectStagingRootWarnings(cfg.StagingRoot),
	})
}

func (p *Plugin) handlePutConfig(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1*1024*1024))
	if err != nil {
		sdk.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "read_body_failed"})
		return
	}
	p.mu.RLock()
	prevCfg := p.cfg
	p.mu.RUnlock()

	nextCfg, err := config.ParseJSONOverlay(prevCfg, body)
	if err != nil {
		sdk.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_json"})
		return
	}

	nextCfg.MergeSecrets(prevCfg)
	nextCfg.Normalize()

	if pathErrs := nextCfg.ValidatePaths(); len(pathErrs) > 0 {
		sdk.WriteJSON(w, http.StatusBadRequest, map[string]any{
			"ok":          false,
			"error":       "invalid_router_paths",
			"path_errors": pathErrs,
		})
		return
	}

	if p.host != nil && p.host.Available() {
		if err := p.host.PutConfig(r.Context(), nextCfg); err != nil {
			sdk.WriteJSON(w, http.StatusBadGateway, map[string]any{
				"ok":    false,
				"error": redaction.Error(err, 200, nextCfg.Secrets()...),
			})
			return
		}
	}

	p.applyConfig(nextCfg)
	sdk.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"config":   nextCfg.Masked(),
		"warnings": config.InspectStagingRootWarnings(nextCfg.StagingRoot),
	})
}

func (p *Plugin) handleProxyHealth(w http.ResponseWriter, r *http.Request) {
	p.mu.RLock()
	cfg := p.cfg
	vrSupported := p.hostVersionRulesSupported
	p.mu.RUnlock()

	pathErrs := cfg.ValidatePaths()
	warnings := config.InspectStagingRootWarnings(cfg.StagingRoot)
	ffprobeBin := subgate.ResolveProbeBinary(cfg.FFprobeBinary, nil)

	var vrStatus any = "unknown"
	if vrSupported != nil {
		vrStatus = *vrSupported
		if !*vrSupported && bool(cfg.SkipVersionRules) && !bool(cfg.AllowUnverifiedVersionRules) {
			warnings = append(warnings, "host_version_rules_unavailable_conservative_passthrough_active")
		}
	}

	resp := map[string]any{
		"configured":                     cfg.MVBaseURL != "",
		"enabled":                        bool(cfg.Enabled),
		"tmdb_configured":                cfg.TMDBAPIKey != "",
		"tmdb_domain":                    cfg.TMDBAPIDomain,
		"ffprobe_found":                  ffprobeBin != "",
		"host_version_rules_supported":   vrStatus,
		"allow_unverified_version_rules": bool(cfg.AllowUnverifiedVersionRules),
		"path_errors":                    pathErrs,
		"warnings":                       warnings,
	}

	if cfg.MVBaseURL == "" {
		resp["ok"] = false
		resp["error"] = "mv_base_url_not_configured"
		sdk.WriteJSON(w, http.StatusOK, resp)
		return
	}

	client, err := mvclient.New(mvclient.Options{
		BaseURL:    cfg.MVBaseURL,
		APIKey:     cfg.MVAPIKey,
		AuthScheme: cfg.MVAuthScheme,
		Timeout:    time.Duration(cfg.MVTimeout) * time.Second,
		Storage:    cfg.MVStorage,
	})
	if err != nil {
		resp["ok"] = false
		resp["error"] = redaction.Error(err, 200, cfg.Secrets()...)
		sdk.WriteJSON(w, http.StatusOK, resp)
		return
	}

	hc := client.HealthCheck(r.Context())
	resp["health"] = hc
	resp["ok"] = hc.OK && len(pathErrs) == 0 && ffprobeBin != ""
	sdk.WriteJSON(w, http.StatusOK, redaction.Data(resp, cfg.Secrets()...))
}

func (p *Plugin) handleDryRun(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 512*1024))
	if err != nil {
		sdk.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "read_body_failed"})
		return
	}
	var req struct {
		Title            string `json:"title"`
		OriginalTitle    string `json:"original_title"`
		Year             string `json:"year"`
		TMDBID           int    `json:"tmdb_id"`
		MediaKind        string `json:"media_kind"`
		Season           int    `json:"season"`
		ExpectedEpisodes int    `json:"expected_episodes"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		sdk.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid_json"})
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" || req.TMDBID <= 0 {
		sdk.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "title_and_tmdb_id_required"})
		return
	}
	kind := completion.NormalizeMediaKind(req.MediaKind)
	if kind != "movie" {
		kind = "tv"
	}
	season := req.Season
	if kind == "tv" && season <= 0 {
		season = 1
	}
	expectedEps := req.ExpectedEpisodes
	if kind == "movie" && expectedEps <= 0 {
		expectedEps = 1
	}

	p.mu.RLock()
	cfg := p.cfg
	p.mu.RUnlock()

	client, err := p.buildMVClient(cfg)
	if err != nil {
		sdk.WriteJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": redaction.Error(err, 200, cfg.Secrets()...)})
		return
	}

	decision := completion.Decision{
		Eligible:         true,
		Reason:           "manual_dry_run",
		MediaKind:        kind,
		Season:           season,
		ExpectedEpisodes: expectedEps,
		Title:            req.Title,
		OriginalTitle:    strings.TrimSpace(req.OriginalTitle),
		Year:             strings.TrimSpace(req.Year),
	}
	dryRunTrue := true
	res := pipeline.Run(r.Context(), client, decision, pipeline.RunOptions{
		TMDBID: req.TMDBID,
		Config: pipeline.RouterConfigFromPluginConfig(cfg, &dryRunTrue),
	})

	out := res.Sanitized(cfg.Secrets()...)
	out["ok"] = res.Status == "dry_run_matched"
	sdk.WriteJSON(w, http.StatusOK, out)
}

func (p *Plugin) handleGetHistory(w http.ResponseWriter) {
	p.mu.RLock()
	hist := append([]map[string]any(nil), p.history...)
	revs := append([]map[string]any(nil), p.manualReviews...)
	secrets := p.cfg.Secrets()
	p.mu.RUnlock()

	if hist == nil {
		hist = []map[string]any{}
	}
	if revs == nil {
		revs = []map[string]any{}
	}
	sdk.WriteJSON(w, http.StatusOK, redaction.Data(map[string]any{
		"ok":             true,
		"history":        hist,
		"manual_reviews": revs,
	}, secrets...))
}

func (p *Plugin) applyConfig(cfg config.Config) {
	p.mu.Lock()
	if p.pollCancel != nil {
		p.pollCancel()
		p.pollCancel = nil
	}
	p.cfg = cfg
	p.tmdbClient = tmdb.NewClient(tmdb.Options{
		APIKey:    cfg.TMDBAPIKey,
		APIDomain: cfg.TMDBAPIDomain,
		ProxyURL:  cfg.TMDBProxyURL,
	})
	enabled := bool(cfg.Enabled)
	interval := time.Duration(cfg.PollIntervalSec) * time.Second
	if interval < 5*time.Second {
		interval = 5 * time.Second
	}
	stopping := p.stopping
	if enabled && !stopping {
		pollCtx, cancel := context.WithCancel(p.lifeCtx)
		p.pollCancel = cancel
		go p.pollLoop(pollCtx, interval)
	}
	p.mu.Unlock()
}

func (p *Plugin) pollLoop(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.ScanOnce(ctx)
		}
	}
}

type verifyState int

const (
	stateMatch verifyState = iota
	stateDrifted
	stateCheckErr
)

func (p *Plugin) isStopped() bool {
	p.mu.RLock()
	s := p.stopping
	lctx := p.lifeCtx
	p.mu.RUnlock()
	return s || (lctx != nil && lctx.Err() != nil)
}

// recoverOrphanedPaused restores any subscriptions persisted in in_flight_paused
// that never entered the 115 receive stage and are still paused ('S') on the host
// (and not explicitly parked in manual_reviews or currently active in inflight).
func (p *Plugin) recoverOrphanedPaused(ctx context.Context) (recovered int, remaining bool, err error) {
	if p.host == nil || !p.host.Available() {
		return 0, true, fmt.Errorf("host_unavailable")
	}
	p.mu.RLock()
	if len(p.inFlightPaused) == 0 {
		p.mu.RUnlock()
		return 0, false, nil
	}
	candidates := make([]InFlightPausedRecord, 0, len(p.inFlightPaused))
	for _, rec := range p.inFlightPaused {
		if _, active := p.inflight[rec.SubscribeID]; active {
			continue
		}
		candidates = append(candidates, rec)
	}
	manualSet := make(map[int]struct{}, len(p.manualReviews))
	for _, rev := range p.manualReviews {
		if sid, ok := toInt(rev["subscribe_id"]); ok && sid > 0 {
			manualSet[sid] = struct{}{}
		}
	}
	p.mu.RUnlock()

	if len(candidates) == 0 {
		return 0, false, nil
	}

	subs, err := p.host.ListSubscribes(ctx)
	if err != nil {
		return 0, true, err
	}
	subMap := make(map[int]sdk.HostSubscribe, len(subs))
	for _, s := range subs {
		subMap[s.ID] = s
	}

	for _, rec := range candidates {
		if _, inManual := manualSet[rec.SubscribeID]; inManual {
			p.clearInFlightPaused(ctx, rec.SubscribeID)
			continue
		}
		if rec.Stage != "paused" {
			// Already reached receiving stage; leave for manual inspection rather than blind PT rollback
			continue
		}
		cur, exists := subMap[rec.SubscribeID]
		if !exists || strings.ToUpper(strings.TrimSpace(cur.State)) != "S" || (rec.TMDBID > 0 && cur.TMDBID != rec.TMDBID) {
			p.clearInFlightPaused(ctx, rec.SubscribeID)
			continue
		}
		if _, uerr := p.host.UpdateSubscribeState(ctx, []int{rec.SubscribeID}, "R"); uerr == nil {
			recovered++
			p.clearInFlightPaused(ctx, rec.SubscribeID)
			p.unmarkSeen(ctx, rec.SubscribeID)
		} else {
			remaining = true
		}
	}
	return recovered, remaining, nil
}

func (p *Plugin) verifySubscribeState(ctx context.Context, subID, expectedTMDBID int, expectedState string) (verifyState, string, error) {
	if ctx.Err() != nil {
		return stateCheckErr, "context_canceled", ctx.Err()
	}
	if p.host == nil || !p.host.Available() {
		return stateCheckErr, "host_unavailable", fmt.Errorf("host_unavailable")
	}
	subs, err := p.host.ListSubscribes(ctx)
	if err != nil {
		return stateCheckErr, "list_subscribes_failed", err
	}
	for _, s := range subs {
		if s.ID == subID {
			curState := strings.ToUpper(strings.TrimSpace(s.State))
			if curState != expectedState {
				return stateDrifted, "state_drifted:" + curState, nil
			}
			if expectedTMDBID > 0 && s.TMDBID != expectedTMDBID {
				return stateDrifted, "tmdbid_drifted", nil
			}
			return stateMatch, "", nil
		}
	}
	return stateDrifted, "subscribe_deleted", nil
}

func (p *Plugin) hasInactivePausedLocked() bool {
	for id, rec := range p.inFlightPaused {
		if rec.Stage == "paused" {
			if _, active := p.inflight[id]; !active {
				return true
			}
		}
	}
	return false
}

// ScanOnce fetches subscribes from host, runs orphan recovery until fully confirmed clean,
// filters unseen state=='N' items, evaluates completion, atomically acquires a worker slot
// and WaitGroup token under lock BEFORE pausing state='S' (with updated_ids confirmation),
// and dispatches background workers.
func (p *Plugin) ScanOnce(ctx context.Context) map[string]any {
	p.mu.RLock()
	cfg := p.cfg
	tmdbClient := p.tmdbClient
	stopping := p.stopping
	needRecover := p.recoveryPending || p.hasInactivePausedLocked()
	workerSem := p.workerSem
	lifeCtx := p.lifeCtx
	p.mu.RUnlock()

	if stopping || !bool(cfg.Enabled) {
		return map[string]any{"ok": true, "scanned": 0, "dispatched": 0, "skipped": "plugin_disabled_or_stopping"}
	}
	if cfg.MVBaseURL == "" {
		return map[string]any{"ok": false, "error": "mv_base_url_not_configured"}
	}
	if p.host == nil || !p.host.Available() {
		return map[string]any{"ok": false, "error": "host_bridge_unavailable"}
	}

	// Bind ScanOnce context to both caller ctx and plugin lifecycle lifeCtx
	scanCtx, scanCancel := context.WithCancel(ctx)
	stopLink := context.AfterFunc(lifeCtx, scanCancel)
	defer func() {
		stopLink()
		scanCancel()
	}()

	recovered := 0
	if needRecover {
		recCount, remaining, recErr := p.recoverOrphanedPaused(scanCtx)
		recovered = recCount
		if recErr == nil && !remaining {
			p.mu.Lock()
			if !p.hasInactivePausedLocked() {
				p.recoveryPending = false
			}
			p.mu.Unlock()
		}
	}

	subs, err := p.host.ListSubscribes(scanCtx)
	if err != nil {
		log.Printf("[MuvyoSubscribeRouter] list subscribes failed: %s", redaction.Error(err, 200, cfg.Secrets()...))
		return map[string]any{"ok": false, "error": redaction.Error(err, 200, cfg.Secrets()...)}
	}

	if len(subs) > 0 {
		supported := false
		for _, s := range subs {
			if s.VersionRulesPresent {
				supported = true
				break
			}
		}
		p.mu.Lock()
		p.hostVersionRulesSupported = &supported
		p.mu.Unlock()
	}

	dispatched := 0
	passthrough := 0
	deferredSlots := 0
	for _, sub := range subs {
		if scanCtx.Err() != nil || p.isStopped() {
			break
		}
		if sub.ID <= 0 || strings.ToUpper(strings.TrimSpace(sub.State)) != "N" {
			continue
		}
		if p.isSeenOrInflight(sub.ID) {
			continue
		}

		cSub := completion.Subscribe{
			ID:                  sub.ID,
			Name:                sub.Name,
			Year:                sub.Year,
			Type:                sub.Type,
			TMDBID:              sub.TMDBID,
			Season:              sub.Season,
			TotalEpisode:        sub.TotalEpisode,
			BestVersion:         sub.BestVersion,
			BestVersionFull:     sub.BestVersionFull,
			ReplaceOldOnUpgrade: sub.ReplaceOldOnUpgrade,
			HoldForBestVersion:  sub.HoldForBestVersion,
			VersionRules:        sub.VersionRules,
			VersionRulesPresent: sub.VersionRulesPresent,
			Username:            sub.Username,
			State:               sub.State,
		}
		decision := completion.Evaluate(scanCtx, cSub, nil, completion.Options{
			HandleMovies:                bool(cfg.HandleMovies),
			SkipBestVersion:             bool(cfg.SkipBestVersion),
			SkipVersionRules:            bool(cfg.SkipVersionRules),
			AllowUnverifiedVersionRules: bool(cfg.AllowUnverifiedVersionRules),
			AllowCompletedPastSeason:    true,
			AllowCompletedLatestSeason:  bool(cfg.AllowCompletedLatestSeason),
			LatestSeasonQuietDays:       int(cfg.LatestSeasonQuietDays),
			UserAllowlist:               cfg.UserAllowlist,
			UserBlocklist:               cfg.UserBlocklist,
			TMDBFetcher: func(fctx context.Context, tid int, kind string) (*tmdb.MediaInfo, error) {
				if tmdbClient == nil || !tmdbClient.Configured() {
					return nil, nil
				}
				return tmdbClient.FetchDetails(fctx, tid, kind)
			},
		})

		if !decision.Eligible {
			passthrough++
			p.markSeen(scanCtx, sub.ID, "passthrough_pt")
			p.recordHistory(scanCtx, map[string]any{
				"timestamp":    nowISO(),
				"subscribe_id": sub.ID,
				"tmdb_id":      sub.TMDBID,
				"title":        decision.Title,
				"season":       decision.Season,
				"media_kind":   decision.MediaKind,
				"status":       "passthrough_pt",
				"reason":       decision.Reason,
			}, cfg.Secrets())
			continue
		}

		// Acquire worker slot BEFORE mutating state to 'S'
		select {
		case workerSem <- struct{}{}:
		default:
			deferredSlots++
			continue
		}

		// Atomically check !p.stopping, claim inflight, and register WaitGroup under p.mu
		// so HandleStop's workerWG.Wait() can NEVER race with workerWG.Add(1).
		p.mu.Lock()
		if p.stopping {
			p.mu.Unlock()
			<-workerSem
			break
		}
		if _, busy := p.inflight[sub.ID]; busy {
			p.mu.Unlock()
			<-workerSem
			continue
		}
		p.inflight[sub.ID] = struct{}{}
		p.workerWG.Add(1)
		p.mu.Unlock()

		abortDispatch := func() {
			p.releaseInflight(sub.ID)
			<-workerSem
			p.workerWG.Done()
		}

		// Re-verify subscription is still in state 'N' after TMDB latency before pausing
		if st, why, _ := p.verifySubscribeState(scanCtx, sub.ID, sub.TMDBID, "N"); st != stateMatch {
			abortDispatch()
			log.Printf("[MuvyoSubscribeRouter] subscribe #%d not in N before pause (%s); skip", sub.ID, why)
			continue
		}

		if p.isStopped() {
			abortDispatch()
			break
		}

		// Persist in_flight_paused BEFORE setting 'S' so crash/stop recovery can safely restore it
		p.setInFlightPaused(scanCtx, InFlightPausedRecord{
			SubscribeID: sub.ID,
			TMDBID:      sub.TMDBID,
			Stage:       "paused",
			PausedAt:    nowISO(),
		})

		// Synchronously pause subscription (state='S') and confirm updated_ids
		if _, err := p.host.UpdateSubscribeState(scanCtx, []int{sub.ID}, "S"); err != nil {
			if scanCtx.Err() != nil {
				// Context canceled during pause request: keep in_flight_paused for idempotent recovery
				p.mu.Lock()
				p.recoveryPending = true
				p.mu.Unlock()
			} else {
				p.clearInFlightPaused(context.Background(), sub.ID)
			}
			abortDispatch()
			log.Printf("[MuvyoSubscribeRouter] pause subscribe #%d failed: %s", sub.ID, redaction.Error(err, 200, cfg.Secrets()...))
			continue
		}

		p.markSeen(scanCtx, sub.ID, "routing")
		dispatched++
		go p.runWorker(lifeCtx, workerSem, sub, decision, cfg)
	}

	return map[string]any{
		"ok":             true,
		"scanned":        len(subs),
		"dispatched":     dispatched,
		"passthrough":    passthrough,
		"deferred_slots": deferredSlots,
		"recovered":      recovered,
	}
}

func (p *Plugin) restoreToPT(subID, expectedTMDBID int, cfg config.Config, title, reason string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	st, why, verr := p.verifySubscribeState(ctx, subID, expectedTMDBID, "S")
	if st == stateDrifted {
		// Confirmed no longer paused on host; safe to clear in_flight_paused
		p.clearInFlightPaused(ctx, subID)
		log.Printf("[MuvyoSubscribeRouter] skip restore #%d to R (%s)", subID, why)
		return false
	}
	if st == stateCheckErr {
		// Transient query failure: KEEP in_flight_paused and mark recoveryPending so next cycle/restart retries recovery
		p.mu.Lock()
		p.recoveryPending = true
		p.mu.Unlock()
		log.Printf("[MuvyoSubscribeRouter] verify before restore #%d failed (%s): %s", subID, why, redaction.Error(verr, 200, cfg.Secrets()...))
		p.sendNotice(ctx, cfg, fmt.Sprintf("Muvyo 恢复 PT 状态校验失败（待重试）：%s", title),
			fmt.Sprintf("订阅 #%d 回退 PT 前回查宿主状态失败（%s），已保留恢复记录并将在后续重试，请留意。", subID, reason))
		return false
	}

	if _, err := p.host.UpdateSubscribeState(ctx, []int{subID}, "R"); err != nil {
		// Restore write failed: KEEP in_flight_paused and mark recoveryPending so next cycle/restart retries recovery
		p.mu.Lock()
		p.recoveryPending = true
		p.mu.Unlock()
		log.Printf("[MuvyoSubscribeRouter] restore #%d to R failed: %s", subID, redaction.Error(err, 200, cfg.Secrets()...))
		p.sendNotice(ctx, cfg, fmt.Sprintf("Muvyo 恢复 PT 失败（需人工处理）：%s", title),
			fmt.Sprintf("订阅 #%d 回退 PT 时将状态恢复为 R 失败（%s），当前可能仍为暂停态，请人工核查。", subID, reason))
		return false
	}
	p.clearInFlightPaused(ctx, subID)
	return true
}

func (p *Plugin) runWorker(lifeCtx context.Context, workerSem chan struct{}, sub sdk.HostSubscribe, decision completion.Decision, cfg config.Config) {
	defer p.workerWG.Done()
	defer func() { <-workerSem }()
	defer p.releaseInflight(sub.ID)

	secrets := cfg.Secrets()
	isStopped := func() bool {
		return p.isStopped() || lifeCtx.Err() != nil
	}

	if isStopped() {
		p.restoreToPT(sub.ID, sub.TMDBID, cfg, decision.Title, "plugin_stopped_before_worker_start")
		return
	}

	// Re-verify subscription is still paused ('S') before touching MV3
	st, why, verr := p.verifySubscribeState(lifeCtx, sub.ID, sub.TMDBID, "S")
	if st == stateDrifted {
		p.clearInFlightPaused(context.Background(), sub.ID)
		p.recordHistory(context.Background(), map[string]any{
			"timestamp":    nowISO(),
			"subscribe_id": sub.ID,
			"tmdb_id":      sub.TMDBID,
			"title":        decision.Title,
			"season":       decision.Season,
			"status":       "skipped_state_drifted",
			"reason":       "subscribe_changed_before_mv3:" + why,
		}, secrets)
		return
	}
	if st == stateCheckErr {
		reason := "verify_before_mv3_error:" + why
		if isStopped() {
			reason = "plugin_stopped_during_verify"
		} else if verr != nil {
			reason = "verify_before_mv3_error:" + redaction.Error(verr, 200, secrets...)
		}
		p.restoreToPT(sub.ID, sub.TMDBID, cfg, decision.Title, reason)
		return
	}

	client, err := p.buildMVClient(cfg)
	if err != nil {
		restored := p.restoreToPT(sub.ID, sub.TMDBID, cfg, decision.Title, "mv_client_init_failed")
		p.recordHistory(context.Background(), map[string]any{
			"timestamp":    nowISO(),
			"subscribe_id": sub.ID,
			"tmdb_id":      sub.TMDBID,
			"title":        decision.Title,
			"season":       decision.Season,
			"status":       "fallback_pt",
			"restored_pt":  restored,
			"reason":       "mv_client_init_failed:" + redaction.Error(err, 200, secrets...),
		}, secrets)
		return
	}

	p.mu.RLock()
	probeRunner := p.probeRunner
	sleepFn := p.sleepFunc
	p.mu.RUnlock()

	runCfg := pipeline.RouterConfigFromPluginConfig(cfg, nil)
	var embyRefreshFn pipeline.EmbyRefreshFunc
	if bool(cfg.AutoRefreshEmby) && p.host != nil && p.host.Available() {
		mediaType := sub.Type
		if strings.TrimSpace(mediaType) == "" {
			if decision.MediaKind == "movie" {
				mediaType = "电影"
			} else {
				mediaType = "电视剧"
			}
		}
		embyRefreshFn = func(rctx context.Context, paths []string) (map[string]any, error) {
			return p.host.RefreshMediaServer(rctx, paths, mediaType)
		}
	}

	res := pipeline.Run(lifeCtx, client, decision, pipeline.RunOptions{
		TMDBID:      sub.TMDBID,
		Config:      runCfg,
		RunID:       fmt.Sprintf("sub%d_%d", sub.ID, time.Now().Unix()),
		ProbeRunner: probeRunner,
		ShouldStop:  isStopped,
		OnBeforeReceive: func() error {
			if isStopped() {
				return pipeline.ErrStopped
			}
			bst, bwhy, berr := p.verifySubscribeState(lifeCtx, sub.ID, sub.TMDBID, "S")
			if bst == stateDrifted {
				return fmt.Errorf("%w: %s", pipeline.ErrSubscribeDrifted, bwhy)
			}
			if bst == stateCheckErr {
				if isStopped() {
					return pipeline.ErrStopped
				}
				return fmt.Errorf("verify_state_error: %w", berr)
			}
			p.setInFlightPaused(lifeCtx, InFlightPausedRecord{
				SubscribeID: sub.ID,
				TMDBID:      sub.TMDBID,
				Stage:       "receiving",
				PausedAt:    nowISO(),
			})
			return nil
		},
		SleepFunc:         sleepFn,
		EmbyRefreshRunner: embyRefreshFn,
	})

	bgCtx := context.Background()
	record := res.Sanitized(secrets...)
	record["timestamp"] = nowISO()
	record["subscribe_id"] = sub.ID
	record["tmdb_id"] = sub.TMDBID
	record["title"] = decision.Title
	record["season"] = decision.Season
	record["media_kind"] = decision.MediaKind
	p.recordHistory(bgCtx, record, secrets)

	switch res.Status {
	case "aborted_drifted":
		p.clearInFlightPaused(bgCtx, sub.ID)
	case "aborted_stopped":
		p.restoreToPT(sub.ID, sub.TMDBID, cfg, decision.Title, res.Reason)
	case "routed_ok":
		if cfg.OnSuccessAction == "complete" {
			cst, cwhy, _ := p.verifySubscribeState(bgCtx, sub.ID, sub.TMDBID, "S")
			if cst != stateMatch {
				p.clearInFlightPaused(bgCtx, sub.ID)
				p.sendNotice(bgCtx, cfg, fmt.Sprintf("Muvyo 分流已整理但订阅状态已变化：%s", decision.Title),
					fmt.Sprintf("订阅 #%d 云盘整理已完成，但当前订阅状态异常或已变化（%s），未自动删除原订阅，请人工核查。", sub.ID, cwhy))
				return
			}
			mediaType := sub.Type
			if strings.TrimSpace(mediaType) == "" {
				if decision.MediaKind == "movie" {
					mediaType = "电影"
				} else {
					mediaType = "电视剧"
				}
			}
			title := strings.TrimSpace(sub.Name)
			if title == "" {
				title = decision.Title
			}
			addReq := sdk.AddSubscribeRequest{
				Title:        redaction.Text(title, 200, secrets...),
				Year:         sub.Year,
				Type:         mediaType,
				TMDBID:       sub.TMDBID,
				DoubanID:     sub.DoubanID,
				BangumiID:    sub.BangumiID,
				EpisodeGroup: sub.EpisodeGroup,
				Season:       sub.Season,
				Poster:       sub.Poster,
				Vote:         sub.Vote,
				TotalEpisode: sub.TotalEpisode,
				Username:     sub.Username,
			}
			if err := p.host.AddSubscribeHistory(bgCtx, addReq); err != nil {
				p.clearInFlightPaused(bgCtx, sub.ID)
				p.sendNotice(bgCtx, cfg, fmt.Sprintf("Muvyo 分流已整理但归档失败：%s", decision.Title),
					fmt.Sprintf("订阅 #%d 云盘整理已完成，但写入订阅历史失败（%s），未删除原订阅，请人工核查。", sub.ID, redaction.Error(err, 200, secrets...)))
				return
			}
			if _, err := p.host.RemoveSubscribes(bgCtx, []int{sub.ID}); err != nil {
				p.clearInFlightPaused(bgCtx, sub.ID)
				p.sendNotice(bgCtx, cfg, fmt.Sprintf("Muvyo 分流已整理但删订失败：%s", decision.Title),
					fmt.Sprintf("订阅 #%d 已写入历史但删除原订阅未确认成功（%s），请人工核查。", sub.ID, redaction.Error(err, 200, secrets...)))
				return
			}
		}
		p.clearInFlightPaused(bgCtx, sub.ID)
		p.sendNotice(bgCtx, cfg, fmt.Sprintf("Muvyo 分流成功：%s", decision.Title),
			fmt.Sprintf("订阅 #%d 已完成 115 转存、内封中文字幕门禁与云盘整理（共 %d 个视频）。", sub.ID, res.VideoCount))
	case "manual_review_staging":
		if cfg.OnSubtitleGateFail == "fallback_pt" {
			p.restoreToPT(sub.ID, sub.TMDBID, cfg, decision.Title, res.Reason)
		} else {
			// Explicitly parked in manual_reviews; remove from in_flight_paused so restart recovery does not auto-unpause it
			p.clearInFlightPaused(bgCtx, sub.ID)
		}
		p.sendNotice(bgCtx, cfg, fmt.Sprintf("Muvyo 待人工复核：%s", decision.Title),
			fmt.Sprintf("订阅 #%d 停留在 staging（%s），原因：%s。已保留云盘文件，未自动删除。", sub.ID, res.StagingPath, res.Reason))
	case "dry_run_matched":
		p.restoreToPT(sub.ID, sub.TMDBID, cfg, decision.Title, res.Reason)
	default:
		if p.restoreToPT(sub.ID, sub.TMDBID, cfg, decision.Title, res.Reason) {
			p.sendNotice(bgCtx, cfg, fmt.Sprintf("Muvyo 回退 PT：%s", decision.Title),
				fmt.Sprintf("订阅 #%d 未找到合适云盘源或执行失败（%s），已恢复为正常 PT 订阅。", sub.ID, res.Reason))
		}
	}
}

func (p *Plugin) buildMVClient(cfg config.Config) (pipeline.MuvyoClient, error) {
	p.mu.RLock()
	factory := p.mvClientFactory
	p.mu.RUnlock()
	if factory != nil {
		return factory(cfg)
	}
	return mvclient.New(mvclient.Options{
		BaseURL:    cfg.MVBaseURL,
		APIKey:     cfg.MVAPIKey,
		AuthScheme: cfg.MVAuthScheme,
		Timeout:    time.Duration(cfg.MVTimeout) * time.Second,
		Storage:    cfg.MVStorage,
	})
}

func (p *Plugin) sendNotice(ctx context.Context, cfg config.Config, title, text string) {
	if !bool(cfg.Notify) || p.host == nil || !p.host.Available() {
		return
	}
	secrets := cfg.Secrets()
	_ = p.host.SendNotify(ctx, sdk.NotifySendRequest{
		Title: redaction.Text(title, 120, secrets...),
		Text:  redaction.Text(text, 600, secrets...),
		Type:  "subscribe",
	})
}

func (p *Plugin) isSeenOrInflight(id int) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if _, ok := p.inflight[id]; ok {
		return true
	}
	_, seen := p.seenSubs[id]
	return seen
}

func (p *Plugin) releaseInflight(id int) {
	p.mu.Lock()
	delete(p.inflight, id)
	p.mu.Unlock()
}

func (p *Plugin) setInFlightPaused(ctx context.Context, rec InFlightPausedRecord) {
	p.mu.Lock()
	p.inFlightPaused[rec.SubscribeID] = rec
	snapshot := make(map[int]InFlightPausedRecord, len(p.inFlightPaused))
	for k, v := range p.inFlightPaused {
		snapshot[k] = v
	}
	p.mu.Unlock()

	if p.host != nil && p.host.Available() {
		_ = p.host.KVPut(ctx, kvKeyInFlightPaused, snapshot)
	}
}

func (p *Plugin) clearInFlightPaused(ctx context.Context, id int) {
	p.mu.Lock()
	if _, exists := p.inFlightPaused[id]; !exists {
		p.mu.Unlock()
		return
	}
	delete(p.inFlightPaused, id)
	snapshot := make(map[int]InFlightPausedRecord, len(p.inFlightPaused))
	for k, v := range p.inFlightPaused {
		snapshot[k] = v
	}
	p.mu.Unlock()

	if p.host != nil && p.host.Available() {
		_ = p.host.KVPut(ctx, kvKeyInFlightPaused, snapshot)
	}
}

func (p *Plugin) markSeen(ctx context.Context, id int, state string) {
	p.mu.Lock()
	p.seenSubs[id] = state
	if len(p.seenSubs) > maxSeenSubscribeItems {
		for k := range p.seenSubs {
			if k != id {
				delete(p.seenSubs, k)
				if len(p.seenSubs) <= maxSeenSubscribeItems {
					break
				}
			}
		}
	}
	snapshot := make(map[int]string, len(p.seenSubs))
	for k, v := range p.seenSubs {
		snapshot[k] = v
	}
	p.mu.Unlock()

	if p.host != nil && p.host.Available() {
		_ = p.host.KVPut(ctx, kvKeySeenSubs, snapshot)
	}
}

func (p *Plugin) unmarkSeen(ctx context.Context, id int) {
	p.mu.Lock()
	if _, exists := p.seenSubs[id]; !exists {
		p.mu.Unlock()
		return
	}
	delete(p.seenSubs, id)
	snapshot := make(map[int]string, len(p.seenSubs))
	for k, v := range p.seenSubs {
		snapshot[k] = v
	}
	p.mu.Unlock()

	if p.host != nil && p.host.Available() {
		_ = p.host.KVPut(ctx, kvKeySeenSubs, snapshot)
	}
}

func (p *Plugin) recordHistory(ctx context.Context, entry map[string]any, secrets []string) {
	sanitized, _ := redaction.Data(entry, secrets...).(map[string]any)
	if sanitized == nil {
		return
	}

	p.mu.Lock()
	p.history = append([]map[string]any{sanitized}, p.history...)
	if len(p.history) > maxHistoryItems {
		p.history = p.history[:maxHistoryItems]
	}
	histCopy := append([]map[string]any(nil), p.history...)

	var revCopy []map[string]any
	if status, _ := sanitized["status"].(string); status == "manual_review_staging" {
		p.manualReviews = append([]map[string]any{sanitized}, p.manualReviews...)
		if len(p.manualReviews) > maxManualReviewItems {
			p.manualReviews = p.manualReviews[:maxManualReviewItems]
		}
		revCopy = append([]map[string]any(nil), p.manualReviews...)
	}
	p.mu.Unlock()

	if p.host != nil && p.host.Available() {
		_ = p.host.KVPut(ctx, kvKeyHistory, histCopy)
		if revCopy != nil {
			_ = p.host.KVPut(ctx, kvKeyManualReviews, revCopy)
		}
	}
}

func (p *Plugin) loadKVState(ctx context.Context) {
	if p.host == nil || !p.host.Available() {
		return
	}
	var hist []map[string]any
	if found, err := p.host.KVGet(ctx, kvKeyHistory, &hist); err == nil && found {
		p.mu.Lock()
		p.history = hist
		p.mu.Unlock()
	}
	var revs []map[string]any
	if found, err := p.host.KVGet(ctx, kvKeyManualReviews, &revs); err == nil && found {
		p.mu.Lock()
		p.manualReviews = revs
		p.mu.Unlock()
	}
	var seen map[int]string
	if found, err := p.host.KVGet(ctx, kvKeySeenSubs, &seen); err == nil && found && seen != nil {
		p.mu.Lock()
		p.seenSubs = seen
		p.mu.Unlock()
	}
	var paused map[int]InFlightPausedRecord
	if found, err := p.host.KVGet(ctx, kvKeyInFlightPaused, &paused); err == nil && found && paused != nil {
		p.mu.Lock()
		p.inFlightPaused = paused
		p.mu.Unlock()
	}
}

func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}

func nowISO() string {
	return time.Now().UTC().Format(time.RFC3339)
}
