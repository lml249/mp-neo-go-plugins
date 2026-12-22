package selector

import (
	"context"
	"testing"

	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/mvclient"
)

type fakeSearchClient struct {
	searchItems []map[string]any
	parsed      map[string]mvclient.ParseShareResult
	browsed     map[string]mvclient.BrowseResult
}

func (f *fakeSearchClient) SearchResources(_ context.Context, _ string, _, _ []string) (mvclient.SearchResult, error) {
	return mvclient.SearchResult{OK: true, Status: 200, Items: f.searchItems, ResultCount: len(f.searchItems)}, nil
}

func (f *fakeSearchClient) ParseShare(_ context.Context, shareURL, receiveCode string) (mvclient.ParseShareResult, error) {
	if r, ok := f.parsed[shareURL]; ok {
		return r, nil
	}
	return mvclient.ParseShareResult{OK: false, Status: 400}, nil
}

func (f *fakeSearchClient) BrowseShare(_ context.Context, shareCode, receiveCode, cid string, _ int) (mvclient.BrowseResult, error) {
	key := shareCode + ":" + receiveCode + ":" + cid
	if r, ok := f.browsed[key]; ok {
		return r, nil
	}
	return mvclient.BrowseResult{OK: false, Status: 404}, nil
}

func TestSelectShareCandidatesReceiveCodeInferenceAndDrilldown(t *testing.T) {
	fc := &fakeSearchClient{
		searchItems: []map[string]any{
			{
				"title":      "绝命毒师 S01 2160p Remux",
				"drive_type": "115",
				"share_url":  "https://115cdn.com/s/sw111111",
				"share_code": "a1b2", // Muvyo v4 4-char receive code in share_code
			},
			{
				"title":      "绝命毒师 S01 1080p WEB-DL",
				"drive_type": "115",
				"share_url":  "https://115cdn.com/s/sw222222",
				"share_code": "sw222222",
			},
		},
		parsed: map[string]mvclient.ParseShareResult{
			"https://115cdn.com/s/sw111111": {OK: true, ShareCode: "sw111111", ReceiveCode: ""},
			"https://115cdn.com/s/sw222222": {OK: true, ShareCode: "sw222222", ReceiveCode: "z9y8"},
		},
		browsed: map[string]mvclient.BrowseResult{
			"sw111111:a1b2:": {
				OK: true,
				Items: []map[string]any{
					{"name": "Season 1", "cid": "dir_s1", "is_dir": true},
				},
			},
			"sw111111:a1b2:dir_s1": {
				OK: true,
				Items: []map[string]any{
					{"name": "Breaking.Bad.S01E01.mkv", "fid": "f1", "size": float64(1000)},
					{"name": "Breaking.Bad.S01E02.mkv", "fid": "f2", "size": float64(1000)},
					{"name": "poster.jpg", "fid": "f_jpg"},
					{"name": "tvshow.nfo", "fid": "f_nfo"},
				},
			},
			"sw222222:z9y8:": {
				OK: true,
				Items: []map[string]any{
					{"name": "Breaking.Bad.S01E01.mkv", "fid": "g1", "size": float64(500)},
					{"name": "Breaking.Bad.S01E02.mkv", "fid": "g2", "size": float64(500)},
				},
			},
		},
	}

	plans, _, err := SelectShareCandidates(context.Background(), fc, SelectOptions{
		Title:            "绝命毒师",
		OriginalTitle:    "Breaking Bad",
		MediaKind:        "tv",
		Season:           1,
		ExpectedEpisodes: 2,
		MaxPlans:         3,
	})
	if err != nil {
		t.Fatalf("SelectShareCandidates error: %v", err)
	}
	if len(plans) != 2 {
		t.Fatalf("expected 2 plans for failover, got %d", len(plans))
	}
	best := plans[0]
	if best.ShareCode != "sw111111" || best.ReceiveCode != "a1b2" || !best.ReceiveCodeInferred {
		t.Fatalf("expected inferred receive_code a1b2 on top plan, got %+v", best)
	}
	if best.ExcludedMetadataCount != 2 || len(best.FileIDs) != 2 {
		t.Fatalf("expected 2 metadata files excluded and 2 videos selected, got meta=%d fids=%v", best.ExcludedMetadataCount, best.FileIDs)
	}
}
