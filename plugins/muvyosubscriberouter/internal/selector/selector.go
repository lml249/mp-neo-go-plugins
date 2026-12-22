package selector

import (
	"context"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/mvclient"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/redaction"
)

var (
	VideoExtensions = map[string]struct{}{
		".avi": {}, ".flv": {}, ".m2ts": {}, ".m4v": {}, ".mkv": {}, ".mov": {}, ".mp4": {},
		".mpeg": {}, ".mpg": {}, ".mts": {}, ".rmvb": {}, ".ts": {}, ".webm": {}, ".wmv": {},
	}
	SubtitleSidecarExtensions = map[string]struct{}{
		".ass": {}, ".idx": {}, ".srt": {}, ".ssa": {}, ".sub": {}, ".sup": {}, ".vtt": {},
	}
	MetadataSidecarExtensions = map[string]struct{}{
		".jpeg": {}, ".jpg": {}, ".nfo": {}, ".png": {}, ".webp": {},
	}

	seasonEpRe          = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])S(\d{1,2})\s*[._ -]*E(\d{1,4})(?:[^0-9]|$)`)
	xEpRe               = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(\d{1,2})x(\d{1,4})(?:[^0-9]|$)`)
	epOnlyRe            = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:EP?|Episode)\s*[._ -]*(\d{1,4})(?:[^0-9]|$)`)
	cnEpRe              = regexp.MustCompile(`第\s*(\d{1,4})\s*[集话話]`)
	seasonOnlyRe        = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:Season\s*|S)(\d{1,2})(?:[^0-9]|$)`)
	seasonRangeRe       = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])S(\d{1,2})\s*[-~～到至]\s*S?(\d{1,2})(?:[^0-9]|$)`)
	cnSeasonRe          = regexp.MustCompile(`第\s*([0-9一二三四五六七八九十]{1,3})\s*季`)
	cnSeasonRangeRe     = regexp.MustCompile(`第?\s*(\d{1,2})\s*[-~～到至]\s*(\d{1,2})\s*季`)
	multiSeasonHintRe   = regexp.MustCompile(`(?i)(全\s*\d+\s*季|全季|合集|complete\s*series|all\s*seasons)`)
	fourCharRecCodeRe   = regexp.MustCompile(`^[A-Za-z0-9]{4}$`)
	bracketEpRe         = regexp.MustCompile(`[\[\(【（]\s*(\d{1,3})\s*[\]\)】）]`)
	minDirectShareIDLen = 6

	cnDigitMap = map[rune]int{
		'一': 1, '二': 2, '三': 3, '四': 4, '五': 5,
		'六': 6, '七': 7, '八': 8, '九': 9, '十': 10,
	}

	qualityScores = []struct {
		token string
		score int
	}{
		{"remux", 45},
		{"2160p", 40},
		{"4k", 38},
		{"bluray", 35},
		{"blu-ray", 35},
		{"web-dl", 30},
		{"webdl", 30},
		{"1080p", 25},
		{"720p", 10},
	}
)

type SearchClient interface {
	SearchResources(ctx context.Context, keyword string, channels, engines []string) (mvclient.SearchResult, error)
	ParseShare(ctx context.Context, shareURL, receiveCode string) (mvclient.ParseShareResult, error)
	BrowseShare(ctx context.Context, shareCode, receiveCode, cid string, limit int) (mvclient.BrowseResult, error)
}

type SelectedSharePlan struct {
	Title                 string   `json:"title"`
	TitleHash             string   `json:"title_hash"`
	ShareCode             string   `json:"-"`
	ReceiveCode           string   `json:"-"`
	BrowseCID             string   `json:"browse_cid"`
	FileIDs               []string `json:"file_ids"`
	VideoCount            int      `json:"video_count"`
	SubtitleSidecarCount  int      `json:"subtitle_sidecar_count"`
	ExcludedMetadataCount int      `json:"excluded_metadata_count"`
	Episodes              []int    `json:"episodes"`
	Score                 int      `json:"score"`
	MatchedKeyword        string   `json:"matched_keyword"`
	Warnings              []string `json:"warnings,omitempty"`
	ReceiveCodeInferred   bool     `json:"receive_code_inferred"`
}

type SelectOptions struct {
	Title            string
	OriginalTitle    string
	Year             string
	MediaKind        string
	Season           int
	ExpectedEpisodes int
	Channels         []string
	Engines          []string
	MaxCandidates    int
	MaxDrillDepth    int
	MaxPlans         int
}

func ItemName(row map[string]any) string {
	return mvclient.StringField(row, "name", "fn", "file_name", "filename", "n", "title")
}

func ItemFileID(row map[string]any) string {
	return mvclient.StringField(row, "file_id", "fid", "cid", "folder_id", "id")
}

func ItemIsFolder(row map[string]any) bool {
	if b, ok := row["is_dir"].(bool); ok {
		return b
	}
	if b, ok := row["is_folder"].(bool); ok {
		return b
	}
	kind := strings.ToLower(strings.TrimSpace(mvclient.StringField(row, "type", "kind", "category")))
	if kind == "folder" || kind == "dir" || kind == "directory" {
		return true
	}
	if kind == "file" || kind == "video" || kind == "subtitle" {
		return false
	}
	if fc, exists := row["fc"]; exists && fc != nil {
		if _, isBool := fc.(bool); !isBool {
			s := strings.TrimSpace(mvclient.StringField(row, "fc"))
			if s == "0" {
				return true
			}
			if s == "1" {
				return false
			}
		}
	}
	if mvclient.StringField(row, "fid", "file_id") != "" {
		return false
	}
	if mvclient.StringField(row, "cid", "folder_id") != "" {
		ext := strings.ToLower(path.Ext(ItemName(row)))
		_, isVid := VideoExtensions[ext]
		_, isSub := SubtitleSidecarExtensions[ext]
		return !isVid && !isSub
	}
	return false
}

func ClassifyMediaKind(name string) string {
	ext := strings.ToLower(path.Ext(strings.TrimSpace(name)))
	if _, ok := VideoExtensions[ext]; ok {
		return "video"
	}
	if _, ok := SubtitleSidecarExtensions[ext]; ok {
		return "subtitle_sidecar"
	}
	if _, ok := MetadataSidecarExtensions[ext]; ok {
		return "metadata_sidecar"
	}
	return "other"
}

func ExtractSeasonAndEpisode(text string) (season int, hasSeason bool, episode int, hasEpisode bool) {
	if m := seasonEpRe.FindStringSubmatch(text); len(m) == 3 {
		s, _ := strconv.Atoi(m[1])
		e, _ := strconv.Atoi(m[2])
		return s, true, e, true
	}
	if m := xEpRe.FindStringSubmatch(text); len(m) == 3 {
		s, _ := strconv.Atoi(m[1])
		e, _ := strconv.Atoi(m[2])
		return s, true, e, true
	}
	s, hs := ExtractSeasonOnly(text)
	if m := cnEpRe.FindStringSubmatch(text); len(m) == 2 {
		e, _ := strconv.Atoi(m[1])
		return s, hs, e, true
	}
	if m := epOnlyRe.FindStringSubmatch(text); len(m) == 2 {
		e, _ := strconv.Atoi(m[1])
		return s, hs, e, true
	}
	if m := bracketEpRe.FindStringSubmatch(text); len(m) == 2 {
		e, _ := strconv.Atoi(m[1])
		if e >= 1 && e <= 999 {
			return s, hs, e, true
		}
	}
	return s, hs, 0, false
}

func parseCNSeasonNum(token string) (int, bool) {
	if n, err := strconv.Atoi(token); err == nil {
		return n, true
	}
	runes := []rune(token)
	if len(runes) == 1 {
		if n, ok := cnDigitMap[runes[0]]; ok {
			return n, true
		}
	}
	if len(runes) == 2 && runes[0] == '十' {
		if n, ok := cnDigitMap[runes[1]]; ok {
			return 10 + n, true
		}
	}
	return 0, false
}

func ExtractExplicitSeasons(text string) map[int]struct{} {
	found := make(map[int]struct{})
	for _, m := range seasonRangeRe.FindAllStringSubmatch(text, -1) {
		lo, _ := strconv.Atoi(m[1])
		hi, _ := strconv.Atoi(m[2])
		if lo >= 1 && lo <= hi && hi <= 50 {
			for i := lo; i <= hi; i++ {
				found[i] = struct{}{}
			}
		}
	}
	for _, m := range cnSeasonRangeRe.FindAllStringSubmatch(text, -1) {
		lo, _ := strconv.Atoi(m[1])
		hi, _ := strconv.Atoi(m[2])
		if lo >= 1 && lo <= hi && hi <= 50 {
			for i := lo; i <= hi; i++ {
				found[i] = struct{}{}
			}
		}
	}
	for _, m := range seasonOnlyRe.FindAllStringSubmatch(text, -1) {
		n, _ := strconv.Atoi(m[1])
		found[n] = struct{}{}
	}
	for _, m := range cnSeasonRe.FindAllStringSubmatch(text, -1) {
		if n, ok := parseCNSeasonNum(m[1]); ok {
			found[n] = struct{}{}
		}
	}
	return found
}

func ExtractSeasonOnly(text string) (int, bool) {
	seasons := ExtractExplicitSeasons(text)
	if len(seasons) == 1 {
		for s := range seasons {
			return s, true
		}
	}
	return 0, false
}

func TextConflictsWithSeason(text string, targetSeason int) bool {
	if targetSeason <= 0 {
		return false
	}
	seasons := ExtractExplicitSeasons(text)
	if len(seasons) == 0 {
		return false
	}
	if _, ok := seasons[targetSeason]; ok {
		return false
	}
	if multiSeasonHintRe.MatchString(text) && len(seasons) > 1 {
		return false
	}
	return true
}

func normalizeMatchText(text string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(text) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func titleMatches(candTitle string, expectedTitles []string) bool {
	normCand := normalizeMatchText(candTitle)
	if normCand == "" {
		return false
	}
	for _, exp := range expectedTitles {
		normExp := normalizeMatchText(exp)
		if normExp != "" && (strings.Contains(normCand, normExp) || strings.Contains(normExp, normCand)) {
			return true
		}
	}
	return false
}

func qualityScore(text string) int {
	lowered := strings.ToLower(text)
	best := 0
	for _, q := range qualityScores {
		if strings.Contains(lowered, q.token) && q.score > best {
			best = q.score
		}
	}
	return best
}

func BuildSearchKeywords(title, originalTitle, year, mediaKind string, season int) []string {
	var candidates []string
	ct := strings.TrimSpace(title)
	co := strings.TrimSpace(originalTitle)
	cy := strings.TrimSpace(year)

	if ct != "" {
		if mediaKind == "tv" && season > 1 {
			candidates = append(candidates, ct+" 第"+strconv.Itoa(season)+"季")
			candidates = append(candidates, ct+" S"+twoDigit(season))
		}
		candidates = append(candidates, ct)
		if cy != "" {
			candidates = append(candidates, ct+" "+cy)
		}
	}
	if co != "" && !strings.EqualFold(co, ct) {
		if mediaKind == "tv" && season > 1 {
			candidates = append(candidates, co+" S"+twoDigit(season))
		}
		if cy != "" {
			candidates = append(candidates, co+" "+cy)
		}
		candidates = append(candidates, co)
	}

	seen := make(map[string]struct{}, len(candidates))
	var out []string
	for _, kw := range candidates {
		k := strings.ToLower(kw)
		if kw != "" {
			if _, ok := seen[k]; !ok {
				seen[k] = struct{}{}
				out = append(out, kw)
			}
		}
	}
	return out
}

func twoDigit(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}

func pickDrillFolder(folders []map[string]any, mediaKind string, targetSeason int) map[string]any {
	if len(folders) == 0 {
		return nil
	}
	if mediaKind == "tv" && targetSeason > 0 {
		for _, f := range folders {
			seasons := ExtractExplicitSeasons(ItemName(f))
			if _, ok := seasons[targetSeason]; ok {
				return f
			}
		}
	}
	if len(folders) == 1 {
		sole := folders[0]
		if mediaKind == "tv" && targetSeason > 0 && TextConflictsWithSeason(ItemName(sole), targetSeason) {
			return nil
		}
		return sole
	}
	return nil
}

type evalBrowseResult struct {
	OK            bool
	FileIDs       []string
	Episodes      []int
	VideoCount    int
	SubtitleCount int
	MetadataCount int
	Reason        string
}

func evaluateBrowseItems(items []map[string]any, mediaKind string, targetSeason, expectedEpisodes int, inheritedSeason int, hasInheritedSeason bool) evalBrowseResult {
	var videos []map[string]any
	var subtitles []map[string]any
	metaCount := 0

	for _, row := range items {
		if ItemIsFolder(row) {
			continue
		}
		switch ClassifyMediaKind(ItemName(row)) {
		case "video":
			videos = append(videos, row)
		case "subtitle_sidecar":
			subtitles = append(subtitles, row)
		case "metadata_sidecar":
			metaCount++
		}
	}

	if len(videos) == 0 {
		return evalBrowseResult{SubtitleCount: len(subtitles), MetadataCount: metaCount, Reason: "no_video_files"}
	}

	if mediaKind == "movie" {
		if len(videos) > 1 {
			sort.SliceStable(videos, func(i, j int) bool {
				return mvclient.RowSize(videos[i]) > mvclient.RowSize(videos[j])
			})
			videos = videos[:1]
		}
		selected := append(videos, subtitles...)
		var fids []string
		for _, r := range selected {
			if id := ItemFileID(r); id != "" {
				fids = append(fids, id)
			}
		}
		if len(fids) == 0 {
			return evalBrowseResult{VideoCount: len(videos), SubtitleCount: len(subtitles), MetadataCount: metaCount, Reason: "missing_file_ids"}
		}
		return evalBrowseResult{OK: true, FileIDs: fids, Episodes: []int{1}, VideoCount: len(videos), SubtitleCount: len(subtitles), MetadataCount: metaCount, Reason: "ok"}
	}

	if hasInheritedSeason && targetSeason > 0 && inheritedSeason != targetSeason {
		return evalBrowseResult{SubtitleCount: len(subtitles), MetadataCount: metaCount, Reason: "wrong_season"}
	}

	var matchedVideos []map[string]any
	episodesFound := make(map[int]struct{})
	wrongSeasonCount := 0
	for _, row := range videos {
		sn, hasSn, ep, hasEp := ExtractSeasonAndEpisode(ItemName(row))
		effSeason, hasEffSeason := sn, hasSn
		if !hasEffSeason && hasInheritedSeason {
			effSeason, hasEffSeason = inheritedSeason, true
		}
		if hasEffSeason && targetSeason > 0 && effSeason != targetSeason {
			wrongSeasonCount++
			continue
		}
		if hasEp && ep > 0 {
			matchedVideos = append(matchedVideos, row)
			episodesFound[ep] = struct{}{}
		}
	}

	if wrongSeasonCount > 0 && len(matchedVideos) == 0 {
		return evalBrowseResult{SubtitleCount: len(subtitles), MetadataCount: metaCount, Reason: "wrong_season"}
	}
	if len(matchedVideos) == 0 || len(episodesFound) == 0 {
		return evalBrowseResult{SubtitleCount: len(subtitles), MetadataCount: metaCount, Reason: "episodes_unrecognized"}
	}

	sortedEps := make([]int, 0, len(episodesFound))
	for ep := range episodesFound {
		sortedEps = append(sortedEps, ep)
	}
	sort.Ints(sortedEps)

	if expectedEpisodes > 0 {
		for e := 1; e <= expectedEpisodes; e++ {
			if _, ok := episodesFound[e]; !ok {
				return evalBrowseResult{Episodes: sortedEps, VideoCount: len(matchedVideos), SubtitleCount: len(subtitles), MetadataCount: metaCount, Reason: "episodes_incomplete"}
			}
		}
		bestByEp := make(map[int]map[string]any)
		for _, r := range matchedVideos {
			_, _, ep, hasEp := ExtractSeasonAndEpisode(ItemName(r))
			if !hasEp || ep < 1 || ep > expectedEpisodes {
				continue
			}
			prev, exists := bestByEp[ep]
			if !exists || mvclient.RowSize(r) > mvclient.RowSize(prev) {
				bestByEp[ep] = r
			}
		}
		sortedEps = make([]int, 0, len(bestByEp))
		for ep := range bestByEp {
			sortedEps = append(sortedEps, ep)
		}
		sort.Ints(sortedEps)
		matchedVideos = make([]map[string]any, 0, len(sortedEps))
		for _, ep := range sortedEps {
			matchedVideos = append(matchedVideos, bestByEp[ep])
		}
	} else {
		if sortedEps[0] != 1 || len(sortedEps) != sortedEps[len(sortedEps)-1] {
			return evalBrowseResult{Episodes: sortedEps, VideoCount: len(matchedVideos), SubtitleCount: len(subtitles), MetadataCount: metaCount, Reason: "episode_gap_detected"}
		}
	}

	selected := append(matchedVideos, subtitles...)
	var fids []string
	for _, r := range selected {
		if id := ItemFileID(r); id != "" {
			fids = append(fids, id)
		}
	}
	if len(fids) < len(matchedVideos) {
		return evalBrowseResult{Episodes: sortedEps, VideoCount: len(matchedVideos), SubtitleCount: len(subtitles), MetadataCount: metaCount, Reason: "missing_file_ids"}
	}
	return evalBrowseResult{
		OK:            true,
		FileIDs:       fids,
		Episodes:      sortedEps,
		VideoCount:    len(matchedVideos),
		SubtitleCount: len(subtitles),
		MetadataCount: metaCount,
		Reason:        "ok",
	}
}

type scoredPlan struct {
	seq  int
	plan SelectedSharePlan
}

// SelectShareCandidates searches MV3, parses & drills down into candidate 115 shares,
// validates season/episode coverage, excludes metadata sidecars, and returns top-K plans.
func SelectShareCandidates(ctx context.Context, client SearchClient, opts SelectOptions) ([]SelectedSharePlan, []map[string]any, error) {
	mediaKind := opts.MediaKind
	if mediaKind == "" {
		mediaKind = "tv"
	}
	targetPlans := opts.MaxPlans
	if targetPlans < 1 {
		targetPlans = 3
	}
	maxCand := opts.MaxCandidates
	if maxCand < 1 {
		maxCand = 8
	}
	maxDrill := opts.MaxDrillDepth
	if maxDrill < 1 {
		maxDrill = 3
	}

	keywords := BuildSearchKeywords(opts.Title, opts.OriginalTitle, opts.Year, mediaKind, opts.Season)
	var expectedTitles []string
	if strings.TrimSpace(opts.Title) != "" {
		expectedTitles = append(expectedTitles, opts.Title)
	}
	if strings.TrimSpace(opts.OriginalTitle) != "" {
		expectedTitles = append(expectedTitles, opts.OriginalTitle)
	}

	var diagnostics []map[string]any
	plansByShare := make(map[string]scoredPlan)
	planSeq := 0
	bestScore := -1
	inspectedShares := make(map[string]struct{})
	candidatesChecked := 0
	var lastClientErr error

	for _, kw := range keywords {
		if candidatesChecked >= maxCand {
			break
		}
		searchRes, err := client.SearchResources(ctx, kw, opts.Channels, opts.Engines)
		if err != nil {
			lastClientErr = err
			diagnostics = append(diagnostics, map[string]any{"keyword": kw, "stage": "search", "reason": "search_error"})
			continue
		}
		if !searchRes.OK {
			diagnostics = append(diagnostics, map[string]any{"keyword": kw, "stage": "search", "reason": "search_failed"})
			continue
		}

		for _, rawItem := range searchRes.Items {
			if candidatesChecked >= maxCand {
				break
			}
			candTitle := strings.TrimSpace(mvclient.StringField(rawItem, "title", "name", "resource_name"))
			if nr, ok := rawItem["needs_resolve"].(bool); ok && nr {
				diagnostics = append(diagnostics, map[string]any{"keyword": kw, "title_hash": redaction.ShortHash(candTitle), "stage": "filter", "reason": "needs_resolve"})
				continue
			}
			driveRaw := strings.TrimSpace(mvclient.StringField(rawItem, "drive_type", "pan_type"))
			if driveRaw != "" && !strings.Contains(strings.ToLower(driveRaw), "115") {
				diagnostics = append(diagnostics, map[string]any{"keyword": kw, "title_hash": redaction.ShortHash(candTitle), "stage": "filter", "reason": "non_115_drive"})
				continue
			}
			if len(expectedTitles) > 0 && candTitle != "" && !titleMatches(candTitle, expectedTitles) {
				diagnostics = append(diagnostics, map[string]any{"keyword": kw, "title_hash": redaction.ShortHash(candTitle), "stage": "filter", "reason": "title_mismatch"})
				continue
			}
			if mediaKind == "tv" && opts.Season > 0 && candTitle != "" && TextConflictsWithSeason(candTitle, opts.Season) {
				diagnostics = append(diagnostics, map[string]any{"keyword": kw, "title_hash": redaction.ShortHash(candTitle), "stage": "filter", "reason": "wrong_season_title"})
				continue
			}

			shareURL := strings.TrimSpace(mvclient.StringField(rawItem, "share_url", "share_link", "url", "link"))
			rawShareCode := strings.TrimSpace(mvclient.StringField(rawItem, "share_code", "shareId", "share_id"))
			shareCode := rawShareCode
			explicitRecCode := strings.TrimSpace(mvclient.StringField(rawItem, "receive_code", "receiveCode", "password", "pwd"))
			receiveCode := explicitRecCode
			receiveCodeInferred := false

			dedupInput := shareURL
			if dedupInput == "" {
				dedupInput = shareCode
			}
			dedupKey := redaction.ShortHash(dedupInput)
			if dedupKey == "" {
				continue
			}
			if _, dup := inspectedShares[dedupKey]; dup {
				continue
			}
			inspectedShares[dedupKey] = struct{}{}
			candidatesChecked++

			if shareURL != "" {
				parsed, err := client.ParseShare(ctx, shareURL, explicitRecCode)
				if err != nil {
					lastClientErr = err
					diagnostics = append(diagnostics, map[string]any{"keyword": kw, "share_hash": dedupKey, "stage": "parse", "reason": "client_error"})
					continue
				}
				parsedSC := ""
				if parsed.OK {
					parsedSC = strings.TrimSpace(parsed.ShareCode)
				}
				if parsedSC != "" {
					shareCode = parsedSC
					parsedRC := strings.TrimSpace(parsed.ReceiveCode)
					if parsedRC != "" {
						receiveCode = parsedRC
					} else {
						receiveCode = explicitRecCode
					}
					if receiveCode == "" && rawShareCode != "" && rawShareCode != parsedSC && fourCharRecCodeRe.MatchString(rawShareCode) {
						receiveCode = rawShareCode
						receiveCodeInferred = true
					}
				} else if len(rawShareCode) >= minDirectShareIDLen {
					shareCode = rawShareCode
				} else {
					diagnostics = append(diagnostics, map[string]any{"keyword": kw, "share_hash": dedupKey, "stage": "parse", "reason": "parse_failed"})
					continue
				}
			}

			if shareCode == "" {
				diagnostics = append(diagnostics, map[string]any{"keyword": kw, "share_hash": dedupKey, "stage": "parse", "reason": "no_share_code"})
				continue
			}

			cid := ""
			inheritedSeason, hasInherited := 0, false
			if mediaKind == "tv" {
				inheritedSeason, hasInherited = ExtractSeasonOnly(candTitle)
			}
			var matched *evalBrowseResult
			usedCID := ""
			lastReason := "empty_share"

			for depth := 0; depth <= maxDrill; depth++ {
				browseRes, err := client.BrowseShare(ctx, shareCode, receiveCode, cid, 1150)
				if err != nil {
					lastClientErr = err
					lastReason = "client_error"
					break
				}
				if !browseRes.OK {
					lastReason = "browse_failed"
					break
				}
				ev := evaluateBrowseItems(browseRes.Items, mediaKind, opts.Season, opts.ExpectedEpisodes, inheritedSeason, hasInherited)
				if ev.OK {
					matched = &ev
					usedCID = cid
					break
				}
				lastReason = ev.Reason
				var folders []map[string]any
				for _, r := range browseRes.Items {
					if ItemIsFolder(r) {
						folders = append(folders, r)
					}
				}
				nextFolder := pickDrillFolder(folders, mediaKind, opts.Season)
				if nextFolder == nil {
					break
				}
				nextCID := ItemFileID(nextFolder)
				if nextCID == "" || nextCID == cid {
					break
				}
				if fs, ok := ExtractSeasonOnly(ItemName(nextFolder)); ok {
					inheritedSeason, hasInherited = fs, true
				}
				cid = nextCID
			}

			if matched == nil {
				diagnostics = append(diagnostics, map[string]any{"keyword": kw, "share_hash": dedupKey, "stage": "browse", "reason": lastReason})
				continue
			}

			score := 100 + qualityScore(candTitle)
			if mediaKind == "tv" && opts.Season > 0 {
				if cs, ok := ExtractSeasonOnly(candTitle); ok && cs == opts.Season {
					score += 20
				}
			}
			if matched.SubtitleCount > 0 {
				score += 5
			}
			hashInput := candTitle
			if hashInput == "" {
				hashInput = shareCode
			}
			plan := SelectedSharePlan{
				Title:                 candTitle,
				TitleHash:             redaction.ShortHash(hashInput),
				ShareCode:             shareCode,
				ReceiveCode:           receiveCode,
				BrowseCID:             usedCID,
				FileIDs:               matched.FileIDs,
				VideoCount:            matched.VideoCount,
				SubtitleSidecarCount:  matched.SubtitleCount,
				ExcludedMetadataCount: matched.MetadataCount,
				Episodes:              matched.Episodes,
				Score:                 score,
				MatchedKeyword:        kw,
				ReceiveCodeInferred:   receiveCodeInferred,
			}

			prev, exists := plansByShare[shareCode]
			if !exists || plan.Score > prev.plan.Score {
				plansByShare[shareCode] = scoredPlan{seq: planSeq, plan: plan}
			}
			planSeq++
			if score > bestScore {
				bestScore = score
			}
		}

		if bestScore >= 135 && len(plansByShare) >= targetPlans {
			break
		}
	}

	if len(plansByShare) == 0 && lastClientErr != nil {
		return nil, diagnostics, lastClientErr
	}

	ordered := make([]scoredPlan, 0, len(plansByShare))
	for _, sp := range plansByShare {
		ordered = append(ordered, sp)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].plan.Score != ordered[j].plan.Score {
			return ordered[i].plan.Score > ordered[j].plan.Score
		}
		return ordered[i].seq < ordered[j].seq
	})

	limit := targetPlans
	if len(ordered) < limit {
		limit = len(ordered)
	}
	result := make([]SelectedSharePlan, 0, limit)
	for i := 0; i < limit; i++ {
		result = append(result, ordered[i].plan)
	}
	return result, diagnostics, nil
}
