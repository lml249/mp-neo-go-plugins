// 修改自 ShowMak3r19/MoviePilot-Plugins@9d19539，2026-12-22 由 lml249 修改。
// 上游移植自 jxxghp/MoviePilot-Plugins；本文件以 GPL-3.0 许可发布，见仓库根目录 LICENSE 与 UPSTREAM.md。

package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/lml249/mp-neo-go-plugins/internal/webui"
)

const (
	kvHistoryKey   = "history"
	kvProcessedKey = "processed_ids"
	maxHistory     = 200

	defaultOwnerName = "豆瓣想看"
)

// embeddedManifestRaw 是版本号等元数据的唯一来源，代码中不再另行硬编码。
//
//go:embed manifest.yaml
var embeddedManifestRaw []byte

var embeddedManifest = sync.OnceValue(func() pluginsdk.Manifest {
	m, err := pluginsdk.ParseManifest(embeddedManifestRaw)
	if err != nil {
		panic("内置 manifest.yaml 无效: " + err.Error())
	}
	return *m
})

type Config struct {
	Enabled      bool   `json:"enabled"`
	Notify       bool   `json:"notify"`
	Cron         string `json:"cron"`
	Days         int    `json:"days"`
	Users        string `json:"users"`
	BaselineTime string `json:"baseline_time"`

	// DefaultUsername 是未绑定 Emby 用户的豆瓣账号所建订阅的归属用户名。
	DefaultUsername string `json:"default_username"`
}

type HistoryItem struct {
	Time     string `json:"time"`
	DoubanID string `json:"douban_id"`
	Title    string `json:"title"`
	Year     string `json:"year,omitempty"`
	Type     string `json:"type"`
	TMDBID   int    `json:"tmdb_id,omitempty"`
	Status   string `json:"status"`
	Detail   string `json:"detail,omitempty"`
	Username string `json:"username,omitempty"`
}

// UnmarshalJSON keeps backward compatibility with legacy Python DoubanSync history entries
// (which used "doubanid" / "media_id", "tmdbid", and "action").
func (h *HistoryItem) UnmarshalJSON(data []byte) error {
	type alias struct {
		Time         string          `json:"time"`
		DoubanID     string          `json:"douban_id"`
		LegacyDouban string          `json:"doubanid"`
		MediaID      string          `json:"media_id"`
		Title        string          `json:"title"`
		Year         json.RawMessage `json:"year"`
		Type         string          `json:"type"`
		TMDBID       int             `json:"tmdb_id"`
		LegacyTMDBID int             `json:"tmdbid"`
		Status       string          `json:"status"`
		Action       string          `json:"action"`
		Detail       string          `json:"detail"`
		Username     string          `json:"username"`
	}
	var raw alias
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	h.Time = strings.TrimSpace(raw.Time)
	h.DoubanID = strings.TrimSpace(raw.DoubanID)
	if h.DoubanID == "" {
		h.DoubanID = strings.TrimSpace(raw.LegacyDouban)
	}
	if h.DoubanID == "" {
		h.DoubanID = strings.TrimSpace(raw.MediaID)
	}
	h.Title = strings.TrimSpace(raw.Title)
	h.Year = decodeLooseString(raw.Year)
	h.Type = strings.TrimSpace(raw.Type)
	h.TMDBID = raw.TMDBID
	if h.TMDBID == 0 {
		h.TMDBID = raw.LegacyTMDBID
	}
	h.Status = strings.TrimSpace(raw.Status)
	if h.Status == "" && raw.Action != "" {
		switch strings.ToLower(strings.TrimSpace(raw.Action)) {
		case "subscribe":
			h.Status = "已添加订阅"
		case "exist":
			h.Status = "媒体库已存在"
		case "download":
			h.Status = "已搜索下载"
		default:
			h.Status = strings.TrimSpace(raw.Action)
		}
	}
	h.Detail = strings.TrimSpace(raw.Detail)
	h.Username = strings.TrimSpace(raw.Username)
	return nil
}

func decodeLooseString(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		return strings.TrimSpace(str)
	}
	var n int
	if err := json.Unmarshal(raw, &n); err == nil && n > 0 {
		return strconv.Itoa(n)
	}
	return strings.Trim(s, `"`)
}

// ProcessedMark is stored in an independent unbounded KV map so clearing display history
// or exceeding 200 history rows never causes old Douban wish items to be re-subscribed.
type ProcessedMark struct {
	Title  string `json:"title,omitempty"`
	Status string `json:"status,omitempty"`
	Time   string `json:"time,omitempty"`
}

type Plugin struct {
	mu        sync.RWMutex
	runMu     sync.Mutex
	host      *pluginsdk.HostClient
	cfg       Config
	history   []HistoryItem
	processed map[string]ProcessedMark
	lastRun   string

	// fetchRSS 默认为 fetchDoubanRSS，测试中可替换以避免访问外网。
	fetchRSS func(ctx context.Context, host *pluginsdk.HostClient, feedURL string) ([]byte, error)
}

var (
	_ pluginsdk.Plugin              = (*Plugin)(nil)
	_ pluginsdk.UISchemaPlugin      = (*Plugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*Plugin)(nil)
	_ pluginsdk.CronPlugin          = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
)

func NewPlugin() *Plugin {
	return &Plugin{
		cfg: Config{
			Enabled: false,
			Notify:  true,
			Cron:    "*/30 * * * *",
			Days:    7,

			DefaultUsername: defaultOwnerName,
		},
		processed: make(map[string]ProcessedMark),
		fetchRSS:  fetchDoubanRSS,
	}
}

func (p *Plugin) Manifest() pluginsdk.Manifest {
	if exeDir := strings.TrimSpace(os.Getenv(pluginsdk.EnvPluginDir)); exeDir != "" {
		if m, err := pluginsdk.LoadManifestFile(filepath.Join(exeDir, "manifest.yaml")); err == nil && m != nil {
			return *m
		}
	}
	if m, err := pluginsdk.LoadManifestFile("manifest.yaml"); err == nil && m != nil {
		return *m
	}
	return embeddedManifest()
}

