package completion

import (
	"context"
	"strings"
	"time"

	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/tmdb"
)

var (
	endedStatuses = map[string]struct{}{
		"ended":     {},
		"canceled":  {},
		"cancelled": {},
	}
	ongoingStatuses = map[string]struct{}{
		"returning series": {},
		"in production":    {},
		"planned":          {},
		"pilot":            {},
		"ongoing":          {},
	}
)

type Subscribe struct {
	ID                  int    `json:"id"`
	Name                string `json:"name"`
	Year                string `json:"year"`
	Type                string `json:"type"`
	TMDBID              int    `json:"tmdbid"`
	Season              int    `json:"season"`
	TotalEpisode        int    `json:"total_episode"`
	BestVersion         bool   `json:"best_version"`
	BestVersionFull     bool   `json:"best_version_full"`
	ReplaceOldOnUpgrade bool   `json:"replace_old_on_upgrade"`
	HoldForBestVersion  bool   `json:"hold_for_best_version"`
	VersionRules        string `json:"version_rules"`
	VersionRulesPresent bool   `json:"-"`
	Username            string `json:"username"`
	State               string `json:"state"`
}

type Decision struct {
	Eligible         bool   `json:"eligible"`
	Reason           string `json:"reason"`
	MediaKind        string `json:"media_kind"`
	Season           int    `json:"season"`
	ExpectedEpisodes int    `json:"expected_episodes"`
	TMDBStatus       string `json:"tmdb_status"`
	Title            string `json:"title"`
	OriginalTitle    string `json:"original_title"`
	Year             string `json:"year"`
}

type Options struct {
	HandleMovies                bool
	SkipBestVersion             bool
	SkipVersionRules            bool
	AllowUnverifiedVersionRules bool
	AllowCompletedPastSeason    bool
	AllowCompletedLatestSeason  bool
	LatestSeasonQuietDays       int
	UserAllowlist               []string
	UserBlocklist               []string
	TMDBFetcher                 func(ctx context.Context, tmdbID int, mediaKind string) (*tmdb.MediaInfo, error)
	Today                       time.Time
}

func NormalizeMediaKind(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "tv", "电视剧", "剧集", "series", "show":
		return "tv"
	case "movie", "电影", "film":
		return "movie"
	default:
		return v
	}
}

