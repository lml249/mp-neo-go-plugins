package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/completion"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/mvclient"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/subgate"
)

type mockMVClient struct {
	searchOK       bool
	browseAttempts int
	organizeCalled bool
	strmCalled     bool
	receiveFail    bool
}

func (m *mockMVClient) APIKey() string { return "mv_secret_key" }

func (m *mockMVClient) SearchResources(_ context.Context, _ string, _, _ []string) (mvclient.SearchResult, error) {
	if !m.searchOK {
		return mvclient.SearchResult{OK: true, Status: 200, Items: nil}, nil
	}
	return mvclient.SearchResult{
		OK:     true,
		Status: 200,
		Items: []map[string]any{
			{"title": "绝命毒师 S01 2160p", "drive_type": "115", "share_url": "https://115.com/s/sw123456", "share_code": "ab12"},
		},
	}, nil
}

func (m *mockMVClient) ParseShare(_ context.Context, _ string, _ string) (mvclient.ParseShareResult, error) {
	return mvclient.ParseShareResult{OK: true, Status: 200, ShareCode: "sw123456"}, nil
}

func (m *mockMVClient) BrowseShare(_ context.Context, _, _, _ string, _ int) (mvclient.BrowseResult, error) {
	return mvclient.BrowseResult{
		OK:     true,
		Status: 200,
		Items: []map[string]any{
			{"name": "Breaking.Bad.S01E01.mkv", "fid": "f1", "size": float64(2000)},
			{"name": "Breaking.Bad.S01E02.mkv", "fid": "f2", "size": float64(2000)},
		},
	}, nil
}

func (m *mockMVClient) Ensure115Folder(_ context.Context, targetPath string, _ func() bool) (mvclient.EnsureFolderResult, error) {
	return mvclient.EnsureFolderResult{OK: true, TargetPath: targetPath, FinalFolderID: "folder_99"}, nil
}

func (m *mockMVClient) ReceiveShare(_ context.Context, _ string, ids []string, targetPath, _ string) (mvclient.ReceiveShareResult, error) {
	if m.receiveFail {
		return mvclient.ReceiveShareResult{OK: false, Status: 500, ErrorMessage: "share expired"}, nil
	}
	return mvclient.ReceiveShareResult{OK: true, Status: 200, FileIDCount: len(ids), TargetPath: targetPath}, nil
}

func (m *mockMVClient) BrowseCloudFolder(_ context.Context, _, _ string, _ int) (mvclient.BrowseResult, error) {
	m.browseAttempts++
	if m.browseAttempts == 1 {
		// Simulate 115 eventual consistency: first poll sees only 1 episode
		return mvclient.BrowseResult{
			OK:     true,
			Status: 200,
			Items:  []map[string]any{{"name": "Breaking.Bad.S01E01.mkv", "fid": "sf1", "pc": "pc1"}},
		}, nil
	}
	return mvclient.BrowseResult{
		OK:     true,
		Status: 200,
		Items: []map[string]any{
			{"name": "Breaking.Bad.S01E01.mkv", "fid": "sf1", "pc": "pc1"},
			{"name": "Breaking.Bad.S01E02.mkv", "fid": "sf2", "pc": "pc2"},
		},
	}, nil
}

func (m *mockMVClient) OrganizeTransfer(_ context.Context, _ mvclient.OrganizeRequest) (mvclient.OrganizeResult, error) {
	m.organizeCalled = true
	return mvclient.OrganizeResult{
		OK:                 true,
		Status:             200,
		ResolvedTargetDirs: []string{"/已整理/series/绝命毒师 (2008)/Season 1"},
		ResolvedStrmDirs:   []string{"/strm/series/绝命毒师 (2008)/Season 1"},
	}, nil
}

func (m *mockMVClient) GenerateStrm(_ context.Context, _ mvclient.GenerateStrmRequest) (mvclient.GenerateStrmResult, error) {
	m.strmCalled = true
	return mvclient.GenerateStrmResult{OK: true, Status: 200}, nil
}

func (m *mockMVClient) BuildRedirectProbeURL(cloudPath, pickcode string) string {
	return "http://mv3.local/redirect?path=" + cloudPath + "&pickcode=" + pickcode
}

