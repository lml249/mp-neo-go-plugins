// 修改自 ShowMak3r19/MoviePilot-Plugins@9d19539，2026-12-22 由 lml249 修改。
// 上游移植自 jxxghp/MoviePilot-Plugins；本文件以 GPL-3.0 许可发布，见仓库根目录 LICENSE 与 UPSTREAM.md。

package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestParseTitleSeason(t *testing.T) {
	cases := []struct {
		in         string
		wantTitle  string
		wantSeason int
	}{
		{"笼中格斗王 第二季", "笼中格斗王", 2},
		{"同乐者 第一季", "同乐者", 1},
		{"末日地堡 第三季", "末日地堡", 3},
		{"某番 第十二季", "某番", 12},
		{"某剧 第10季", "某剧", 10},
		{"某剧 第23季", "某剧", 23},
		{"Dark Season 2", "Dark", 2},
		{"Severance S02", "Severance", 2},
		{"请再好好活1次", "请再好好活1次", 0},
		{"家在澳门", "家在澳门", 0},
	}
	for _, tc := range cases {
		gotTitle, gotSeason := parseTitleSeason(tc.in)
		if gotTitle != tc.wantTitle || gotSeason != tc.wantSeason {
			t.Errorf("parseTitleSeason(%q) = (%q, %d), want (%q, %d)",
				tc.in, gotTitle, gotSeason, tc.wantTitle, tc.wantSeason)
		}
	}
}

func TestHistoryItemLegacyUnmarshal(t *testing.T) {
	raw := `[
		{"action":"subscribe","title":"金部长的梦想人生","type":"电视剧","year":"2025","time":"2025-10-26 21:30:23","media_source":"douban","media_id":"36363109"},
		{"action":"exist","title":"拉撒路","type":"电视剧","year":2025,"time":"2025-10-26 21:30:32","doubanid":"36749520","tmdbid":123456},
		{"douban_id":"27037031","tmdb_id":345806,"title":"好女无双","year":"2026","type":"电视剧","status":"已添加订阅","detail":"ID=1655","time":"2026-12-16 15:01:00"}
	]`
	var items []HistoryItem
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("len=%d, want 3", len(items))
	}
	if items[0].DoubanID != "36363109" || items[0].Status != "已添加订阅" {
		t.Errorf("item[0] mismatch: %+v", items[0])
	}
	if items[1].DoubanID != "36749520" || items[1].TMDBID != 123456 || items[1].Year != "2025" || items[1].Status != "媒体库已存在" {
		t.Errorf("item[1] mismatch: %+v", items[1])
	}
	if items[2].DoubanID != "27037031" || items[2].TMDBID != 345806 || items[2].Status != "已添加订阅" {
		t.Errorf("item[2] mismatch: %+v", items[2])
	}
}

func TestClearHistoryPreservesProcessed(t *testing.T) {
	p := NewPlugin()
	p.processed["37170601"] = ProcessedMark{Title: "家在澳门", Status: "基准标记", Time: "2026-12-16 19:00:00"}
	p.history = []HistoryItem{{DoubanID: "37170601", Title: "家在澳门", Status: "已添加订阅"}}

	p.clearHistory(context.Background())

	if len(p.history) != 0 {
		t.Fatalf("expected empty history after clear, got %d", len(p.history))
	}
	if _, ok := p.processed["37170601"]; !ok {
		t.Fatalf("expected processed_ids to survive clearHistory")
	}
}

func TestMatchExistingSubscribeCrossUser(t *testing.T) {
	s1 := 1
	s2 := 2
	subs := []pluginsdk.SubscribeItem{
		{ID: 1651, Name: "笼中格斗王", Year: "2024", Type: "电视剧", TMDBID: 230003, Season: &s2, Username: "豆瓣[example]想看"},
		{ID: 1649, Name: "家在澳门", Year: "2026", Type: "电视剧", TMDBID: 279592, Season: &s1, Username: "admin"},
		{ID: 1700, Name: "无TMDB剧", Year: "2026", Type: "电视剧", DoubanID: "39036691", Season: &s1, Username: "豆瓣[example]想看"},
	}
	hist := []pluginsdk.SubscribeHistoryItem{
		{ID: 1045, Name: "铁窗风暴", Year: "2026", Type: "电视剧", TMDBID: 338215, Season: 1, Username: "豆瓣[example]想看"},
	}

	if ok, _ := matchExistingSubscribe(subs, hist, "37427482", "电视剧", "笼中格斗王", "2026", 230003, 2); !ok {
		t.Errorf("expected cross-user TMDB+Season match for 笼中格斗王 S02")
	}
	if ok, _ := matchExistingSubscribe(subs, hist, "37427482", "电视剧", "笼中格斗王", "2026", 230003, 3); ok {
		t.Errorf("should NOT match different season S03")
	}
	if ok, _ := matchExistingSubscribe(subs, hist, "39036691", "电视剧", "无TMDB剧", "2026", 0, 1); !ok {
		t.Errorf("expected DoubanID match")
	}
	if ok, _ := matchExistingSubscribe(subs, hist, "99999999", "电视剧", "铁窗风暴", "2026", 338215, 1); !ok {
		t.Errorf("expected subscribehistory TMDB+Season match")
	}
}

func TestParseBaselineTime(t *testing.T) {
	bt, ok := parseBaselineTime("2026-12-16 19:20:00")
	if !ok {
		t.Fatalf("expected valid baseline time")
	}
	rssOld, err := parseRSSDate("Tue, 15 Dec 2026 16:12:53 GMT")
	if err != nil {
		t.Fatalf("parseRSSDate failed: %v", err)
	}
	if rssOld.After(bt) {
		t.Errorf("expected 2026-12-15 RSS item to be <= baseline 2026-12-16 19:20:00")
	}
	rssNew := bt.Add(time.Minute)
	if !rssNew.After(bt) {
		t.Errorf("expected future RSS item to be after baseline")
	}
}