func parseDate(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if len(s) < 10 {
		return time.Time{}, false
	}
	prefix := s[:10]
	for _, layout := range []string{"2006-01-02", "2006/01/02"} {
		if t, err := time.Parse(layout, prefix); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func findSeasonEntry(info *tmdb.MediaInfo, season int) *tmdb.SeasonInfo {
	if info == nil || season <= 0 {
		return nil
	}
	for i := range info.Seasons {
		if info.Seasons[i].SeasonNumber == season {
			return &info.Seasons[i]
		}
	}
	return nil
}

func expectedEpisodesFromSources(sub Subscribe, info *tmdb.MediaInfo, seasonEntry *tmdb.SeasonInfo) int {
	if seasonEntry != nil && seasonEntry.EpisodeCount > 0 {
		return seasonEntry.EpisodeCount
	}
	if sub.TotalEpisode > 0 {
		return sub.TotalEpisode
	}
	if info != nil && info.NumberOfEpisodes > 0 && info.NumberOfSeasons == 1 {
		return info.NumberOfEpisodes
	}
	return 0
}

func userAllowed(username string, allowlist, blocklist []string) bool {
	u := strings.TrimSpace(username)
	if len(allowlist) > 0 {
		found := false
		for _, a := range allowlist {
			if strings.TrimSpace(a) == u {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if len(blocklist) > 0 {
		for _, b := range blocklist {
			if strings.TrimSpace(b) == u {
				return false
			}
		}
	}
	return true
}

func mergeMediaInfo(primary, fallback *tmdb.MediaInfo) *tmdb.MediaInfo {
	if primary == nil {
		return fallback
	}
	if fallback == nil {
		return primary
	}
	out := *primary
	if out.Status == "" {
		out.Status = fallback.Status
	}
	if out.NextEpisodeToAir == nil {
		out.NextEpisodeToAir = fallback.NextEpisodeToAir
	}
	if out.LastAirDate == "" {
		out.LastAirDate = fallback.LastAirDate
	}
	if len(out.Seasons) == 0 {
		out.Seasons = fallback.Seasons
	}
	if out.NumberOfSeasons == 0 {
		out.NumberOfSeasons = fallback.NumberOfSeasons
	}
	if out.NumberOfEpisodes == 0 {
		out.NumberOfEpisodes = fallback.NumberOfEpisodes
	}
	if out.OriginalTitle == "" {
		out.OriginalTitle = fallback.OriginalTitle
	}
	if out.OriginalName == "" {
		out.OriginalName = fallback.OriginalName
	}
	if out.Title == "" {
		out.Title = fallback.Title
	}
	if out.Name == "" {
		out.Name = fallback.Name
	}
	if out.Year == "" {
		out.Year = fallback.EffectiveYear()
	}
	if out.TMDBID == 0 {
		out.TMDBID = fallback.TMDBID
	}
	return &out
}

// Evaluate conservatively determines whether a newly added subscription should be routed
// to Muvyo/MV3 first. Any uncertainty or missing TMDB state fails safe to PT passthrough.
func Evaluate(ctx context.Context, sub Subscribe, mediainfo *tmdb.MediaInfo, opts Options) Decision {
	refToday := opts.Today
	if refToday.IsZero() {
		now := time.Now().UTC()
		refToday = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	} else {
		refToday = time.Date(refToday.Year(), refToday.Month(), refToday.Day(), 0, 0, 0, 0, time.UTC)
	}

	mediaKind := NormalizeMediaKind(sub.Type)
	if mediaKind == "" && mediainfo != nil {
		mediaKind = NormalizeMediaKind(mediainfo.Type)
	}
	title := strings.TrimSpace(sub.Name)
	if title == "" && mediainfo != nil {
		title = mediainfo.EffectiveTitle()
	}
	originalTitle := ""
	if mediainfo != nil {
		originalTitle = mediainfo.EffectiveOriginalTitle()
	}
	year := strings.TrimSpace(sub.Year)
	if year == "" && mediainfo != nil {
		year = mediainfo.EffectiveYear()
	}
	season := sub.Season
	if season < 0 {
		season = 0
	}

	if !userAllowed(sub.Username, opts.UserAllowlist, opts.UserBlocklist) {
		return Decision{
			Eligible:      false,
			Reason:        "user_not_allowed",
			MediaKind:     fallbackKind(mediaKind),
			Season:        season,
			Title:         title,
			OriginalTitle: originalTitle,
			Year:          year,
		}
	}

	if opts.SkipBestVersion && (sub.BestVersion || sub.BestVersionFull || sub.HoldForBestVersion || sub.ReplaceOldOnUpgrade) {
		return Decision{
			Eligible:      false,
			Reason:        "skip_best_version",
			MediaKind:     fallbackKind(mediaKind),
			Season:        season,
			Title:         title,
			OriginalTitle: originalTitle,
			Year:          year,
		}
	}

	if opts.SkipVersionRules {
		if sub.VersionRulesPresent {
			if strings.TrimSpace(sub.VersionRules) != "" {
				return Decision{
					Eligible:      false,
					Reason:        "skip_version_rules",
					MediaKind:     fallbackKind(mediaKind),
					Season:        season,
					Title:         title,
					OriginalTitle: originalTitle,
					Year:          year,
				}
			}
		} else if !opts.AllowUnverifiedVersionRules {
			return Decision{
				Eligible:      false,
				Reason:        "multi_version_unverified",
				MediaKind:     fallbackKind(mediaKind),
				Season:        season,
				Title:         title,
				OriginalTitle: originalTitle,
				Year:          year,
			}
		}
	}

	if mediaKind == "movie" {
		if !opts.HandleMovies {
			return Decision{
				Eligible:      false,
				Reason:        "movies_disabled",
				MediaKind:     "movie",
				Title:         title,
				OriginalTitle: originalTitle,
				Year:          year,
			}
		}
		return Decision{
			Eligible:         true,
			Reason:           "movie_eligible",
			MediaKind:        "movie",
			ExpectedEpisodes: 1,
			Title:            title,
			OriginalTitle:    originalTitle,
			Year:             year,
		}
	}

	if mediaKind != "tv" {
		r := mediaKind
		if r == "" {
			r = "empty"
		}
		return Decision{
			Eligible:      false,
			Reason:        "unsupported_media_type:" + r,
			MediaKind:     fallbackKind(mediaKind),
			Season:        season,
			Title:         title,
			OriginalTitle: originalTitle,
			Year:          year,
		}
	}

	tmdbID := sub.TMDBID
	if tmdbID <= 0 && mediainfo != nil {
		tmdbID = mediainfo.TMDBID
	}
	targetSeason := season
	if targetSeason <= 0 {
		targetSeason = 1
	}

	needsEnrich := mediainfo == nil ||
		strings.TrimSpace(mediainfo.Status) == "" ||
		findSeasonEntry(mediainfo, targetSeason) == nil
	if needsEnrich && tmdbID > 0 && opts.TMDBFetcher != nil {
		if fetched, err := opts.TMDBFetcher(ctx, tmdbID, "tv"); err == nil && fetched != nil {
			mediainfo = mergeMediaInfo(mediainfo, fetched)
			if originalTitle == "" {
				originalTitle = mediainfo.EffectiveOriginalTitle()
			}
			if year == "" {
				year = mediainfo.EffectiveYear()
			}
		}
	}

	if mediainfo == nil {
		return Decision{
			Eligible:      false,
			Reason:        "missing_mediainfo_conservative_passthrough",
			MediaKind:     "tv",
			Season:        season,
			Title:         title,
			OriginalTitle: originalTitle,
			Year:          year,
		}
	}

	status := strings.TrimSpace(mediainfo.Status)
	statusLower := strings.ToLower(status)
	nextEp := mediainfo.NextEpisodeToAir
	nextEpSeason := 0
	if nextEp != nil && nextEp.SeasonNumber > 0 {
		nextEpSeason = nextEp.SeasonNumber
	}
	lastAirDate, hasLastAirDate := parseDate(mediainfo.LastAirDate)
	seasonEntry := findSeasonEntry(mediainfo, targetSeason)
	expectedEpisodes := expectedEpisodesFromSources(sub, mediainfo, seasonEntry)

	if nextEp != nil && (nextEpSeason == 0 || nextEpSeason == targetSeason) {
		return Decision{
			Eligible:         false,
			Reason:           "next_episode_to_air_in_target_season",
			MediaKind:        "tv",
			Season:           targetSeason,
			ExpectedEpisodes: expectedEpisodes,
			TMDBStatus:       status,
			Title:            title,
			OriginalTitle:    originalTitle,
			Year:             year,
		}
	}

	if _, isEnded := endedStatuses[statusLower]; isEnded {
		if expectedEpisodes <= 0 {
			return Decision{
				Eligible:      false,
				Reason:        "expected_episodes_unknown",
				MediaKind:     "tv",
				Season:        targetSeason,
				TMDBStatus:    status,
				Title:         title,
				OriginalTitle: originalTitle,
				Year:          year,
			}
		}
		if hasLastAirDate && lastAirDate.After(refToday) {
			return Decision{
				Eligible:         false,
				Reason:           "last_air_date_in_future",
				MediaKind:        "tv",
				Season:           targetSeason,
				ExpectedEpisodes: expectedEpisodes,
				TMDBStatus:       status,
				Title:            title,
				OriginalTitle:    originalTitle,
				Year:             year,
			}
		}
		return Decision{
			Eligible:         true,
			Reason:           "tv_series_ended",
			MediaKind:        "tv",
			Season:           targetSeason,
			ExpectedEpisodes: expectedEpisodes,
			TMDBStatus:       status,
			Title:            title,
			OriginalTitle:    originalTitle,
			Year:             year,
		}
	}

	if _, isOngoing := ongoingStatuses[statusLower]; isOngoing {
		numSeasons := mediainfo.NumberOfSeasons
		var targetSeasonAirDate time.Time
		var hasTargetSeasonAirDate bool
		if seasonEntry != nil {
			targetSeasonAirDate, hasTargetSeasonAirDate = parseDate(seasonEntry.AirDate)
		}
		nextSeasonEntry := findSeasonEntry(mediainfo, targetSeason+1)
		var nextSeasonAirDate time.Time
		var hasNextSeasonAirDate bool
		if nextSeasonEntry != nil {
			nextSeasonAirDate, hasNextSeasonAirDate = parseDate(nextSeasonEntry.AirDate)
		}

		targetSeasonStarted := !hasTargetSeasonAirDate || !targetSeasonAirDate.After(refToday)
		nextSeasonStarted := hasNextSeasonAirDate &&
			!nextSeasonAirDate.After(refToday) &&
			(nextEp == nil || nextEpSeason > targetSeason)
		nextEpInLaterSeason := nextEp != nil && nextEpSeason > targetSeason

		if opts.AllowCompletedPastSeason &&
			targetSeason > 0 &&
			numSeasons > targetSeason &&
			expectedEpisodes > 0 &&
			targetSeasonStarted &&
			(nextSeasonStarted || nextEpInLaterSeason) {
			return Decision{
				Eligible:         true,
				Reason:           "tv_previous_season_completed",
				MediaKind:        "tv",
				Season:           targetSeason,
				ExpectedEpisodes: expectedEpisodes,
				TMDBStatus:       status,
				Title:            title,
				OriginalTitle:    originalTitle,
				Year:             year,
			}
		}

		quietDays := opts.LatestSeasonQuietDays
		if quietDays <= 0 {
			quietDays = 30
		}
		if quietDays < 7 {
			quietDays = 7
		}
		daysSinceLastAir := int(refToday.Sub(lastAirDate).Hours() / 24)

		if opts.AllowCompletedLatestSeason &&
			targetSeason > 0 &&
			expectedEpisodes > 0 &&
			(numSeasons == 0 || targetSeason == numSeasons) &&
			nextEp == nil &&
			hasLastAirDate &&
			daysSinceLastAir >= quietDays &&
			hasTargetSeasonAirDate &&
			!targetSeasonAirDate.After(lastAirDate) &&
			!targetSeasonAirDate.After(refToday) {
			return Decision{
				Eligible:         true,
				Reason:           "tv_latest_season_quiet_completed",
				MediaKind:        "tv",
				Season:           targetSeason,
				ExpectedEpisodes: expectedEpisodes,
				TMDBStatus:       status,
				Title:            title,
				OriginalTitle:    originalTitle,
				Year:             year,
			}
		}

		return Decision{
			Eligible:         false,
			Reason:           "tv_ongoing_status:" + statusLower,
			MediaKind:        "tv",
			Season:           targetSeason,
			ExpectedEpisodes: expectedEpisodes,
			TMDBStatus:       status,
			Title:            title,
			OriginalTitle:    originalTitle,
			Year:             year,
		}
	}

	s := status
	if s == "" {
		s = "empty"
	}
	return Decision{
		Eligible:         false,
		Reason:           "tv_status_unknown:" + s,
		MediaKind:        "tv",
		Season:           targetSeason,
		ExpectedEpisodes: expectedEpisodes,
		TMDBStatus:       status,
		Title:            title,
		OriginalTitle:    originalTitle,
		Year:             year,
	}
}

func fallbackKind(k string) string {
	if k == "" {
		return "unknown"
	}
	return k
}
