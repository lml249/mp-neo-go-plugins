package tmdb

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestFetchDetailsAndCache(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/3/tv/1396" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.URL.Query().Get("api_key") != "test_tmdb_key" {
			t.Errorf("missing api_key query param")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": 1396,
			"name": "绝命毒师",
			"original_name": "Breaking Bad",
			"status": "Ended",
			"first_air_date": "2008-01-20",
			"last_air_date": "2013-09-29",
			"number_of_seasons": 5,
			"number_of_episodes": 62,
			"seasons": [
				{"season_number": 1, "episode_count": 7, "air_date": "2008-01-20"}
			]
		}`))
	}))
	defer srv.Close()

	c := NewClient(Options{
		APIKey:    "test_tmdb_key",
		APIDomain: srv.URL,
		CacheTTL:  time.Minute,
	})

	info, err := c.FetchDetails(context.Background(), 1396, "tv")
	if err != nil {
		t.Fatalf("FetchDetails error: %v", err)
	}
	if info.Status != "Ended" || info.EffectiveOriginalTitle() != "Breaking Bad" || info.Year != "2008" {
		t.Fatalf("unexpected info: %+v", info)
	}
	if len(info.Seasons) != 1 || info.Seasons[0].EpisodeCount != 7 {
		t.Fatalf("unexpected seasons: %+v", info.Seasons)
	}

	// Second call should hit cache
	if _, err := c.FetchDetails(context.Background(), 1396, "tv"); err != nil {
		t.Fatalf("second FetchDetails error: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 HTTP hit due to cache, got %d", hits.Load())
	}
}