func TestPipelineEndToEndScenarios(t *testing.T) {
	decision := completion.Decision{
		Eligible:         true,
		Reason:           "tv_series_ended",
		MediaKind:        "tv",
		Season:           1,
		ExpectedEpisodes: 2,
		Title:            "绝命毒师",
		OriginalTitle:    "Breaking Bad",
		Year:             "2008",
	}

	baseCfg := RouterConfig{
		StagingRoot:           "/mv_staging",
		CloudOrganizeRoot:     "/已整理",
		MV3StrmRoot:           "/strm",
		EmbyStrmRoot:          "/emby-strm",
		AutoRefreshEmby:       true,
		SubtitlePolicy:        "auto",
		MaxCandidates:         5,
		MaxDrillDepth:         3,
		MaxReceiveCandidates:  3,
		StagingSettleAttempts: 3,
		StagingSettleInterval: 0,
	}

	t.Run("success with staging settle and emby refresh", func(t *testing.T) {
		mv := &mockMVClient{searchOK: true}
		var refreshedPaths []string
		res := Run(context.Background(), mv, decision, RunOptions{
			TMDBID: 1396,
			Config: baseCfg,
			RunID:  "run1",
			ProbeRunner: func(_ context.Context, _, _ string, _ time.Duration) subgate.ProbeOutput {
				return subgate.ProbeOutput{
					OK:              true,
					SubtitleStreams: []subgate.Stream{{Language: "chi"}},
				}
			},
			EmbyRefreshRunner: func(_ context.Context, paths []string) (map[string]any, error) {
				refreshedPaths = paths
				return map[string]any{"ok": true}, nil
			},
			SleepFunc: func(time.Duration) {},
		})
		if res.Status != "routed_ok" || !mv.organizeCalled || mv.browseAttempts != 2 {
			t.Fatalf("unexpected result: %+v browseAttempts=%d org=%v", res, mv.browseAttempts, mv.organizeCalled)
		}
		if len(refreshedPaths) != 2 || refreshedPaths[0] != "/emby-strm/series/绝命毒师 (2008)" {
			t.Fatalf("unexpected emby refresh paths: %v", refreshedPaths)
		}
	})

	t.Run("subtitle gate failure stops in staging without organizing", func(t *testing.T) {
		mv := &mockMVClient{searchOK: true}
		res := Run(context.Background(), mv, decision, RunOptions{
			TMDBID: 1396,
			Config: baseCfg,
			RunID:  "run2",
			ProbeRunner: func(_ context.Context, _, _ string, _ time.Duration) subgate.ProbeOutput {
				return subgate.ProbeOutput{
					OK:              true,
					AudioStreams:    []subgate.Stream{{Language: "eng"}},
					SubtitleStreams: []subgate.Stream{{Language: "eng"}},
				}
			},
			SleepFunc: func(time.Duration) {},
		})
		if res.Status != "manual_review_staging" || !strings.Contains(res.Reason, "embedded_chinese_subtitle_missing") {
			t.Fatalf("expected manual_review_staging, got %+v", res)
		}
		if mv.organizeCalled || mv.strmCalled {
			t.Fatalf("CRITICAL: must not organize or generate STRM when subtitle gate fails")
		}
	})

	t.Run("search miss falls back to PT", func(t *testing.T) {
		mv := &mockMVClient{searchOK: false}
		res := Run(context.Background(), mv, decision, RunOptions{
			TMDBID:    1396,
			Config:    baseCfg,
			SleepFunc: func(time.Duration) {},
		})
		if res.Status != "fallback_pt" || res.Reason != "no_suitable_share_candidate" {
			t.Fatalf("expected fallback_pt, got %+v", res)
		}
	})

	t.Run("emby refresh failure is fault-isolated and stays routed_ok", func(t *testing.T) {
		mv := &mockMVClient{searchOK: true}
		res := Run(context.Background(), mv, decision, RunOptions{
			TMDBID: 1396,
			Config: baseCfg,
			ProbeRunner: func(_ context.Context, _, _ string, _ time.Duration) subgate.ProbeOutput {
				return subgate.ProbeOutput{
					OK:              true,
					SubtitleStreams: []subgate.Stream{{Language: "zh-cn"}},
				}
			},
			EmbyRefreshRunner: func(_ context.Context, _ []string) (map[string]any, error) {
				return nil, errors.New("emby unreachable")
			},
			SleepFunc: func(time.Duration) {},
		})
		if res.Status != "routed_ok" {
			t.Fatalf("emby failure must not roll back to PT, got %+v", res)
		}
		post := res.Diagnostics["post_process"].(map[string]any)
		if post["emby_refresh_ok"] != false {
			t.Fatalf("expected emby_refresh_ok=false, got %+v", post)
		}
	})
}
