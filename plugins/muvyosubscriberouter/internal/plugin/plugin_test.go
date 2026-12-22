package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"

	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/config"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/mvclient"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/pipeline"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/sdk"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/subgate"
)

type mockHostServer struct {
	socketPath string
	token      string
	ln         net.Listener
	srv        *http.Server

	mu                 sync.Mutex
	kv                 map[string]any
	cfg                map[string]any
	rawSubs            []map[string]any
	failListSubscribes bool
	failStateIDs       map[int]bool
	failRemoveIDs      map[int]bool
	stateUpdates       []sdk.UpdateSubscribeStateRequest
	historyAdded       []sdk.AddSubscribeRequest
	removedIDs         []int
	refreshRequests    []sdk.MediaServerRefreshRequest
	noticesSent        []sdk.NotifySendRequest
}

func startMockHostUDS(t *testing.T, dir, token string) *mockHostServer {
	t.Helper()
	sock := filepath.Join(dir, "host.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen host uds: %v", err)
	}
	mh := &mockHostServer{
		socketPath:    sock,
		token:         token,
		ln:            ln,
		kv:            make(map[string]any),
		cfg:           make(map[string]any),
		failStateIDs:  make(map[int]bool),
		failRemoveIDs: make(map[int]bool),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/host/v1/kv/", func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Path[len("/host/v1/kv/"):]
		mh.mu.Lock()
		defer mh.mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			val, ok := mh.kv[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"value": val})
		case http.MethodPut:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mh.kv[key] = body["value"]
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case http.MethodDelete:
			delete(mh.kv, key)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		}
	})
	mux.HandleFunc("/host/v1/config", func(w http.ResponseWriter, r *http.Request) {
		mh.mu.Lock()
		defer mh.mu.Unlock()
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(mh.cfg)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mh.cfg = body
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})
	mux.HandleFunc("/host/v1/subscribes", func(w http.ResponseWriter, _ *http.Request) {
		mh.mu.Lock()
		defer mh.mu.Unlock()
		if mh.failListSubscribes {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"host_list_failed"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": mh.rawSubs})
	})
	mux.HandleFunc("/host/v1/subscribes/state", func(w http.ResponseWriter, r *http.Request) {
		var req sdk.UpdateSubscribeStateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mh.mu.Lock()
		mh.stateUpdates = append(mh.stateUpdates, req)
		var updated, failed []int
		for _, id := range req.IDs {
			if mh.failStateIDs[id] {
				failed = append(failed, id)
				continue
			}
			updated = append(updated, id)
			for i := range mh.rawSubs {
				if sid, ok := toInt(mh.rawSubs[i]["id"]); ok && sid == id {
					mh.rawSubs[i]["state"] = req.State
				}
			}
		}
		mh.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success":     len(failed) == 0,
			"updated_ids": updated,
			"failed_ids":  failed,
		})
	})
	mux.HandleFunc("/host/v1/subscribes/history", func(w http.ResponseWriter, r *http.Request) {
		var req sdk.AddSubscribeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(sdk.APIResponse{Success: false, Message: "invalid_json"})
			return
		}
		// Strictly enforce official AddSubscribeRequest contract: title must be non-empty
		if strings.TrimSpace(req.Title) == "" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(sdk.APIResponse{Success: false, Message: "title_required"})
			return
		}
		mh.mu.Lock()
		mh.historyAdded = append(mh.historyAdded, req)
		mh.mu.Unlock()
		_ = json.NewEncoder(w).Encode(sdk.APIResponse{Success: true})
	})
	mux.HandleFunc("/host/v1/subscribes/remove", func(w http.ResponseWriter, r *http.Request) {
		var req sdk.RemoveSubscribesRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mh.mu.Lock()
		var deleted, failed []int
		for _, id := range req.IDs {
			if mh.failRemoveIDs[id] {
				failed = append(failed, id)
				continue
			}
			deleted = append(deleted, id)
			mh.removedIDs = append(mh.removedIDs, id)
		}
		mh.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success":     len(failed) == 0,
			"deleted_ids": deleted,
			"failed_ids":  failed,
		})
	})
	mux.HandleFunc("/host/v1/mediaserver/refresh", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var rawMap map[string]any
		_ = json.Unmarshal(raw, &rawMap)
		// Reject legacy paths array format strictly
		if _, hasLegacyPaths := rawMap["paths"]; hasLegacyPaths {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(sdk.MediaServerRefreshResponse{Success: false, Message: "legacy_paths_not_supported"})
			return
		}
		var req sdk.MediaServerRefreshRequest
		_ = json.Unmarshal(raw, &req)
		if req.Mode != "by_path" || strings.TrimSpace(req.Path) == "" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(sdk.MediaServerRefreshResponse{Success: false, Message: "mode_by_path_and_path_required"})
			return
		}
		mh.mu.Lock()
		mh.refreshRequests = append(mh.refreshRequests, req)
		mh.mu.Unlock()
		_ = json.NewEncoder(w).Encode(sdk.MediaServerRefreshResponse{Success: true})
	})
	mux.HandleFunc("/host/v1/notify/send", func(w http.ResponseWriter, r *http.Request) {
		var req sdk.NotifySendRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mh.mu.Lock()
		mh.noticesSent = append(mh.noticesSent, req)
		mh.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})

	mh.srv = &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if token != "" && r.Header.Get(sdk.HeaderPluginToken) != token {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			mux.ServeHTTP(w, r)
		}),
	}
	go func() { _ = mh.srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = mh.srv.Close()
		_ = os.Remove(sock)
	})
	return mh
}

