package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// mockHost 是监听 Unix Socket 的假宿主，记录插件发来的写请求。
type mockHost struct {
	mu         sync.Mutex
	embyStatus int
	embyBody   string
	embyCalls  int
	existing   []pluginsdk.SubscribeItem
	added      []pluginsdk.AddSubscribeRequest
	notified   []pluginsdk.NotifyMessageRequest
	kv         map[string]json.RawMessage
}

func (h *mockHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch {
	case r.URL.Path == "/host/v1/mediaserver/emby/servers":
		h.embyCalls++
		w.WriteHeader(h.embyStatus)
		_, _ = w.Write([]byte(h.embyBody))
	case r.URL.Path == "/host/v1/subscribes":
		reply(map[string]any{"items": h.existing})
	case r.URL.Path == "/host/v1/subscribes/add":
		var req pluginsdk.AddSubscribeRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		h.added = append(h.added, req)
		reply(pluginsdk.AddSubscribeResponse{Success: true, SubscribeID: int64(100 + len(h.added))})
	case r.URL.Path == "/host/v1/notify/send":
		var req pluginsdk.NotifyMessageRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		h.notified = append(h.notified, req)
		reply(map[string]any{})
	case strings.HasPrefix(r.URL.Path, "/host/v1/kv/") && r.Method == http.MethodPut:
		var req struct {
			Value json.RawMessage `json:"value"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		h.kv[strings.TrimPrefix(r.URL.Path, "/host/v1/kv/")] = req.Value
		reply(map[string]any{})
	default:
		reply(map[string]any{})
	}
}

const embyAlice = `{"servers":[{"name":"main","users":[{"id":"1","name":"Alice"},{"id":"2","name":"bob"}]}]}`

// newTestPlugin 启动假宿主；feeds 为豆瓣 ID 到想看条目 ID 的映射。
func newTestPlugin(t *testing.T, users string, embyStatus int, embyBody string, feeds map[string][]string) (*Plugin, *mockHost) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "dbs-*") // macOS 的 Unix Socket 路径不能过长
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "h.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	h := &mockHost{embyStatus: embyStatus, embyBody: embyBody, kv: map[string]json.RawMessage{}}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	p := NewPlugin()
	p.host = pluginsdk.NewHostClient(sock, "test")
	p.cfg.Users = users
	p.fetchRSS = func(_ context.Context, _ *pluginsdk.HostClient, feedURL string) ([]byte, error) {
		uid := strings.TrimSuffix(strings.TrimPrefix(feedURL, "https://www.douban.com/feed/people/"), "/interests")
		ids, ok := feeds[uid]
		if !ok {
			return nil, fmt.Errorf("意外的 RSS 请求: %s", feedURL)
		}
		var sb strings.Builder
		sb.WriteString("<rss><channel>")
		for _, id := range ids {
			fmt.Fprintf(&sb, "<item><title>想看测试片%s</title><link>https://movie.douban.com/subject/%s/</link></item>", id, id)
		}
		sb.WriteString("</channel></rss>")
		return []byte(sb.String()), nil
	}
	return p, h
}

func (h *mockHost) owners() map[string]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[string]string{}
	for _, a := range h.added {
		out[a.DoubanID] = a.Username
	}
	return out
}

func mustSync(t *testing.T, p *Plugin) string {
	t.Helper()
	msg, err := p.syncAll(context.Background())
	if err != nil {
		t.Fatalf("syncAll: %v", err)
	}
	return msg
}

func TestParseUserBindings(t *testing.T) {
	cases := []struct {
		name, in string
		want     []userBinding
		warns    int
	}{
		{"空配置", "", nil, 0},
		{"老格式", "123456,custom_id", []userBinding{{"123456", ""}, {"custom_id", ""}}, 0},
		{"新格式", "123456:alice", []userBinding{{"123456", "alice"}}, 0},
		{"混用与全角标点", "123456：alice，234567", []userBinding{{"123456", "alice"}, {"234567", ""}}, 0},
		{"空白与换行", "  123456 :  alice smith \n\t234567 ", []userBinding{{"123456", "alice smith"}, {"234567", ""}}, 0},
		{"空项", ",, 123456:alice , ,", []userBinding{{"123456", "alice"}}, 0},
		{"用户名含冒号", "123456:a:b", []userBinding{{"123456", "a:b"}}, 0},
		{"重复以第一个为准", "123456:alice,123456:bob,123456", []userBinding{{"123456", "alice"}}, 2},
		{"缺少任一侧", "123456:,:alice,234567", []userBinding{{"234567", ""}}, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, warns := parseUserBindings(tc.in)
			if !reflect.DeepEqual(got, tc.want) || len(warns) != tc.warns {
				t.Errorf("parseUserBindings(%q) = %+v, 告警 %q；期望 %+v，告警 %d 条", tc.in, got, warns, tc.want, tc.warns)
			}
		})
	}
}

func TestResolvePrefersExactCase(t *testing.T) {
	r := ownerResolver{embyNames: []string{"Alice", "alice"}}
	if got, ok := r.resolve(userBinding{"1", "alice"}); !ok || got != "alice" {
		t.Errorf("got %q, %v", got, ok)
	}
}

func TestSyncUsesOwnerForEachAccount(t *testing.T) {
	p, h := newTestPlugin(t, "123456:aLiCe,234567", http.StatusOK, embyAlice,
		map[string][]string{"123456": {"9001"}, "234567": {"9002"}})
	p.applyConfigMap(map[string]any{"default_username": "家庭"})
	mustSync(t, p)

	want := map[string]string{"9001": "Alice", "9002": "家庭"}
	if got := h.owners(); !reflect.DeepEqual(got, want) {
		t.Fatalf("AddSubscribe Username = %v, want %v", got, want)
	}
	if h.embyCalls != 1 {
		t.Errorf("每轮应只读取一次 Emby 用户列表，实际 %d 次", h.embyCalls)
	}

	var saved []HistoryItem
	if err := json.Unmarshal(h.kv[kvHistoryKey], &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved) != 2 {
		t.Fatalf("历史条数 = %d", len(saved))
	}
	for _, item := range saved {
		if item.Username != want[item.DoubanID] {
			t.Errorf("历史 %s 归属 = %q, want %q", item.DoubanID, item.Username, want[item.DoubanID])
		}
	}
	for i, n := range h.notified {
		if owner := h.added[i].Username; !strings.Contains(n.Text, "归属用户："+owner) {
			t.Errorf("通知未显示归属用户 %q: %s", owner, n.Text)
		}
	}
	if len(h.notified) != 2 {
		t.Errorf("通知条数 = %d", len(h.notified))
	}
	if row := p.buildPanelState().History[0]; row["username"] != "家庭" {
		t.Errorf("面板历史归属 = %v", row["username"])
	}
}

func TestSyncLegacyConfigKeepsDefaultOwnerWithoutEmby(t *testing.T) {
	p, h := newTestPlugin(t, "234567", http.StatusOK, embyAlice, map[string][]string{"234567": {"9002"}})
	mustSync(t, p)
	if got := h.owners(); got["9002"] != "豆瓣想看" {
		t.Errorf("归属 = %v", got)
	}
	if h.embyCalls != 0 {
		t.Errorf("老格式不应访问 Emby，实际 %d 次", h.embyCalls)
	}
}

func TestSyncTrustsConfiguredNameWhenEmbyUnavailable(t *testing.T) {
	for name, emby := range map[string]struct {
		status int
		body   string
	}{
		"调用失败":  {http.StatusBadGateway, `{"message":"emby down"}`},
		"无服务器":  {http.StatusOK, `{"servers":[]}`},
		"用户列表空": {http.StatusOK, `{"servers":[{"name":"main","users":[]}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			p, h := newTestPlugin(t, "123456:alice", emby.status, emby.body, map[string][]string{"123456": {"9001"}})
			mustSync(t, p)
			if got := h.owners(); got["9001"] != "alice" {
				t.Errorf("归属 = %v", got)
			}
		})
	}
}

// 宿主在某台 Emby 查询失败时仍返回该服务器，但用户列表为空。
func TestSyncTrustsConfiguredNameWhenOneServerFailed(t *testing.T) {
	const healthy = `{"name":"main","users":[{"name":"Alice"}]}`
	const failed = `{"name":"backup","users":[]}`
	for name, servers := range map[string]string{
		"故障服务器在后": healthy + "," + failed,
		"故障服务器在前": failed + "," + healthy,
	} {
		t.Run(name, func(t *testing.T) {
			p, h := newTestPlugin(t, "123456:alice,234567:dave", http.StatusOK, `{"servers":[`+servers+`]}`,
				map[string][]string{"123456": {"9001"}, "234567": {"9002"}})
			mustSync(t, p)
			// 名单中能找到的仍用规范用户名，找不到的取自配置而不是跳过。
			if got, want := h.owners(), (map[string]string{"9001": "Alice", "9002": "dave"}); !reflect.DeepEqual(got, want) {
				t.Errorf("归属 = %v, want %v", got, want)
			}
		})
	}
}

func TestSyncSkipsUnknownUserWhenAllServersHealthy(t *testing.T) {
	p, h := newTestPlugin(t, "123456:dave", http.StatusOK,
		`{"servers":[{"name":"main","users":[{"name":"Alice"}]},{"name":"backup","users":[{"name":"bob"}]}]}`,
		map[string][]string{"123456": {"9001"}})
	mustSync(t, p)
	if len(h.owners()) != 0 || len(p.processed) != 0 {
		t.Errorf("名单完整且无此用户时应跳过: added=%v processed=%v", h.added, p.processed)
	}
}

func TestSyncSkipsAccountWithUnknownEmbyUser(t *testing.T) {
	p, h := newTestPlugin(t, "123456:nobody,234567:bob", http.StatusOK, embyAlice,
		map[string][]string{"123456": {"9001"}, "234567": {"9002"}})
	msg := mustSync(t, p)

	if got := h.owners(); !reflect.DeepEqual(got, map[string]string{"9002": "bob"}) {
		t.Fatalf("只应为 bob 建订阅，实际 %v", got)
	}
	if !strings.Contains(msg, "123456") || !strings.Contains(msg, "nobody") {
		t.Errorf("结果消息缺少告警: %s", msg)
	}
	if _, ok := p.processed["9001"]; ok {
		t.Error("被跳过的条目不得写入 processed_ids")
	}
	for _, item := range p.history {
		if item.DoubanID == "9001" {
			t.Errorf("被跳过的条目不得写入历史: %+v", item)
		}
	}

	// Emby 中补建该用户后，下一轮应正常处理。
	h.mu.Lock()
	h.embyBody = `{"servers":[{"users":[{"name":"Nobody"},{"name":"bob"}]}]}`
	h.mu.Unlock()
	mustSync(t, p)
	if got := h.owners(); got["9001"] != "Nobody" {
		t.Errorf("补建用户后归属 = %v", got)
	}
}

func TestSyncCrossUserDedupUnchanged(t *testing.T) {
	p, h := newTestPlugin(t, "123456:alice,234567:bob", http.StatusOK, embyAlice,
		map[string][]string{"123456": {"9001", "9003"}, "234567": {"9001"}})
	h.existing = []pluginsdk.SubscribeItem{{ID: 7, Name: "x", Type: "电影", DoubanID: "9003", Username: "carol"}}
	mustSync(t, p)
	if got := h.owners(); !reflect.DeepEqual(got, map[string]string{"9001": "Alice"}) || len(h.added) != 1 {
		t.Errorf("跨用户查重结果 = %v（共 %d 次）", got, len(h.added))
	}
}

func TestMarkExistingUsesSameParser(t *testing.T) {
	p, h := newTestPlugin(t, "123456:alice,234567", http.StatusOK, embyAlice,
		map[string][]string{"123456": {"9001"}, "234567": {"9002"}})
	msg, err := p.markExistingAsProcessed(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(msg, "告警") || len(p.processed) != 2 || len(h.added) != 0 {
		t.Errorf("msg=%s processed=%v added=%v", msg, p.processed, h.added)
	}
}

func TestDefaultUsernameConfig(t *testing.T) {
	p := NewPlugin()
	p.applyConfigMap(map[string]any{"users": "123456"}) // 旧配置没有该字段
	if p.cfg.DefaultUsername != "豆瓣想看" {
		t.Errorf("默认值 = %q", p.cfg.DefaultUsername)
	}
	p.applyConfigMap(map[string]any{"default_username": " 家庭 "})
	if got := p.configMapLocked()["default_username"]; got != "家庭" {
		t.Errorf("保存值 = %v", got)
	}
	p.applyConfigMap(map[string]any{"default_username": "  "})
	if p.cfg.DefaultUsername != "豆瓣想看" {
		t.Errorf("清空后 = %q", p.cfg.DefaultUsername)
	}
	found := false
	for _, f := range p.buildPanelState().Fields {
		found = found || f.Key == "default_username"
	}
	if !found {
		t.Error("UI schema 缺少 default_username 输入项")
	}
}

func TestHistoryUsernameCompatibility(t *testing.T) {
	var item HistoryItem
	if err := json.Unmarshal([]byte(`{"douban_id":"1","title":"t","username":"alice"}`), &item); err != nil || item.Username != "alice" {
		t.Errorf("item=%+v err=%v", item, err)
	}
	raw, err := json.Marshal(HistoryItem{DoubanID: "1"})
	if err != nil || strings.Contains(string(raw), "username") {
		t.Errorf("空归属不应序列化: %s, %v", raw, err)
	}
}

func TestVersionMatchesManifest(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != "DoubanSync" || m.StorageNamespace != "DoubanSync" {
		t.Errorf("ID/命名空间不得改变: %s / %s", m.ID, m.StorageNamespace)
	}
	t.Setenv(pluginsdk.EnvPluginDir, "")
	t.Chdir(t.TempDir()) // 磁盘上没有 manifest 时走内置副本
	p := NewPlugin()
	if got := p.Manifest().Version; got != m.Version {
		t.Errorf("Manifest().Version = %q, manifest = %q", got, m.Version)
	}
	if got := p.buildPanelState().Version; got != m.Version {
		t.Errorf("面板版本 = %q, manifest = %q", got, m.Version)
	}
	if src := embeddedManifest(); !reflect.DeepEqual(src, *m) {
		t.Errorf("内置 manifest 与磁盘不一致")
	}
}