func (p *Plugin) applyConfigMap(m map[string]any) {
	if m == nil {
		return
	}
	p.cfg.Enabled = webui.AsBool(m, "enabled", p.cfg.Enabled)
	p.cfg.Notify = webui.AsBool(m, "notify", p.cfg.Notify)
	if c := strings.TrimSpace(webui.AsString(m, "cron", "")); c != "" {
		p.cfg.Cron = c
	}
	p.cfg.Days = webui.AsInt(m, "days", p.cfg.Days)
	if p.cfg.Days <= 0 {
		p.cfg.Days = 7
	}
	p.cfg.Users = strings.TrimSpace(webui.AsString(m, "users", p.cfg.Users))
	p.cfg.DefaultUsername = nonEmptyOr(strings.TrimSpace(webui.AsString(m, "default_username", p.cfg.DefaultUsername)), defaultOwnerName)
	if _, ok := m["baseline_time"]; ok {
		p.cfg.BaselineTime = strings.TrimSpace(webui.AsString(m, "baseline_time", ""))
	}
}

func (p *Plugin) configMapLocked() map[string]any {
	return map[string]any{
		"enabled":          p.cfg.Enabled,
		"notify":           p.cfg.Notify,
		"cron":             p.cfg.Cron,
		"days":             p.cfg.Days,
		"users":            p.cfg.Users,
		"default_username": p.cfg.DefaultUsername,
		"baseline_time":    p.cfg.BaselineTime,
	}
}

func (p *Plugin) cronJobsLocked() []pluginsdk.CronJobSpec {
	if !p.cfg.Enabled || strings.TrimSpace(p.cfg.Cron) == "" {
		return nil
	}
	return []pluginsdk.CronJobSpec{
		{ID: "DoubanSyncJob", Name: "豆瓣想看定时同步", Expr: p.cfg.Cron, Action: "/run"},
	}
}

func isProcessedStatus(status string) bool {
	switch strings.TrimSpace(status) {
	case "已添加订阅", "媒体库已存在", "订阅已存在", "已搜索下载", "基准标记", "基准已跳过":
		return true
	default:
		return false
	}
}

func (p *Plugin) Init(ctx context.Context, host *pluginsdk.HostClient, req pluginsdk.InitRequest) (*pluginsdk.InitResponse, error) {
	p.mu.Lock()
	p.host = host
	p.applyConfigMap(req.Config)
	if p.processed == nil {
		p.processed = make(map[string]ProcessedMark)
	}
	enabled := p.cfg.Enabled
	crons := p.cronJobsLocked()
	p.mu.Unlock()

	if host != nil {
		var savedHist []HistoryItem
		if found, err := host.KVGet(ctx, kvHistoryKey, &savedHist); err == nil && found {
			p.mu.Lock()
			p.history = savedHist
			p.mu.Unlock()
		}
		var savedProc map[string]ProcessedMark
		if found, err := host.KVGet(ctx, kvProcessedKey, &savedProc); err == nil && found && savedProc != nil {
			p.mu.Lock()
			p.processed = savedProc
			p.mu.Unlock()
		}
		// Backfill any DoubanIDs from loaded history into processed_ids so upgrading never loses dedup markers.
		migrated := 0
		p.mu.Lock()
		for _, h := range p.history {
			if h.DoubanID != "" && isProcessedStatus(h.Status) {
				if _, exists := p.processed[h.DoubanID]; !exists {
					p.processed[h.DoubanID] = ProcessedMark{
						Title:  h.Title,
						Status: h.Status,
						Time:   h.Time,
					}
					migrated++
				}
			}
		}
		var snapshot map[string]ProcessedMark
		if migrated > 0 {
			snapshot = cloneProcessedMap(p.processed)
		}
		p.mu.Unlock()
		if migrated > 0 {
			_ = host.KVSet(ctx, kvProcessedKey, snapshot)
		}
	}

	m := p.Manifest()
	return &pluginsdk.InitResponse{
		OK:         true,
		Enabled:    enabled,
		SidebarNav: m.SidebarNav,
		CronJobs:   crons,
	}, nil
}

func (p *Plugin) Stop(_ context.Context) error { return nil }

func (p *Plugin) RuntimeStatus(_ context.Context) (bool, []pluginsdk.SidebarNavItem, []pluginsdk.CronJobSpec) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	m := p.Manifest()
	if !p.cfg.Enabled {
		return false, nil, nil
	}
	return true, m.SidebarNav, p.cronJobsLocked()
}

func (p *Plugin) OnCron(ctx context.Context, _ string) error {
	p.mu.RLock()
	en := p.cfg.Enabled
	p.mu.RUnlock()
	if !en {
		return nil
	}
	_, err := p.syncAll(ctx)
	return err
}