func udsHTTPClient(sock string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", sock)
			},
		},
		Timeout: 5 * time.Second,
	}
}

func newMockMVAndTMDBServers(t *testing.T) (*httptest.Server, *httptest.Server) {
	t.Helper()
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{
			"id": 1396, "name": "绝命毒师", "original_name": "Breaking Bad",
			"status": "Ended", "first_air_date": "2008-01-20", "last_air_date": "2013-09-29",
			"number_of_seasons": 5, "seasons": [{"season_number": 1, "episode_count": 2, "air_date": "2008-01-20"}]
		}`))
	}))
	t.Cleanup(tmdbSrv.Close)

	mvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/system/health":
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/api/v1/resource-search/search":
			_, _ = w.Write([]byte(`{"success":true,"data":{"items":[{"title":"绝命毒师 S01 2160p","drive_type":"115","share_url":"https://115.com/s/sw123456","share_code":"ab12"}]}}`))
		case "/api/v1/share-transfer/parse":
			_, _ = w.Write([]byte(`{"success":true,"data":{"share_code":"sw123456"}}`))
		case "/api/v1/share-transfer/browse":
			_, _ = w.Write([]byte(`{"success":true,"data":{"items":[{"name":"Breaking.Bad.S01E01.mkv","fid":"f1","size":1000},{"name":"Breaking.Bad.S01E02.mkv","fid":"f2","size":1000}]}}`))
		case "/api/v1/files/115/browse":
			_, _ = w.Write([]byte(`{"success":true,"data":{"items":[]}}`))
		case "/api/v1/files/115/folder":
			_, _ = w.Write([]byte(`{"success":true,"data":{"cid":"cid_staging_1"}}`))
		case "/api/v1/share-transfer/receive":
			_, _ = w.Write([]byte(`{"success":true,"data":{"received":2}}`))
		case "/api/v1/files/cloud/browse":
			_, _ = w.Write([]byte(`{"success":true,"data":{"items":[{"name":"Breaking.Bad.S01E01.mkv","fid":"sf1","pc":"pc1"},{"name":"Breaking.Bad.S01E02.mkv","fid":"sf2","pc":"pc2"}]}}`))
		case "/api/v1/organize/transfer":
			_, _ = w.Write([]byte(`{"success":true,"data":{"success":2,"failed":0,"skipped":0,"items":[{"status":"moved","new_path":"/已整理/series/绝命毒师/Season 1/S01E01.mkv","strm_path":"/strm/series/绝命毒师/Season 1/S01E01.strm"}]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(mvSrv.Close)
	return mvSrv, tmdbSrv
}

func TestUDSServerProtocolAuthAndE2ERouting(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "mp-uds-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })
	const token = "tok_test_uds_12345"

	mockHost := startMockHostUDS(t, tmpDir, token)
	mockHost.rawSubs = []map[string]any{
		{
			"id": 42, "name": "绝命毒师", "year": "2008", "type": "电视剧",
			"tmdbid": 1396, "season": 1, "state": "N", "username": "admin",
			"version_rules": "",
		},
	}

	mvSrv, tmdbSrv := newMockMVAndTMDBServers(t)

	pluginSock := filepath.Join(tmpDir, "plugin.sock")
	env := sdk.Env{
		PluginID:     PluginID,
		PluginSocket: pluginSock,
		HostSocket:   mockHost.socketPath,
		HostToken:    token,
		ParentWatch:  "stdin",
	}

	hostClient := sdk.NewHostClient(env.HostSocket, env.HostToken)
	p := New(env, hostClient)
	p.SetTestHooks(nil, func(_ context.Context, _, _ string, _ time.Duration) subgate.ProbeOutput {
		return subgate.ProbeOutput{OK: true, SubtitleStreams: []subgate.Stream{{Language: "chi"}}}
	}, func(time.Duration) {})

	pr, pw := io.Pipe()
	srv := sdk.NewServer(env, p)
	srv.SetStdin(pr)

	runDone := make(chan error, 1)
	go func() {
		runDone <- srv.Run(context.Background())
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(pluginSock); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	st, err := os.Stat(pluginSock)
	if err != nil {
		t.Fatalf("stat plugin socket: %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("plugin socket perm = %o, want 0600", perm)
	}

	cli := udsHTTPClient(pluginSock)

	// 1. Missing token -> 401
	resp, err := cli.Get("http://plugin/_internal/health")
	if err != nil {
		t.Fatalf("health request error: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	// 2. Valid token -> 200
	req, _ := http.NewRequest(http.MethodGet, "http://plugin/_internal/health", nil)
	req.Header.Set(sdk.HeaderPluginToken, token)
	resp, err = cli.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("health with token failed: err=%v resp=%v", err, resp)
	}
	_ = resp.Body.Close()

	// 3. Init plugin with config
	initBody, _ := json.Marshal(map[string]any{
		"plugin_id": PluginID,
		"config": map[string]any{
			"enabled":           true,
			"mv_base_url":       mvSrv.URL,
			"mv_api_key":        "mv_secret_val",
			"tmdb_api_key":      "tmdb_secret_val",
			"tmdb_api_domain":   tmdbSrv.URL,
			"emby_strm_root":    "/emby-strm",
			"poll_interval_sec": 60,
			"on_success_action": "complete",
		},
	})
	req, _ = http.NewRequest(http.MethodPost, "http://plugin/_internal/init", bytes.NewReader(initBody))
	req.Header.Set(sdk.HeaderPluginToken, token)
	resp, err = cli.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("init failed: err=%v resp=%v", err, resp)
	}
	_ = resp.Body.Close()

	// 4. GET /_proxy/config masks secrets
	req, _ = http.NewRequest(http.MethodGet, "http://plugin/_proxy/config", nil)
	req.Header.Set(sdk.HeaderMPPluginToken, token)
	resp, err = cli.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("get config failed: err=%v resp=%v", err, resp)
	}
	rawCfg, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if bytes.Contains(rawCfg, []byte("mv_secret_val")) || bytes.Contains(rawCfg, []byte("tmdb_secret_val")) {
		t.Fatalf("GET /_proxy/config leaked raw secrets: %s", string(rawCfg))
	}

	// 5. POST /_proxy/scan-now triggers E2E routing with official AddSubscribeRequest.title and MediaServerRefresh mode=by_path
	req, _ = http.NewRequest(http.MethodPost, "http://plugin/_proxy/scan-now", nil)
	req.Header.Set(sdk.HeaderPluginToken, token)
	resp, err = cli.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("scan-now failed: err=%v resp=%v", err, resp)
	}
	_ = resp.Body.Close()

	waitDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(waitDeadline) {
		mockHost.mu.Lock()
		done := len(mockHost.removedIDs) > 0
		mockHost.mu.Unlock()
		if done {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	mockHost.mu.Lock()
	if len(mockHost.stateUpdates) == 0 || mockHost.stateUpdates[0].State != "S" {
		t.Errorf("expected subscription #42 to be paused to S first, got: %+v", mockHost.stateUpdates)
	}
	if len(mockHost.historyAdded) != 1 || mockHost.historyAdded[0].Title != "绝命毒师" {
		t.Errorf("expected AddSubscribeRequest with Title=绝命毒师, got: %+v", mockHost.historyAdded)
	}
	if len(mockHost.removedIDs) != 1 || mockHost.removedIDs[0] != 42 {
		t.Errorf("expected remove for #42, got: %v", mockHost.removedIDs)
	}
	if len(mockHost.refreshRequests) == 0 || mockHost.refreshRequests[0].Mode != "by_path" {
		t.Errorf("expected MediaServerRefresh mode=by_path, got: %+v", mockHost.refreshRequests)
	}
	mockHost.mu.Unlock()

	// Duplicate scan must NOT re-process seen subscribe
	mockHost.mu.Lock()
	mockHost.rawSubs[0]["state"] = "N"
	mockHost.mu.Unlock()
	scanRes := p.ScanOnce(context.Background())
	if scanRes["dispatched"] != 0 {
		t.Fatalf("expected 0 dispatched on duplicate scan, got %+v", scanRes)
	}

	// 6. MP_PARENT_WATCH=stdin EOF exits gracefully within <=1s
	eofStart := time.Now()
	_ = pw.Close()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("server exited with error on stdin EOF: %v", err)
		}
		if elapsed := time.Since(eofStart); elapsed > time.Second {
			t.Fatalf("stdin EOF shutdown took %v, expected <=1s", elapsed)
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatalf("server did not exit within 1s after stdin EOF")
	}
}

type blockingSearchMVClient struct {
	started chan struct{}
	release chan struct{}
}

func (b *blockingSearchMVClient) APIKey() string { return "" }
func (b *blockingSearchMVClient) SearchResources(ctx context.Context, _ string, _, _ []string) (mvclient.SearchResult, error) {
	select {
	case b.started <- struct{}{}:
	default:
	}
	select {
	case <-b.release:
	case <-ctx.Done():
		return mvclient.SearchResult{}, ctx.Err()
	}
	return mvclient.SearchResult{OK: true, Status: 200, Items: nil}, nil
}
func (b *blockingSearchMVClient) ParseShare(_ context.Context, _, _ string) (mvclient.ParseShareResult, error) {
	return mvclient.ParseShareResult{}, nil
}
func (b *blockingSearchMVClient) BrowseShare(_ context.Context, _, _, _ string, _ int) (mvclient.BrowseResult, error) {
	return mvclient.BrowseResult{}, nil
}
func (b *blockingSearchMVClient) Ensure115Folder(_ context.Context, _ string, _ func() bool) (mvclient.EnsureFolderResult, error) {
	return mvclient.EnsureFolderResult{}, nil
}
func (b *blockingSearchMVClient) ReceiveShare(_ context.Context, _ string, _ []string, _, _ string) (mvclient.ReceiveShareResult, error) {
	return mvclient.ReceiveShareResult{}, nil
}
func (b *blockingSearchMVClient) BrowseCloudFolder(_ context.Context, _, _ string, _ int) (mvclient.BrowseResult, error) {
	return mvclient.BrowseResult{}, nil
}
func (b *blockingSearchMVClient) OrganizeTransfer(_ context.Context, _ mvclient.OrganizeRequest) (mvclient.OrganizeResult, error) {
	return mvclient.OrganizeResult{}, nil
}
func (b *blockingSearchMVClient) GenerateStrm(_ context.Context, _ mvclient.GenerateStrmRequest) (mvclient.GenerateStrmResult, error) {
	return mvclient.GenerateStrmResult{}, nil
}
func (b *blockingSearchMVClient) BuildRedirectProbeURL(_, _ string) string { return "" }

func TestSlotFullDoesNotPauseAndStopRestoresInFlight(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "mp-slot-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	mockHost := startMockHostUDS(t, tmpDir, "tok_slot")
	mockHost.rawSubs = []map[string]any{
		{"id": 101, "name": "剧集A", "type": "电视剧", "tmdbid": 1396, "season": 1, "state": "N", "version_rules": ""},
		{"id": 102, "name": "剧集B", "type": "电视剧", "tmdbid": 1396, "season": 1, "state": "N", "version_rules": ""},
	}
	_, tmdbSrv := newMockMVAndTMDBServers(t)

	hostClient := sdk.NewHostClient(mockHost.socketPath, "tok_slot")
	p := New(sdk.Env{PluginID: PluginID}, hostClient)
	p.SetWorkerCapacityForTest(1)

	blocker := &blockingSearchMVClient{started: make(chan struct{}, 1), release: make(chan struct{})}
	p.SetTestHooks(func(_ config.Config) (pipeline.MuvyoClient, error) { return blocker, nil }, nil, func(time.Duration) {})

	cfg := config.Default()
	cfg.Enabled = true
	cfg.MVBaseURL = "http://mock-mv"
	cfg.TMDBAPIKey = "tmdb_k"
	cfg.TMDBAPIDomain = tmdbSrv.URL
	p.applyConfig(cfg)

	scanRes := p.ScanOnce(context.Background())
	if scanRes["dispatched"] != 1 || scanRes["deferred_slots"] != 1 {
		t.Fatalf("expected dispatched=1 deferred_slots=1, got %+v", scanRes)
	}

	// Verify #102 was NOT prematurely paused to 'S'
	mockHost.mu.Lock()
	state102 := mockHost.rawSubs[1]["state"]
	mockHost.mu.Unlock()
	if state102 != "N" {
		t.Fatalf("subscription #102 must remain N when worker slots are full, got %v", state102)
	}

	// Wait until worker #101 starts MV3 search, then call HandleStop and ensure #101 is restored to 'R'
	<-blocker.started
	stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := p.HandleStop(stopCtx); err != nil {
		t.Fatalf("HandleStop error: %v", err)
	}

	mockHost.mu.Lock()
	state101 := mockHost.rawSubs[0]["state"]
	mockHost.mu.Unlock()
	if state101 != "R" {
		t.Fatalf("subscription #101 must be restored to R on stop before receive, got %v", state101)
	}
}

func TestRestartRecoversOrphanedInFlightPaused(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "mp-rec-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	mockHost := startMockHostUDS(t, tmpDir, "tok_rec")
	mockHost.rawSubs = []map[string]any{
		{"id": 201, "name": "孤儿暂停剧", "type": "电视剧", "tmdbid": 1396, "season": 1, "state": "S"},
		{"id": 202, "name": "人工复核剧", "type": "电视剧", "tmdbid": 1396, "season": 1, "state": "S"},
	}
	// Pre-populate KV as if previous process crashed before receive
	mockHost.kv[kvKeyInFlightPaused] = map[string]any{
		"201": map[string]any{"subscribe_id": 201, "tmdb_id": 1396, "stage": "paused", "paused_at": nowISO()},
		"202": map[string]any{"subscribe_id": 202, "tmdb_id": 1396, "stage": "paused", "paused_at": nowISO()},
	}
	mockHost.kv[kvKeyManualReviews] = []map[string]any{
		{"subscribe_id": 202, "status": "manual_review_staging"},
	}

	hostClient := sdk.NewHostClient(mockHost.socketPath, "tok_rec")
	p := New(sdk.Env{PluginID: PluginID}, hostClient)
	p.loadKVState(context.Background())
	p.mu.Lock()
	p.recoveryPending = true
	p.mu.Unlock()

	cfg := config.Default()
	cfg.Enabled = true
	cfg.MVBaseURL = "http://mock-mv"
	p.applyConfig(cfg)
	t.Cleanup(func() { _ = p.HandleStop(context.Background()) })

	res := p.ScanOnce(context.Background())
	if res["recovered"] != 1 {
		t.Fatalf("expected recovered=1, got %+v", res)
	}

	mockHost.mu.Lock()
	st201 := mockHost.rawSubs[0]["state"]
	st202 := mockHost.rawSubs[1]["state"]
	mockHost.mu.Unlock()
	if st201 != "R" {
		t.Fatalf("orphaned paused #201 should be restored to R, got %v", st201)
	}
	if st202 != "S" {
		t.Fatalf("manual_review #202 must stay S, got %v", st202)
	}
}

func TestHostStateFailureBlocksPipelineDispatch(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "mp-fail-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	mockHost := startMockHostUDS(t, tmpDir, "tok_fail")
	mockHost.rawSubs = []map[string]any{
		{"id": 301, "name": "绝命毒师", "type": "电视剧", "tmdbid": 1396, "season": 1, "state": "N", "version_rules": ""},
	}
	mockHost.failStateIDs[301] = true
	mvSrv, tmdbSrv := newMockMVAndTMDBServers(t)

	hostClient := sdk.NewHostClient(mockHost.socketPath, "tok_fail")
	p := New(sdk.Env{PluginID: PluginID}, hostClient)
	cfg := config.Default()
	cfg.Enabled = true
	cfg.MVBaseURL = mvSrv.URL
	cfg.TMDBAPIKey = "k"
	cfg.TMDBAPIDomain = tmdbSrv.URL
	p.applyConfig(cfg)
	t.Cleanup(func() { _ = p.HandleStop(context.Background()) })

	res := p.ScanOnce(context.Background())
	if res["dispatched"] != 0 {
		t.Fatalf("pipeline must NOT dispatch when host UpdateSubscribeState returns failed_ids, got %+v", res)
	}
}

func TestUIPanelHTMLBridgeContractAndManifestEntry(t *testing.T) {
	manifestPath := filepath.Join("..", "..", "manifest.yaml")
	manifestRaw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read manifest.yaml: %v", err)
	}
	manifestStr := string(manifestRaw)
	if !strings.Contains(manifestStr, "iframe_entry: ui/panel.html") {
		t.Errorf("manifest.yaml must declare iframe_entry: ui/panel.html (avoid ui/index.html 301 redirect in host <= v1.0.10)")
	}
	if strings.Contains(manifestStr, "index.html") {
		t.Errorf("manifest.yaml must not reference index.html")
	}

	uiPath := filepath.Join("..", "..", "ui", "panel.html")
	raw, err := os.ReadFile(uiPath)
	if err != nil {
		t.Fatalf("read ui/panel.html: %v", err)
	}
	html := string(raw)

	mustContain := []string{
		"const CHANNEL = 'mp-plugin-bridge'",
		"channel: CHANNEL",
		"method: 'fetch'",
		"msg.type === 'response'",
		"msg.data",
		"ev.source !== window.parent",
		"type: 'ready'",
		"type: 'resize'",
		"allow_unverified_version_rules",
	}
	for _, needle := range mustContain {
		if !strings.Contains(html, needle) {
			t.Errorf("ui/panel.html missing required bridge contract token: %q", needle)
		}
	}

	mustNotContain := []string{
		"action: 'proxy'",
		"<script src=\"http",
		"<link rel=\"stylesheet\" href=\"http",
		"localStorage",
	}
	for _, bad := range mustNotContain {
		if strings.Contains(html, bad) {
			t.Errorf("ui/panel.html must not contain %q", bad)
		}
	}
}

// 面板入口同时写在 HandleUISchema、manifest.yaml 和磁盘文件三处，任何一处改名而其余未跟上都会导致面板打不开。
func TestUISchemaIframeMatchesManifestAndDisk(t *testing.T) {
	pluginRoot := filepath.Join("..", "..")
	m, err := pluginsdk.LoadManifestFile(filepath.Join(pluginRoot, "manifest.yaml"))
	if err != nil {
		t.Fatalf("load manifest.yaml: %v", err)
	}
	if m.ID != PluginID || m.Version != PluginVersion {
		t.Errorf("manifest %s@%s != code %s@%s", m.ID, m.Version, PluginID, PluginVersion)
	}

	w := httptest.NewRecorder()
	New(sdk.Env{PluginID: PluginID}, nil).HandleUISchema(w, httptest.NewRequest(http.MethodGet, "/ui-schema", nil))
	var schema struct {
		UIMode string `json:"ui_mode"`
		Iframe string `json:"iframe"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &schema); err != nil {
		t.Fatalf("decode ui schema: %v", err)
	}
	if schema.Iframe == "" || schema.Iframe != m.UI.IframeEntry {
		t.Errorf("HandleUISchema iframe %q != manifest ui.iframe_entry %q", schema.Iframe, m.UI.IframeEntry)
	}
	if schema.UIMode != m.UI.Mode {
		t.Errorf("HandleUISchema ui_mode %q != manifest ui.mode %q", schema.UIMode, m.UI.Mode)
	}
	info, err := os.Lstat(filepath.Join(pluginRoot, filepath.FromSlash(schema.Iframe)))
	if err != nil {
		t.Fatalf("iframe entry not on disk: %v", err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		t.Errorf("iframe entry must be a non-empty regular file, got mode=%v size=%d", info.Mode(), info.Size())
	}
}

func TestConfigProxyMaskAndOverlayPreservesAdvancedFields(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "mp-cfg-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	mockHost := startMockHostUDS(t, tmpDir, "tok_cfg")
	hostClient := sdk.NewHostClient(mockHost.socketPath, "tok_cfg")
	p := New(sdk.Env{PluginID: PluginID}, hostClient)
	t.Cleanup(func() { _ = p.HandleStop(context.Background()) })

	initCfg := config.Default()
	initCfg.MVAPIKey = "mv_key_orig"
	initCfg.TMDBAPIKey = "tmdb_key_orig"
	initCfg.TMDBProxyURL = "http://alice:proxy_secret_77@192.0.2.10:8888"
	initCfg.FFprobeBinary = "/custom/bin/ffprobe"
	initCfg.FFprobeTimeout = 90
	initCfg.FFprobeConcurrency = 4
	p.applyConfig(initCfg)

	// GET /config masks proxy credentials and API keys
	wGet := httptest.NewRecorder()
	p.HandleProxy(wGet, httptest.NewRequest(http.MethodGet, "/_proxy/config", nil), "/config")
	if wGet.Code != http.StatusOK {
		t.Fatalf("GET /config status = %d", wGet.Code)
	}
	if strings.Contains(wGet.Body.String(), "proxy_secret_77") {
		t.Fatalf("GET /config leaked proxy password: %s", wGet.Body.String())
	}
	if !strings.Contains(wGet.Body.String(), "http://***:***@192.0.2.10:8888") {
		t.Fatalf("GET /config expected masked proxy url, got: %s", wGet.Body.String())
	}

	// PUT /config with masked proxy URL and omitting ffprobe_* fields preserves both credentials and advanced fields
	putBody := []byte(`{
		"enabled": false,
		"mv_api_key": "********",
		"tmdb_api_key": "********",
		"tmdb_proxy_url": "http://***:***@192.0.2.10:8888",
		"staging_root": "/mv_staging",
		"cloud_organize_root": "/已整理",
		"mv3_strm_root": "/strm"
	}`)
	wPut := httptest.NewRecorder()
	p.HandleProxy(wPut, httptest.NewRequest(http.MethodPut, "/_proxy/config", bytes.NewReader(putBody)), "/config")
	if wPut.Code != http.StatusOK {
		t.Fatalf("PUT /config status = %d body=%s", wPut.Code, wPut.Body.String())
	}

	p.mu.RLock()
	saved := p.cfg
	p.mu.RUnlock()
	if saved.TMDBProxyURL != "http://alice:proxy_secret_77@192.0.2.10:8888" {
		t.Fatalf("PUT /config lost original proxy credentials: %q", saved.TMDBProxyURL)
	}
	if saved.FFprobeBinary != "/custom/bin/ffprobe" || saved.FFprobeTimeout != 90 || saved.FFprobeConcurrency != 4 {
		t.Fatalf("PUT /config silently reset unexposed advanced fields: bin=%q timeout=%d conc=%d", saved.FFprobeBinary, saved.FFprobeTimeout, saved.FFprobeConcurrency)
	}
}

func TestVerifyStateCheckErrKeepsInFlightPaused(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "mp-verr-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	mockHost := startMockHostUDS(t, tmpDir, "tok_verr")
	mockHost.rawSubs = []map[string]any{
		{"id": 501, "name": "绝命毒师", "type": "电视剧", "tmdbid": 1396, "season": 1, "state": "S"},
	}
	mockHost.failListSubscribes = true

	hostClient := sdk.NewHostClient(mockHost.socketPath, "tok_verr")
	p := New(sdk.Env{PluginID: PluginID}, hostClient)
	t.Cleanup(func() { _ = p.HandleStop(context.Background()) })

	cfg := config.Default()
	cfg.Enabled = true
	cfg.MVBaseURL = "http://mock-mv"
	cfg.Notify = true
	p.applyConfig(cfg)

	p.setInFlightPaused(context.Background(), InFlightPausedRecord{
		SubscribeID: 501,
		TMDBID:      1396,
		Stage:       "paused",
		PausedAt:    nowISO(),
	})

	// Host ListSubscribes error -> stateCheckErr; restoreToPT MUST NOT erase in_flight_paused
	ok := p.restoreToPT(501, 1396, cfg, "绝命毒师", "transient_check")
	if ok {
		t.Fatalf("expected restoreToPT=false when verifySubscribeState fails")
	}
	p.mu.RLock()
	_, stillTracked := p.inFlightPaused[501]
	pending := p.recoveryPending
	p.mu.RUnlock()
	if !stillTracked || !pending {
		t.Fatalf("CRITICAL: expected in_flight_paused[501] kept and recoveryPending=true, got tracked=%v pending=%v", stillTracked, pending)
	}

	// Next in-process ScanOnce after host recovers automatically restores #501 to 'R' and clears in_flight_paused
	mockHost.mu.Lock()
	mockHost.failListSubscribes = false
	mockHost.mu.Unlock()

	scanRes := p.ScanOnce(context.Background())
	if scanRes["recovered"] != 1 {
		t.Fatalf("expected recovered=1 on next in-process ScanOnce, got %+v", scanRes)
	}
	mockHost.mu.Lock()
	st501 := mockHost.rawSubs[0]["state"]
	mockHost.mu.Unlock()
	if st501 != "R" {
		t.Fatalf("expected #501 automatically restored to R, got %v", st501)
	}
	p.mu.RLock()
	_, stillTrackedAfter := p.inFlightPaused[501]
	p.mu.RUnlock()
	if stillTrackedAfter {
		t.Fatalf("expected in_flight_paused[501] cleared after recovery")
	}
}

func TestRecoverOrphanedPausedRetriesAfterHostError(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "mp-retry-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	mockHost := startMockHostUDS(t, tmpDir, "tok_retry")
	mockHost.rawSubs = []map[string]any{
		{"id": 601, "name": "孤儿剧", "type": "电视剧", "tmdbid": 1396, "season": 1, "state": "S"},
	}
	mockHost.kv[kvKeyInFlightPaused] = map[string]any{
		"601": map[string]any{"subscribe_id": 601, "tmdb_id": 1396, "stage": "paused", "paused_at": nowISO()},
	}
	mockHost.failListSubscribes = true

	hostClient := sdk.NewHostClient(mockHost.socketPath, "tok_retry")
	p := New(sdk.Env{PluginID: PluginID}, hostClient)
	p.loadKVState(context.Background())
	p.mu.Lock()
	p.recoveryPending = true
	p.mu.Unlock()

	cfg := config.Default()
	cfg.Enabled = true
	cfg.MVBaseURL = "http://mock-mv"
	p.applyConfig(cfg)
	t.Cleanup(func() { _ = p.HandleStop(context.Background()) })

	// First scan fails due to host error -> recoveryPending MUST stay true
	_ = p.ScanOnce(context.Background())
	p.mu.RLock()
	stillPending := p.recoveryPending
	p.mu.RUnlock()
	if !stillPending {
		t.Fatalf("expected recoveryPending=true after host ListSubscribes error")
	}

	// Next scan succeeds after host recovers -> orphan restored to R and recoveryPending cleared
	mockHost.mu.Lock()
	mockHost.failListSubscribes = false
	mockHost.mu.Unlock()

	res := p.ScanOnce(context.Background())
	if res["recovered"] != 1 {
		t.Fatalf("expected recovered=1 on retry scan, got %+v", res)
	}
	p.mu.RLock()
	pendingAfter := p.recoveryPending
	p.mu.RUnlock()
	if pendingAfter {
		t.Fatalf("expected recoveryPending=false after clean recovery")
	}
	mockHost.mu.Lock()
	st601 := mockHost.rawSubs[0]["state"]
	mockHost.mu.Unlock()
	if st601 != "R" {
		t.Fatalf("expected #601 restored to R, got %v", st601)
	}
}

func TestScanOnceAndHandleStopConcurrentRace(t *testing.T) {
	tmpDir, err := os.MkdirTemp("/tmp", "mp-race-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	mockHost := startMockHostUDS(t, tmpDir, "tok_race")
	mockHost.rawSubs = []map[string]any{
		{"id": 701, "name": "剧1", "type": "电视剧", "tmdbid": 1396, "season": 1, "state": "N", "version_rules": ""},
		{"id": 702, "name": "剧2", "type": "电视剧", "tmdbid": 1396, "season": 1, "state": "N", "version_rules": ""},
		{"id": 703, "name": "剧3", "type": "电视剧", "tmdbid": 1396, "season": 1, "state": "N", "version_rules": ""},
	}
	_, tmdbSrv := newMockMVAndTMDBServers(t)

	hostClient := sdk.NewHostClient(mockHost.socketPath, "tok_race")
	p := New(sdk.Env{PluginID: PluginID}, hostClient)
	blocker := &blockingSearchMVClient{started: make(chan struct{}, 4), release: make(chan struct{})}
	p.SetTestHooks(func(_ config.Config) (pipeline.MuvyoClient, error) { return blocker, nil }, nil, func(time.Duration) {})

	cfg := config.Default()
	cfg.Enabled = true
	cfg.MVBaseURL = "http://mock-mv"
	cfg.TMDBAPIKey = "k"
	cfg.TMDBAPIDomain = tmdbSrv.URL
	p.applyConfig(cfg)

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = p.ScanOnce(context.Background())
		}()
	}
	time.Sleep(15 * time.Millisecond)
	stopCtx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	_ = p.HandleStop(stopCtx)
	wg.Wait()

	// After HandleStop completes, no subscription may remain stranded in 'S'
	mockHost.mu.Lock()
	defer mockHost.mu.Unlock()
	for _, s := range mockHost.rawSubs {
		if s["state"] == "S" {
			t.Errorf("subscription %v stranded in state S after concurrent ScanOnce+HandleStop", s["id"])
		}
	}
}
