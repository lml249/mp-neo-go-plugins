package completion

import (
	"context"
	"testing"
	"time"

	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/tmdb"
)

func TestEvaluateCompletionBranches(t *testing.T) {
	today := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)
	baseOpts := Options{
		HandleMovies:                false,
		SkipBestVersion:             true,
		SkipVersionRules:            true,
		AllowUnverifiedVersionRules: true,
		AllowCompletedPastSeason:    true,
		AllowCompletedLatestSeason:  true,
		LatestSeasonQuietDays:       30,
		Today:                       today,
	}

	t.Run("ended series eligible", func(t *testing.T) {
		sub := Subscribe{ID: 1, Name: "绝命毒师", Type: "电视剧", TMDBID: 1396, Season: 1}
		info := &tmdb.MediaInfo{
			Status:          "Ended",
			LastAirDate:     "2013-09-29",
			NumberOfSeasons: 5,
			Seasons:         []tmdb.SeasonInfo{{SeasonNumber: 1, EpisodeCount: 7, AirDate: "2008-01-20"}},
		}
		d := Evaluate(context.Background(), sub, info, baseOpts)
		if !d.Eligible || d.Reason != "tv_series_ended" || d.ExpectedEpisodes != 7 {
			t.Fatalf("unexpected decision: %+v", d)
		}
	})

	t.Run("ended series future last_air_date passthrough", func(t *testing.T) {
		sub := Subscribe{ID: 2, Name: "FutureShow", Type: "tv", TMDBID: 100, Season: 1}
		info := &tmdb.MediaInfo{
			Status:      "Ended",
			LastAirDate: "2026-07-01",
			Seasons:     []tmdb.SeasonInfo{{SeasonNumber: 1, EpisodeCount: 10, AirDate: "2026-05-01"}},
		}
		d := Evaluate(context.Background(), sub, info, baseOpts)
		if d.Eligible || d.Reason != "last_air_date_in_future" {
			t.Fatalf("unexpected decision: %+v", d)
		}
	})

	t.Run("ongoing current season passthrough", func(t *testing.T) {
		sub := Subscribe{ID: 3, Name: "Ongoing", Type: "tv", TMDBID: 200, Season: 2}
		info := &tmdb.MediaInfo{
			Status:           "Returning Series",
			NumberOfSeasons:  2,
			NextEpisodeToAir: &tmdb.NextEpisode{SeasonNumber: 2, EpisodeNumber: 5},
			Seasons: []tmdb.SeasonInfo{
				{SeasonNumber: 1, EpisodeCount: 10, AirDate: "2024-01-01"},
				{SeasonNumber: 2, EpisodeCount: 10, AirDate: "2026-05-01"},
			},
		}
		d := Evaluate(context.Background(), sub, info, baseOpts)
		if d.Eligible || d.Reason != "next_episode_to_air_in_target_season" {
			t.Fatalf("unexpected decision: %+v", d)
		}
	})

	t.Run("returning series past season completed", func(t *testing.T) {
		sub := Subscribe{ID: 4, Name: "Returning", Type: "tv", TMDBID: 201, Season: 1}
		info := &tmdb.MediaInfo{
			Status:           "Returning Series",
			NumberOfSeasons:  2,
			NextEpisodeToAir: &tmdb.NextEpisode{SeasonNumber: 2, EpisodeNumber: 3},
			Seasons: []tmdb.SeasonInfo{
				{SeasonNumber: 1, EpisodeCount: 8, AirDate: "2024-01-01"},
				{SeasonNumber: 2, EpisodeCount: 8, AirDate: "2026-05-01"},
			},
		}
		d := Evaluate(context.Background(), sub, info, baseOpts)
		if !d.Eligible || d.Reason != "tv_previous_season_completed" || d.ExpectedEpisodes != 8 {
			t.Fatalf("unexpected decision: %+v", d)
		}
	})

	t.Run("returning series latest season quiet completed", func(t *testing.T) {
		sub := Subscribe{ID: 5, Name: "QuietDone", Type: "tv", TMDBID: 202, Season: 2}
		info := &tmdb.MediaInfo{
			Status:          "Returning Series",
			NumberOfSeasons: 2,
			LastAirDate:     "2026-04-10",
			Seasons: []tmdb.SeasonInfo{
				{SeasonNumber: 1, EpisodeCount: 10, AirDate: "2024-01-01"},
				{SeasonNumber: 2, EpisodeCount: 10, AirDate: "2026-02-01"},
			},
		}
		d := Evaluate(context.Background(), sub, info, baseOpts)
		if !d.Eligible || d.Reason != "tv_latest_season_quiet_completed" {
			t.Fatalf("unexpected decision: %+v", d)
		}
	})

	t.Run("skip best_version", func(t *testing.T) {
		sub := Subscribe{ID: 6, Name: "Show", Type: "tv", TMDBID: 203, Season: 1, BestVersion: true}
		d := Evaluate(context.Background(), sub, nil, baseOpts)
		if d.Eligible || d.Reason != "skip_best_version" {
			t.Fatalf("unexpected decision: %+v", d)
		}
	})

	t.Run("user allowlist and blocklist", func(t *testing.T) {
		opts := baseOpts
		opts.UserAllowlist = []string{"alice"}
		opts.UserBlocklist = []string{"bob"}
		sub := Subscribe{ID: 7, Name: "Movie", Type: "电影", Username: "bob"}
		d := Evaluate(context.Background(), sub, nil, opts)
		if d.Eligible || d.Reason != "user_not_allowed" {
			t.Fatalf("unexpected decision: %+v", d)
		}
	})

	t.Run("missing tmdb fail-safe passthrough", func(t *testing.T) {
		sub := Subscribe{ID: 8, Name: "NoTMDB", Type: "tv", TMDBID: 999, Season: 1}
		d := Evaluate(context.Background(), sub, nil, baseOpts)
		if d.Eligible || d.Reason != "missing_mediainfo_conservative_passthrough" {
			t.Fatalf("unexpected decision: %+v", d)
		}
	})

	t.Run("skip best_version extended host flags", func(t *testing.T) {
		for _, sub := range []Subscribe{
			{ID: 9, Name: "S", Type: "tv", BestVersionFull: true},
			{ID: 10, Name: "S", Type: "tv", HoldForBestVersion: true},
			{ID: 11, Name: "S", Type: "tv", ReplaceOldOnUpgrade: true},
		} {
			d := Evaluate(context.Background(), sub, nil, baseOpts)
			if d.Eligible || d.Reason != "skip_best_version" {
				t.Fatalf("expected skip_best_version for %+v, got %+v", sub, d)
			}
		}
	})

	t.Run("unverified version_rules conservatively passes through by default", func(t *testing.T) {
		strictOpts := baseOpts
		strictOpts.AllowUnverifiedVersionRules = false
		sub := Subscribe{ID: 12, Name: "绝命毒师", Type: "tv", TMDBID: 1396, Season: 1, VersionRulesPresent: false}
		info := &tmdb.MediaInfo{
			Status:  "Ended",
			Seasons: []tmdb.SeasonInfo{{SeasonNumber: 1, EpisodeCount: 7, AirDate: "2008-01-20"}},
		}
		d := Evaluate(context.Background(), sub, info, strictOpts)
		if d.Eligible || d.Reason != "multi_version_unverified" {
			t.Fatalf("expected multi_version_unverified, got %+v", d)
		}

		// When host explicitly provides empty version_rules, it is verified and allowed
		sub.VersionRulesPresent = true
		sub.VersionRules = ""
		d2 := Evaluate(context.Background(), sub, info, strictOpts)
		if !d2.Eligible || d2.Reason != "tv_series_ended" {
			t.Fatalf("expected tv_series_ended when version_rules verified empty, got %+v", d2)
		}

		// When host provides non-empty version_rules, skip_version_rules triggers
		sub.VersionRules = "4K,1080P"
		d3 := Evaluate(context.Background(), sub, info, strictOpts)
		if d3.Eligible || d3.Reason != "skip_version_rules" {
			t.Fatalf("expected skip_version_rules, got %+v", d3)
		}
	})
}