func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	switch req.Action {
	case "/run":
		msg, err := p.syncAll(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/mark_existing":
		msg, err := p.markExistingAsProcessed(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(map[string]any{"message": msg}, msg)
	case "/config":
		if req.Method == http.MethodPost || req.Method == http.MethodPut {
			var body map[string]any
			if err := json.Unmarshal(req.Body, &body); err != nil {
				return pluginsdk.Fail("无效 JSON")
			}
			if err := p.saveConfig(ctx, body); err != nil {
				return pluginsdk.Fail("保存配置失败: " + err.Error())
			}
			p.mu.RLock()
			m := p.configMapLocked()
			p.mu.RUnlock()
			return pluginsdk.OK(m, "配置已保存并生效")
		}
		p.mu.RLock()
		m := p.configMapLocked()
		p.mu.RUnlock()
		return pluginsdk.OK(m)
	case "/clear":
		p.clearHistory(ctx)
		return pluginsdk.OK(nil, "已清空运行记录（已打标去重集合已保留）")
	default:
		return pluginsdk.OK(map[string]any{"ok": true})
	}
}

func (p *Plugin) saveConfig(ctx context.Context, body map[string]any) error {
	p.mu.Lock()
	p.applyConfigMap(body)
	cfgMap := p.configMapLocked()
	host := p.host
	p.mu.Unlock()
	if host != nil {
		return host.ConfigSave(ctx, cfgMap)
	}
	return nil
}

func (p *Plugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	clean := "/" + strings.TrimLeft(strings.TrimSpace(r.URL.Path), "/")
	switch {
	case clean == "/ping":
		webui.WriteOK(w, map[string]any{"pong": true}, "ok")
	case clean == "/state" && r.Method == http.MethodGet:
		p.serveState(w)
	case clean == "/config" && (r.Method == http.MethodPost || r.Method == http.MethodPut):
		var body map[string]any
		if err := webui.DecodeBody(r, &body); err != nil {
			webui.WriteErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := p.saveConfig(r.Context(), body); err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, nil, "配置已保存")
	case clean == "/run" && r.Method == http.MethodPost:
		msg, err := p.syncAll(r.Context())
		if err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, map[string]any{"message": msg}, msg)
	case clean == "/mark_existing" && r.Method == http.MethodPost:
		msg, err := p.markExistingAsProcessed(r.Context())
		if err != nil {
			webui.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		webui.WriteOK(w, map[string]any{"message": msg}, msg)
	case clean == "/clear" && r.Method == http.MethodPost:
		p.clearHistory(r.Context())
		webui.WriteOK(w, nil, "已清空运行记录（已打标去重集合已保留）")
	default:
		webui.WriteErr(w, http.StatusNotFound, "未知路径")
	}
}

// clearHistory only clears UI display records and intentionally keeps p.processed intact.
func (p *Plugin) clearHistory(ctx context.Context) {
	p.mu.Lock()
	p.history = nil
	host := p.host
	p.mu.Unlock()
	if host != nil {
		_ = host.KVSet(ctx, kvHistoryKey, []HistoryItem{})
	}
}

func (p *Plugin) UISchema(_ context.Context) (*pluginsdk.UISchema, error) {
	return p.buildPanelState().ToUISchema(), nil
}

func (p *Plugin) serveState(w http.ResponseWriter) {
	webui.WriteOK(w, p.buildPanelState(), "ok")
}

func (p *Plugin) buildPanelState() webui.PanelState {
	p.mu.RLock()
	cfg := p.cfg
	cfgMap := p.configMapLocked()
	hist := append([]HistoryItem(nil), p.history...)
	procCount := len(p.processed)
	lastRun := p.lastRun
	p.mu.RUnlock()

	rows := make([]map[string]any, 0, len(hist))
	for _, h := range hist {
		rows = append(rows, map[string]any{
			"time":     h.Time,
			"title":    h.Title,
			"year":     h.Year,
			"type":     h.Type,
			"ids":      fmt.Sprintf("DB:%s / TMDB:%d", h.DoubanID, h.TMDBID),
			"status":   h.Status,
			"detail":   h.Detail,
			"username": h.Username,
		})
	}
	return webui.PanelState{
		PluginID: "DoubanSync",
		Title:    "豆瓣想看",
		Subtitle: "同步豆瓣用户想看 RSS 数据，经季号解析、TMDB 识别与跨用户/媒体库查重后自动添加订阅",
		Version:  embeddedManifest().Version,
		Enabled:  cfg.Enabled,
		Notice:   "已处理去重集合独立持久化（不设 200 条上限），点击「清空运行记录」不会丢失去重标记。若新增豆瓣账号或不想同步存量想看，可先点击右上角「标记当前想看为已处理」。",
		CanRun:   true,
		ExtraActions: []pluginsdk.UIActionButton{
			{
				ID:             "mark_existing",
				Label:          "标记当前想看为已处理",
				Variant:        "secondary",
				Icon:           "check",
				Action:         "/mark_existing",
				Method:         "POST",
				ConfirmTitle:   "确认将当前豆瓣想看全部打标为已处理？",
				ConfirmMessage: "会拉取当前豆瓣想看 RSS 条目全部记入去重集合，并将基准时间更新为当前时间（不会新增任何订阅或发送通知）。之后新加入的想看才会触发自动订阅。",
				RefreshAfter:   true,
			},
		},
		KPIs: []webui.KPI{
			{Label: "已打标去重数", Value: procCount},
			{Label: "运行记录", Value: len(hist)},
			{Label: "监控天数", Value: cfg.Days},
			{Label: "基准时间", Value: nonEmptyOr(cfg.BaselineTime, "不限")},
			{Label: "最近执行", Value: nonEmptyOr(lastRun, "尚未执行")},
		},
		Fields: []webui.FieldSpec{
			{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false},
			{Key: "notify", Label: "发送订阅通知", Type: "boolean", Default: true},
			{
				Key:         "users",
				Label:       "豆瓣用户（多个用逗号分隔）",
				Type:        "text",
				Placeholder: "123456:alice",
				Hint:        "每项可写「豆瓣ID」或「豆瓣ID:Emby用户名」。带用户名时订阅归属该 Emby 用户（不区分大小写）；Emby 中找不到该用户时本轮跳过此账号。只写豆瓣 ID 时归属下方「默认归属用户名」。",
				Full:        true,
			},
			{
				Key:         "default_username",
				Label:       "默认归属用户名",
				Type:        "text",
				Placeholder: defaultOwnerName,
				Default:     defaultOwnerName,
				Hint:        "未绑定 Emby 用户的豆瓣账号所建订阅使用此用户名，留空时使用「" + defaultOwnerName + "」。",
			},
			{Key: "days", Label: "同步最近几天数据", Type: "number", Default: 7},
			{Key: "cron", Label: "执行周期 Cron", Type: "text", Default: "*/30 * * * *"},
			{
				Key:         "baseline_time",
				Label:       "同步基准时间（可选）",
				Type:        "text",
				Placeholder: "2026-12-16 19:20:00",
				Hint:        "填写后仅同步该时间之后新增的豆瓣想看（留空表示不按基准时间过滤）；点击「标记当前想看为已处理」会自动更新为当前时间。",
				Full:        true,
			},
		},
		Config: cfgMap,
		HistoryColumns: []webui.Column{
			{Key: "time", Label: "时间"},
			{Key: "title", Label: "标题"},
			{Key: "year", Label: "年份"},
			{Key: "type", Label: "类型"},
			{Key: "ids", Label: "ID"},
			{Key: "username", Label: "归属用户"},
			{Key: "status", Label: "状态"},
			{Key: "detail", Label: "说明"},
		},
		History: rows,
	}
}

type rssDoc struct {
	Channel struct {
		Items []struct {
			Title   string `xml:"title"`
			Link    string `xml:"link"`
			PubDate string `xml:"pubDate"`
		} `xml:"item"`
	} `xml:"channel"`
}

var (
	reDoubanSubject   = regexp.MustCompile(`subject/(\d+)`)
	reChineseSeason   = regexp.MustCompile(`\s*第([一二三四五六七八九十百零两\d]+)季\s*$`)
	reEnglishSeason   = regexp.MustCompile(`(?i)\s+(?:season\s*|s)(\d{1,2})\s*$`)
	reNonAlphaNumNorm = regexp.MustCompile(`[\s·:：\-_—–/\\()（）【】\[\]《》'"’“”!,，。.?？]+`)
)

// parseTitleSeason splits trailing season markers such as "笼中格斗王 第二季" or "Foo S02"
// into a clean title and season number (0 if no explicit season suffix).
func parseTitleSeason(rawTitle string) (string, int) {
	t := strings.TrimSpace(rawTitle)
	if t == "" {
		return "", 0
	}
	if m := reChineseSeason.FindStringSubmatchIndex(t); len(m) == 4 {
		if n := parseChineseOrArabicNum(t[m[2]:m[3]]); n > 0 && n <= 99 {
			clean := strings.TrimSpace(t[:m[0]])
			if clean != "" {
				return clean, n
			}
		}
	}
	if m := reEnglishSeason.FindStringSubmatchIndex(t); len(m) == 4 {
		if n, err := strconv.Atoi(t[m[2]:m[3]]); err == nil && n > 0 && n <= 99 {
			clean := strings.TrimSpace(t[:m[0]])
			if clean != "" {
				return clean, n
			}
		}
	}
	return t, 0
}

func parseChineseOrArabicNum(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	digits := map[rune]int{
		'零': 0, '一': 1, '二': 2, '两': 2, '三': 3, '四': 4,
		'五': 5, '六': 6, '七': 7, '八': 8, '九': 9,
	}
	total := 0
	cur := 0
	for _, r := range s {
		if v, ok := digits[r]; ok {
			cur = v
			continue
		}
		switch r {
		case '十':
			if cur == 0 {
				cur = 1
			}
			total += cur * 10
			cur = 0
		case '百':
			if cur == 0 {
				cur = 1
			}
			total += cur * 100
			cur = 0
		default:
			return 0
		}
	}
	return total + cur
}

func parseBaselineTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	localLayouts := []string{
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02",
	}
	for _, l := range localLayouts {
		if t, err := time.ParseInLocation(l, s, time.Local); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func normalizeMediaTitle(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return reNonAlphaNumNorm.ReplaceAllString(s, "")
}

func effectiveSeason(mediaType string, seasonPtr *int) int {
	if mediaType != "电视剧" {
		return 0
	}
	if seasonPtr != nil && *seasonPtr > 0 {
		return *seasonPtr
	}
	return 1
}

func matchExistingSubscribe(
	subs []pluginsdk.SubscribeItem,
	hist []pluginsdk.SubscribeHistoryItem,
	doubanID, mediaType, title, year string,
	tmdbID, season int,
) (bool, string) {
	wantSeason := 0
	if mediaType == "电视剧" {
		wantSeason = season
		if wantSeason <= 0 {
			wantSeason = 1
		}
	}
	normTitle := normalizeMediaTitle(title)

	for _, s := range subs {
		if doubanID != "" && strings.TrimSpace(s.DoubanID) == doubanID {
			return true, fmt.Sprintf("已在订阅列表(#%d 豆瓣ID匹配)", s.ID)
		}
		if tmdbID > 0 && s.TMDBID == tmdbID {
			if mediaType != "电视剧" && s.Type != "电视剧" {
				return true, fmt.Sprintf("已在订阅列表(#%d TMDB匹配)", s.ID)
			}
			if mediaType == "电视剧" && s.Type == "电视剧" {
				subSeason := effectiveSeason(s.Type, s.Season)
				if subSeason == wantSeason {
					return true, fmt.Sprintf("已在订阅列表(#%d S%02d TMDB匹配)", s.ID, subSeason)
				}
			}
		}
		if tmdbID == 0 && normTitle != "" && normalizeMediaTitle(s.Name) == normTitle && s.Type == mediaType {
			if year == "" || s.Year == "" || s.Year == year {
				if mediaType != "电视剧" || effectiveSeason(s.Type, s.Season) == wantSeason {
					return true, fmt.Sprintf("已在订阅列表(#%d 标题匹配)", s.ID)
				}
			}
		}
	}

	for _, h := range hist {
		if tmdbID > 0 && h.TMDBID == tmdbID {
			if mediaType != "电视剧" && h.Type != "电视剧" {
				return true, fmt.Sprintf("订阅历史已存在(#%d)", h.ID)
			}
			if mediaType == "电视剧" && h.Type == "电视剧" {
				hSeason := h.Season
				if hSeason <= 0 {
					hSeason = 1
				}
				if hSeason == wantSeason {
					return true, fmt.Sprintf("订阅历史已存在(#%d S%02d)", h.ID, hSeason)
				}
			}
		}
	}
	return false, ""
}

// userBinding 是 users 配置中的一项：豆瓣账号，以及可选绑定的 Emby 用户名。
type userBinding struct {
	DoubanUID string
	EmbyUser  string // 空表示老格式，归属 default_username
}

// parseUserBindings 解析 users 配置，支持「豆瓣ID」与「豆瓣ID:Emby用户名」（冒号兼容全角）。
// 空项忽略；同一豆瓣 ID 重复时以第一个为准；写了冒号却缺少任一侧的项会被忽略，
// 以免把本想绑定的账号误归到默认用户。后两种情况返回告警。
func parseUserBindings(raw string) (bindings []userBinding, warnings []string) {
	seen := make(map[string]bool)
	for _, entry := range webui.SplitCSV(raw) {
		uid, embyUser, bound := strings.Cut(strings.Replace(entry, "：", ":", 1), ":")
		uid, embyUser = strings.TrimSpace(uid), strings.TrimSpace(embyUser)
		if uid == "" || (bound && embyUser == "") {
			warnings = append(warnings, fmt.Sprintf("用户配置 %q 格式无效，已忽略（应为 豆瓣ID 或 豆瓣ID:Emby用户名）", entry))
			continue
		}
		if seen[uid] {
			warnings = append(warnings, fmt.Sprintf("豆瓣用户 %s 重复配置，仅第一个生效", uid))
			continue
		}
		seen[uid] = true
		bindings = append(bindings, userBinding{DoubanUID: uid, EmbyUser: embyUser})
	}
	return bindings, warnings
}

// ownerResolver 把豆瓣账号解析为订阅归属用户名。
type ownerResolver struct {
	defaultUsername string
	embyNames       []string
	// complete 表示每台 Emby 都返回了非空用户列表。宿主在某台查询失败时仍会返回该服务器，
	// 只是用户列表为空，因此名单不完整时不能据此断定用户不存在。
	complete bool
}

// newOwnerResolver 在每轮同步开始时读取一次 Emby 用户列表；没有任何绑定项时不访问 Emby。
func newOwnerResolver(ctx context.Context, host *pluginsdk.HostClient, defaultUsername string, bindings []userBinding) ownerResolver {
	r := ownerResolver{defaultUsername: nonEmptyOr(defaultUsername, defaultOwnerName)}
	needEmby := false
	for _, b := range bindings {
		if b.EmbyUser != "" {
			needEmby = true
			break
		}
	}
	if !needEmby {
		return r
	}
	servers, err := host.ListEmbyServers(ctx)
	if err != nil {
		pluginsdk.LogWarn(fmt.Sprintf("读取 Emby 用户列表失败，本轮直接使用配置中的用户名: %v", err))
		return r
	}
	r.complete = len(servers) > 0
	for _, s := range servers {
		before := len(r.embyNames)
		for _, u := range s.Users {
			if name := strings.TrimSpace(u.Name); name != "" {
				r.embyNames = append(r.embyNames, name)
			}
		}
		if len(r.embyNames) == before {
			r.complete = false
			pluginsdk.LogWarn(fmt.Sprintf("Emby 服务器 %q 返回的用户列表为空，本轮用户名单不完整", s.Name))
		}
	}
	if len(servers) == 0 {
		pluginsdk.LogWarn("宿主未返回任何 Emby 服务器，本轮直接使用配置中的用户名")
	}
	return r
}

// resolve 返回归属用户名；名单不完整且未命中时直接使用配置中的用户名。
// ok=false 表示名单完整但不存在该用户，调用方应跳过此账号。
func (r ownerResolver) resolve(b userBinding) (owner string, ok bool) {
	if b.EmbyUser == "" {
		return r.defaultUsername, true
	}
	match := ""
	for _, name := range r.embyNames {
		if name == b.EmbyUser { // 多台 Emby 存在仅大小写不同的用户时，优先完全一致的
			return name, true
		}
		if match == "" && strings.EqualFold(name, b.EmbyUser) {
			match = name
		}
	}
	if match == "" && !r.complete {
		pluginsdk.LogWarn(fmt.Sprintf("Emby 用户名单不完整，无法核实豆瓣用户 %s 绑定的 %q，直接使用配置中的用户名", b.DoubanUID, b.EmbyUser))
		return b.EmbyUser, true
	}
	return match, match != ""
}

func (p *Plugin) markExistingAsProcessed(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	p.mu.RUnlock()

	if host == nil {
		return "", fmt.Errorf("宿主客户端未初始化")
	}
	users, errs := parseUserBindings(cfg.Users)
	for _, w := range errs {
		pluginsdk.LogWarn(w)
	}
	if len(users) == 0 {
		return withWarnings("未配置豆瓣用户 ID，无法打标", errs), nil
	}

	nowStr := time.Now().Format("2006-01-02 15:04:05")
	totalRSS := 0
	newlyMarked := 0

	for _, u := range users {
		uid := u.DoubanUID
		feedURL := fmt.Sprintf("https://www.douban.com/feed/people/%s/interests", uid)
		body, err := p.fetchRSS(ctx, host, feedURL)
		if err != nil {
			errs = append(errs, fmt.Sprintf("用户 %s RSS 拉取失败: %v", uid, err))
			continue
		}
		var doc rssDoc
		if err := xml.Unmarshal(body, &doc); err != nil {
			errs = append(errs, fmt.Sprintf("用户 %s RSS 解析失败: %v", uid, err))
			continue
		}
		for _, item := range doc.Channel.Items {
			if !strings.HasPrefix(strings.TrimSpace(item.Title), "想看") {
				continue
			}
			m := reDoubanSubject.FindStringSubmatch(item.Link)
			if len(m) < 2 {
				continue
			}
			doubanID := m[1]
			rawTitle := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(item.Title), "想看"))
			totalRSS++
			if p.markProcessedLocked(doubanID, ProcessedMark{
				Title:  rawTitle,
				Status: "基准标记",
				Time:   nowStr,
			}) {
				newlyMarked++
			}
		}
	}

	// Always advance baseline_time to now and persist both processed_ids and config.
	p.mu.Lock()
	p.cfg.BaselineTime = nowStr
	cfgMap := p.configMapLocked()
	procSnap := cloneProcessedMap(p.processed)
	procTotal := len(p.processed)
	p.mu.Unlock()

	if err := host.KVSet(ctx, kvProcessedKey, procSnap); err != nil {
		return "", fmt.Errorf("保存去重集合失败: %w", err)
	}
	if err := host.ConfigSave(ctx, cfgMap); err != nil {
		return "", fmt.Errorf("保存基准时间失败: %w", err)
	}

	msg := fmt.Sprintf("打标完成：扫描当前 RSS %d 条想看，新增标记 %d 条（累计已打标 %d 条），基准时间已设为 %s",
		totalRSS, newlyMarked, procTotal, nowStr)
	msg = withWarnings(msg, errs)
	pluginsdk.LogInfo(msg)
	return msg, nil
}

func (p *Plugin) markProcessedLocked(doubanID string, mark ProcessedMark) bool {
	if strings.TrimSpace(doubanID) == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.processed == nil {
		p.processed = make(map[string]ProcessedMark)
	}
	if _, exists := p.processed[doubanID]; exists {
		return false
	}
	p.processed[doubanID] = mark
	return true
}

func (p *Plugin) markProcessedAndSave(ctx context.Context, doubanID string, mark ProcessedMark) {
	if strings.TrimSpace(doubanID) == "" {
		return
	}
	p.mu.Lock()
	if p.processed == nil {
		p.processed = make(map[string]ProcessedMark)
	}
	p.processed[doubanID] = mark
	snap := cloneProcessedMap(p.processed)
	host := p.host
	p.mu.Unlock()
	if host != nil {
		_ = host.KVSet(ctx, kvProcessedKey, snap)
	}
}

func cloneProcessedMap(src map[string]ProcessedMark) map[string]ProcessedMark {
	out := make(map[string]ProcessedMark, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func (p *Plugin) syncAll(ctx context.Context) (string, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	p.mu.RLock()
	cfg := p.cfg
	host := p.host
	existing := make(map[string]bool, len(p.processed)+len(p.history))
	for id := range p.processed {
		if id != "" {
			existing[id] = true
		}
	}
	for _, h := range p.history {
		if h.DoubanID != "" && isProcessedStatus(h.Status) {
			existing[h.DoubanID] = true
		}
	}
	p.mu.RUnlock()

	if host == nil {
		return "", fmt.Errorf("宿主客户端未初始化")
	}
	users, errs := parseUserBindings(cfg.Users)
	for _, w := range errs {
		pluginsdk.LogWarn(w)
	}
	if len(users) == 0 {
		return withWarnings("未配置豆瓣用户 ID，跳过同步", errs), nil
	}
	owners := newOwnerResolver(ctx, host, cfg.DefaultUsername, users)

	cutoff := time.Now().AddDate(0, 0, -cfg.Days)
	baseline, hasBaseline := parseBaselineTime(cfg.BaselineTime)

	// Preload all active subscribes and recent subscribe history for accurate cross-user dedup.
	allSubs, _ := host.ListSubscribes(ctx, "")
	subHist, _ := host.ListSubscribeHistory(ctx, 500)

	addedCount := 0
	scannedCount := 0
	skippedBaseline := 0

	for _, u := range users {
		uid := u.DoubanUID
		owner, ok := owners.resolve(u)
		if !ok {
			warn := fmt.Sprintf("豆瓣用户 %s 绑定的 Emby 用户 %q 不存在，本轮跳过", uid, u.EmbyUser)
			pluginsdk.LogWarn(warn)
			errs = append(errs, warn)
			continue
		}
		feedURL := fmt.Sprintf("https://www.douban.com/feed/people/%s/interests", uid)
		body, err := p.fetchRSS(ctx, host, feedURL)
		if err != nil {
			errs = append(errs, fmt.Sprintf("用户 %s RSS 拉取失败: %v", uid, err))
			continue
		}
		var doc rssDoc
		if err := xml.Unmarshal(body, &doc); err != nil {
			errs = append(errs, fmt.Sprintf("用户 %s RSS 解析失败: %v", uid, err))
			continue
		}
		for _, item := range doc.Channel.Items {
			if !strings.HasPrefix(strings.TrimSpace(item.Title), "想看") {
				continue
			}
			m := reDoubanSubject.FindStringSubmatch(item.Link)
			if len(m) < 2 {
				continue
			}
			doubanID := m[1]
			if existing[doubanID] {
				continue
			}
			rawTitle := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(item.Title), "想看"))
			if item.PubDate != "" {
				if pub, perr := parseRSSDate(item.PubDate); perr == nil {
					if hasBaseline && !pub.After(baseline) {
						existing[doubanID] = true
						skippedBaseline++
						p.markProcessedAndSave(ctx, doubanID, ProcessedMark{
							Title:  rawTitle,
							Status: "基准已跳过",
							Time:   time.Now().Format("2006-01-02 15:04:05"),
						})
						continue
					}
					if pub.Before(cutoff) {
						continue
					}
				}
			}

			scannedCount++
			cleanTitle, parsedSeason := parseTitleSeason(rawTitle)
			title := cleanTitle
			year := ""
			mediaType := "电影"
			if parsedSeason > 0 {
				mediaType = "电视剧"
			}
			poster := ""
			tmdbID := 0

			if dbMeta, derr := host.GetDoubanMetadata(ctx, doubanID, ""); derr == nil && dbMeta != nil && dbMeta.Title != "" && dbMeta.Error == "" {
				dbClean, dbSeason := parseTitleSeason(dbMeta.Title)
				if dbClean != "" {
					title = dbClean
				} else {
					title = dbMeta.Title
				}
				if parsedSeason == 0 && dbSeason > 0 {
					parsedSeason = dbSeason
				}
				year = dbMeta.Year
				if dbMeta.MediaType == "电视剧" || dbMeta.MediaType == "tv" || parsedSeason > 0 {
					mediaType = "电视剧"
				}
				poster = dbMeta.PosterPath
			}

			var seasonPtr *int
			if mediaType == "电视剧" {
				s := parsedSeason
				if s <= 0 {
					s = 1
				}
				seasonPtr = &s
			}

			// Match TMDB using clean title (without "第N季"). For Season > 1, fallback to year-less match
			// because Douban lists the season's air year while TMDB indexes by season-1 first_air_date.
			if tRes, terr := host.MatchTMDBMetadata(ctx, pluginsdk.TMDBMatchRequest{
				Name:      title,
				Year:      year,
				MediaType: mediaType,
				Season:    seasonPtr,
			}); terr == nil && tRes != nil && tRes.TMDBID > 0 {
				tmdbID = tRes.TMDBID
				if tRes.Title != "" {
					title = tRes.Title
				}
				if tRes.Year != "" {
					year = tRes.Year
				}
				if tRes.PosterPath != "" {
					poster = tRes.PosterPath
				}
			} else if seasonPtr != nil && *seasonPtr > 1 && year != "" {
				if tRes2, terr2 := host.MatchTMDBMetadata(ctx, pluginsdk.TMDBMatchRequest{
					Name:      title,
					MediaType: mediaType,
					Season:    seasonPtr,
				}); terr2 == nil && tRes2 != nil && tRes2.TMDBID > 0 {
					tmdbID = tRes2.TMDBID
					if tRes2.Title != "" {
						title = tRes2.Title
					}
					if tRes2.Year != "" {
						year = tRes2.Year
					}
					if tRes2.PosterPath != "" {
						poster = tRes2.PosterPath
					}
				}
			}

			var tmdbPtr *int
			if tmdbID > 0 {
				t := tmdbID
				tmdbPtr = &t
			}
			nowStr := time.Now().Format("2006-01-02 15:04:05")

			// 1. Check media library completeness
			if exResp, eerr := host.CheckMediaLibraryExists(ctx, pluginsdk.MediaLibraryExistsRequest{
				Type: mediaType, Title: title, Year: year, TMDBID: tmdbID, DoubanID: doubanID, Season: seasonPtr,
			}); eerr == nil && exResp != nil && exResp.Complete {
				existing[doubanID] = true
				p.markProcessedAndSave(ctx, doubanID, ProcessedMark{Title: title, Status: "媒体库已存在", Time: nowStr})
				p.record(ctx, HistoryItem{
					Time: nowStr, DoubanID: doubanID, Title: title, Year: year, Username: owner,
					Type: mediaType, TMDBID: tmdbID, Status: "媒体库已存在", Detail: exResp.Reason,
				})
				continue
			}

			// 2. Cross-user active subscribe & subscribe history dedup
			seasonNum := 0
			if seasonPtr != nil {
				seasonNum = *seasonPtr
			}
			if matched, reason := matchExistingSubscribe(allSubs, subHist, doubanID, mediaType, title, year, tmdbID, seasonNum); matched {
				existing[doubanID] = true
				p.markProcessedAndSave(ctx, doubanID, ProcessedMark{Title: title, Status: "订阅已存在", Time: nowStr})
				p.record(ctx, HistoryItem{
					Time: nowStr, DoubanID: doubanID, Title: title, Year: year, Username: owner,
					Type: mediaType, TMDBID: tmdbID, Status: "订阅已存在", Detail: reason,
				})
				continue
			}

			// 3. Host-level fallback check
			if hasSub, serr := host.UserHasSubscribe(ctx, pluginsdk.SubscribeExistsRequest{
				Username: "", Type: mediaType, TMDBID: tmdbPtr, DoubanID: doubanID, Season: seasonPtr,
			}); serr == nil && hasSub {
				existing[doubanID] = true
				p.markProcessedAndSave(ctx, doubanID, ProcessedMark{Title: title, Status: "订阅已存在", Time: nowStr})
				p.record(ctx, HistoryItem{
					Time: nowStr, DoubanID: doubanID, Title: title, Year: year, Username: owner,
					Type: mediaType, TMDBID: tmdbID, Status: "订阅已存在", Detail: "已在订阅列表",
				})
				continue
			}

			addResp, aerr := host.AddSubscribe(ctx, pluginsdk.AddSubscribeRequest{
				Title: title, Year: year, Type: mediaType, TMDBID: tmdbPtr, DoubanID: doubanID,
				Season: seasonPtr, Poster: poster, Username: owner, ExistOK: true, SkipIntercept: true,
			})
			if aerr != nil || addResp == nil || !addResp.Success {
				errMsg := ""
				if aerr != nil {
					errMsg = aerr.Error()
				} else if addResp != nil {
					errMsg = addResp.Message
				}
				p.record(ctx, HistoryItem{
					Time: nowStr, DoubanID: doubanID, Title: title, Year: year, Username: owner,
					Type: mediaType, TMDBID: tmdbID, Status: "建订失败", Detail: errMsg,
				})
				continue
			}

			// Core ExistOK returns SubscribeID == 0 when a duplicate subscription already exists.
			if addResp.SubscribeID <= 0 {
				existing[doubanID] = true
				detail := nonEmptyOr(addResp.Message, "核心查重已存在")
				p.markProcessedAndSave(ctx, doubanID, ProcessedMark{Title: title, Status: "订阅已存在", Time: nowStr})
				p.record(ctx, HistoryItem{
					Time: nowStr, DoubanID: doubanID, Title: title, Year: year, Username: owner,
					Type: mediaType, TMDBID: tmdbID, Status: "订阅已存在", Detail: detail,
				})
				continue
			}

			existing[doubanID] = true
			addedCount++
			allSubs = append(allSubs, pluginsdk.SubscribeItem{
				ID: addResp.SubscribeID, Name: title, Year: year, Type: mediaType,
				TMDBID: tmdbID, DoubanID: doubanID, Season: seasonPtr, Username: owner,
			})
			p.markProcessedAndSave(ctx, doubanID, ProcessedMark{Title: title, Status: "已添加订阅", Time: nowStr})
			p.record(ctx, HistoryItem{
				Time: nowStr, DoubanID: doubanID, Title: title, Year: year, Username: owner,
				Type: mediaType, TMDBID: tmdbID, Status: "已添加订阅", Detail: fmt.Sprintf("ID=%d", addResp.SubscribeID),
			})
			if cfg.Notify {
				doubanURL := ""
				if doubanID != "" {
					doubanURL = "https://movie.douban.com/subject/" + doubanID + "/"
				}
				tmdbURL := ""
				if tmdbID > 0 {
					kind := "movie"
					if mediaType == "电视剧" {
						kind = "tv"
					}
					tmdbURL = fmt.Sprintf("https://www.themoviedb.org/%s/%d", kind, tmdbID)
				}
				link := doubanURL
				if tmdbURL != "" {
					link = tmdbURL
				}
				kvLines := []string{
					fmt.Sprintf("🎬 媒体类型：%s", nonEmptyOr(mediaType, "未知")),
					fmt.Sprintf("📅 上映年份：%s", nonEmptyOr(year, "未知")),
					fmt.Sprintf("👤 归属用户：%s", owner),
				}
				if seasonPtr != nil && *seasonPtr > 0 {
					kvLines = append(kvLines, fmt.Sprintf("📺 订阅季数：第 %d 季", *seasonPtr))
				}
				if doubanID != "" {
					kvLines = append(kvLines, fmt.Sprintf("🫛 豆瓣条目：[%s](%s)", doubanID, doubanURL))
				}
				if tmdbID > 0 {
					kvLines = append(kvLines, fmt.Sprintf("🎞️ TMDB ID：[%d](%s)", tmdbID, tmdbURL))
				}
				kvLines = append(kvLines, fmt.Sprintf("🆔 订阅编号：#%d", addResp.SubscribeID))
				kvLines = append(kvLines, fmt.Sprintf("⏰ 同步时间：%s", nowStr))
				dispTitle := title
				if year != "" {
					dispTitle = fmt.Sprintf("%s (%s)", title, year)
				}
				_, _ = host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
					MType: "订阅",
					Title: fmt.Sprintf("📌 豆瓣想看自动订阅：%s", dispTitle),
					Text:  strings.Join(kvLines, "\n"),
					Image: poster,
					Link:  link,
				})
			}
		}
	}

	p.mu.Lock()
	p.lastRun = time.Now().Format("2006-01-02 15:04:05")
	p.mu.Unlock()

	msg := fmt.Sprintf("同步完成：检查 %d 条新想看，新增订阅 %d 条", scannedCount, addedCount)
	if skippedBaseline > 0 {
		msg += fmt.Sprintf("，基准时间前跳过 %d 条", skippedBaseline)
	}
	msg = withWarnings(msg, errs)
	pluginsdk.LogInfo(msg)
	return msg, nil
}

func (p *Plugin) record(ctx context.Context, item HistoryItem) {
	p.mu.Lock()
	p.history = append([]HistoryItem{item}, p.history...)
	if len(p.history) > maxHistory {
		p.history = p.history[:maxHistory]
	}
	cp := append([]HistoryItem(nil), p.history...)
	host := p.host
	p.mu.Unlock()
	if host != nil {
		_ = host.KVSet(ctx, kvHistoryKey, cp)
	}
}

func fetchDoubanRSS(ctx context.Context, host *pluginsdk.HostClient, feedURL string) ([]byte, error) {
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: func(dctx context.Context, network, addr string) (net.Conn, error) {
			d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
			if c, err := d.DialContext(dctx, "tcp4", addr); err == nil {
				return c, nil
			}
			return d.DialContext(dctx, network, addr)
		},
		TLSHandshakeTimeout: 10 * time.Second,
	}
	cli := &http.Client{Timeout: 20 * time.Second, Transport: tr}

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
		if err != nil {
			lastErr = err
			break
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
		req.Header.Set("Accept", "application/rss+xml, application/xml, text/xml;q=0.9, */*;q=0.8")
		req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
		resp, err := cli.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if rerr != nil {
			lastErr = rerr
			continue
		}
		if resp.StatusCode == http.StatusOK && len(raw) > 0 {
			return raw, nil
		}
		lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	if host != nil {
		if resp, err := host.FetchRSSFeed(ctx, pluginsdk.RSSFetchRequest{URL: feedURL, TimeoutSec: 25}); err == nil && resp != nil && len(resp.Body) > 0 {
			return []byte(resp.Body), nil
		}
	}
	return nil, lastErr
}

func parseRSSDate(s string) (time.Time, error) {
	layouts := []string{time.RFC1123Z, time.RFC1123, time.RFC822Z, time.RFC822, time.RFC3339}
	for _, l := range layouts {
		if t, err := time.Parse(l, strings.TrimSpace(s)); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("无法解析日期: %s", s)
}

func withWarnings(msg string, warnings []string) string {
	if len(warnings) == 0 {
		return msg
	}
	return msg + "；告警：" + strings.Join(warnings, "; ")
}

func nonEmptyOr(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

func main() {
	if err := pluginsdk.Serve(NewPlugin()); err != nil {
		fmt.Fprintf(os.Stderr, "DoubanSync 退出异常: %v\n", err)
		os.Exit(1)
	}
}
