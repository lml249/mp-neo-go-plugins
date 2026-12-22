package subgate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/redaction"
)

var (
	chineseLanguageCodes = map[string]struct{}{
		"chi": {}, "zh": {}, "zho": {}, "zhs": {}, "zht": {}, "chs": {}, "cht": {}, "cmn": {}, "yue": {},
		"zh-cn": {}, "zh-hans": {}, "zh-sg": {}, "zh-my": {}, "zh-tw": {}, "zh-hant": {}, "zh-hk": {}, "zh-mo": {},
	}
	nonChineseLanguageCodes = map[string]struct{}{
		"jpn": {}, "ja": {}, "kor": {}, "ko": {}, "eng": {}, "en": {}, "fra": {}, "fre": {}, "fr": {},
		"deu": {}, "ger": {}, "de": {}, "spa": {}, "es": {}, "rus": {}, "ru": {}, "ita": {}, "it": {},
		"por": {}, "pt": {}, "tha": {}, "th": {}, "vie": {}, "vi": {}, "ind": {}, "id": {}, "ara": {},
		"ar": {}, "hin": {}, "hi": {}, "nld": {}, "dut": {}, "nl": {}, "pol": {}, "pl": {},
	}
	chineseTextMarkers = []string{
		"中文", "中字", "简体", "簡體", "简中", "簡中", "繁体", "繁體", "繁中",
		"国语", "國語", "普通话", "普通話", "粤语", "粵語", "华语", "華語",
		"中英", "简英", "繁英", "简日", "繁日", "中日", "简繁", "中韩",
		"chinese", "simplified", "traditional", "mandarin", "cantonese",
	}
	explicitForeignMarkers = []string{
		"日本語", "日本语", "日语", "日語", "日文", "japanese", "korean", "한국어",
	}
	chineseWordTokenRe = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\]()【】/])(chs|cht|zhs|zht|sc|tc)(?:$|[\s._\-\[\]()【】/])`)
	kanaOrHangulRe     = regexp.MustCompile(`[\x{3040}-\x{30ff}\x{ac00}-\x{d7af}]`)
	nonLangCharRe      = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)
)

type Stream struct {
	Index        int    `json:"index"`
	CodecType    string `json:"codec_type"`
	CodecName    string `json:"codec_name"`
	Language     string `json:"language"`
	Title        string `json:"title"`
	HandlerName  string `json:"handler_name"`
	ChineseMatch bool   `json:"chinese_match"`
}

type ProbeOutput struct {
	OK              bool
	Error           string
	SubtitleStreams []Stream
	AudioStreams    []Stream
}

type ProbeTarget struct {
	Name     string
	Episode  int
	ProbeURL string
}

type ProbeRunner func(ctx context.Context, probeTool, targetURL string, timeout time.Duration) ProbeOutput

type ItemResult struct {
	Name                       string   `json:"name"`
	Episode                    int      `json:"episode"`
	OK                         bool     `json:"ok"`
	HasChineseEmbeddedSubtitle bool     `json:"has_chinese_embedded_subtitle"`
	HasChineseAudio            bool     `json:"has_chinese_audio"`
	SubtitleStreamCount        int      `json:"subtitle_stream_count"`
	AudioStreamCount           int      `json:"audio_stream_count"`
	Blockers                   []string `json:"blockers"`
	Warnings                   []string `json:"warnings"`
}

type GateResult struct {
	OK                      bool         `json:"ok"`
	Policy                  string       `json:"policy"`
	ProbeToolFound          bool         `json:"probe_tool_found"`
	TargetCount             int          `json:"target_count"`
	PassedCount             int          `json:"passed_count"`
	FailedCount             int          `json:"failed_count"`
	ExemptChineseAudioCount int          `json:"exempt_chinese_audio_count"`
	Items                   []ItemResult `json:"items"`
	Blockers                []string     `json:"blockers"`
	Warnings                []string     `json:"warnings"`
}

type Options struct {
	Policy      string
	ProbeBinary string
	Timeout     time.Duration
	MaxWorkers  int
	ProbeRunner ProbeRunner
}

func NormalizePolicy(policy string) string {
	val := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(policy)), "_", "-")
	if val == "" || val == "auto" || val == "default" {
		return "auto"
	}
	if val == "require" || val == "strict" || val == "required" {
		return "required"
	}
	return "required"
}

func normalizeLang(value string) string {
	cleaned := strings.Trim(nonLangCharRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(value)), "-"), "-")
	switch cleaned {
	case "cn":
		return "zh-cn"
	case "sc":
		return "chs"
	case "tc":
		return "cht"
	case "zh-hans-cn":
		return "zh-hans"
	case "zh-hant-tw":
		return "zh-hant"
	default:
		return cleaned
	}
}

func langIsExplicitNonChinese(lang string) bool {
	if lang == "" || lang == "und" || lang == "unk" || lang == "unknown" || lang == "mul" || lang == "zxx" {
		return false
	}
	if _, ok := nonChineseLanguageCodes[lang]; ok {
		return true
	}
	if idx := strings.Index(lang, "-"); idx > 0 {
		_, ok := nonChineseLanguageCodes[lang[:idx]]
		return ok
	}
	return false
}

func StreamIsChinese(s Stream) bool {
	lang := normalizeLang(s.Language)
	if _, ok := chineseLanguageCodes[lang]; ok || strings.HasPrefix(lang, "zh-") {
		return true
	}
	titleAndHandler := s.Title + " " + s.HandlerName
	haystack := strings.ToLower(titleAndHandler)
	for _, m := range chineseTextMarkers {
		if strings.Contains(haystack, strings.ToLower(m)) {
			return true
		}
	}
	if chineseWordTokenRe.MatchString(titleAndHandler) {
		return true
	}
	if langIsExplicitNonChinese(lang) {
		return false
	}
	if kanaOrHangulRe.MatchString(titleAndHandler) {
		return false
	}
	for _, m := range explicitForeignMarkers {
		if strings.Contains(haystack, strings.ToLower(m)) {
			return false
		}
	}
	return false
}

func ResolveProbeBinary(probeBinary string, customRunner ProbeRunner) string {
	if customRunner != nil {
		if strings.TrimSpace(probeBinary) != "" {
			return strings.TrimSpace(probeBinary)
		}
		return "ffprobe"
	}
	candidates := []string{
		strings.TrimSpace(probeBinary),
		strings.TrimSpace(os.Getenv("MP_PLUGIN_BIN_FFPROBE")),
		"ffprobe",
	}
	for _, cand := range candidates {
		if cand == "" {
			continue
		}
		if p, err := exec.LookPath(cand); err == nil {
			return p
		}
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			return cand
		}
	}
	return ""
}

type ffprobeJSON struct {
	Streams []struct {
		Index     int               `json:"index"`
		CodecType string            `json:"codec_type"`
		CodecName string            `json:"codec_name"`
		Tags      map[string]string `json:"tags"`
	} `json:"streams"`
}

func ParseFFprobeJSON(raw []byte) (subs []Stream, audios []Stream, err error) {
	var parsed ffprobeJSON
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, nil, err
	}
	for _, s := range parsed.Streams {
		ct := strings.ToLower(strings.TrimSpace(s.CodecType))
		entry := Stream{
			Index:       s.Index,
			CodecType:   ct,
			CodecName:   s.CodecName,
			Language:    tagValue(s.Tags, "language"),
			Title:       tagValue(s.Tags, "title"),
			HandlerName: tagValue(s.Tags, "handler_name"),
		}
		entry.ChineseMatch = StreamIsChinese(entry)
		switch ct {
		case "subtitle":
			subs = append(subs, entry)
		case "audio":
			audios = append(audios, entry)
		}
	}
	return subs, audios, nil
}

func tagValue(tags map[string]string, key string) string {
	if tags == nil {
		return ""
	}
	if v, ok := tags[key]; ok {
		return v
	}
	for k, v := range tags {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

func runFFprobe(ctx context.Context, probeTool, targetURL string, timeout time.Duration) ProbeOutput {
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(
		runCtx,
		probeTool,
		"-v", "error",
		"-show_entries", "stream=index,codec_type,codec_name:stream_tags=language,title,handler_name",
		"-of", "json",
		targetURL,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if runCtx.Err() == context.DeadlineExceeded {
		return ProbeOutput{OK: false, Error: "ffprobe_timeout"}
	}
	if err != nil {
		errText := strings.TrimSpace(stderr.String())
		if errText == "" {
			errText = err.Error()
		}
		return ProbeOutput{OK: false, Error: redaction.Text(errText, 200, targetURL)}
	}
	subs, audios, parseErr := ParseFFprobeJSON(stdout.Bytes())
	if parseErr != nil {
		return ProbeOutput{OK: false, Error: "ffprobe_json_parse_failed"}
	}
	return ProbeOutput{OK: true, SubtitleStreams: subs, AudioStreams: audios}
}

func probeSingleTarget(ctx context.Context, t ProbeTarget, probeTool string, timeout time.Duration, policy string, runner ProbeRunner) ItemResult {
	var blockers, warnings []string
	var subs, audios []Stream

	if strings.TrimSpace(t.ProbeURL) == "" {
		blockers = append(blockers, "probe_target_missing")
	} else if probeTool == "" {
		blockers = append(blockers, "ffprobe_missing")
	} else {
		var out ProbeOutput
		if runner != nil {
			out = runner(ctx, probeTool, t.ProbeURL, timeout)
		} else {
			out = runFFprobe(ctx, probeTool, t.ProbeURL, timeout)
		}
		if !out.OK {
			blockers = append(blockers, "probe_failed")
			errMsg := out.Error
			if errMsg == "" {
				errMsg = "probe_error"
			}
			warnings = append(warnings, fmt.Sprintf("probe_failed:%s:%s", t.Name, redaction.Text(errMsg, 200, t.ProbeURL)))
		} else {
			subs = out.SubtitleStreams
			audios = out.AudioStreams
			zhSubCnt := countChinese(subs)
			zhAudCnt := countChinese(audios)
			if zhSubCnt == 0 {
				if policy == "auto" && zhAudCnt > 0 {
					warnings = append(warnings, "chinese_audio_exempt_missing_embedded_zh_sub")
				} else {
					blockers = append(blockers, "embedded_chinese_subtitle_missing")
				}
			}
		}
	}

	zhSubCnt := countChinese(subs)
	zhAudCnt := countChinese(audios)
	return ItemResult{
		Name:                       t.Name,
		Episode:                    t.Episode,
		OK:                         len(blockers) == 0,
		HasChineseEmbeddedSubtitle: zhSubCnt > 0,
		HasChineseAudio:            zhAudCnt > 0,
		SubtitleStreamCount:        len(subs),
		AudioStreamCount:           len(audios),
		Blockers:                   dedupeSorted(blockers),
		Warnings:                   dedupeSorted(warnings),
	}
}

func countChinese(streams []Stream) int {
	n := 0
	for _, s := range streams {
		if StreamIsChinese(s) {
			n++
		}
	}
	return n
}

// Evaluate verifies embedded Chinese subtitle gate for staged cloud videos.
// External sidecar subtitles never satisfy this gate; raw probe URLs are never persisted or returned.
func Evaluate(ctx context.Context, targets []ProbeTarget, opts Options) GateResult {
	policy := NormalizePolicy(opts.Policy)
	probeTool := ResolveProbeBinary(opts.ProbeBinary, opts.ProbeRunner)

	var blockers, warnings []string
	if len(targets) == 0 {
		blockers = append(blockers, "no_targets_to_probe")
	}
	if probeTool == "" {
		blockers = append(blockers, "ffprobe_missing")
	}
	if len(blockers) > 0 {
		return GateResult{
			OK:             false,
			Policy:         policy,
			ProbeToolFound: probeTool != "",
			TargetCount:    len(targets),
			FailedCount:    len(targets),
			Blockers:       dedupeSorted(blockers),
		}
	}

	workers := opts.MaxWorkers
	if workers <= 0 {
		workers = 2
	}
	if workers > len(targets) {
		workers = len(targets)
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 45 * time.Second
	}

	results := make([]ItemResult, len(targets))
	if workers == 1 {
		for i, t := range targets {
			results[i] = probeSingleTarget(ctx, t, probeTool, timeout, policy, opts.ProbeRunner)
		}
	} else {
		sem := make(chan struct{}, workers)
		var wg sync.WaitGroup
		for i, t := range targets {
			wg.Add(1)
			go func(idx int, target ProbeTarget) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				results[idx] = probeSingleTarget(ctx, target, probeTool, timeout, policy, opts.ProbeRunner)
			}(i, t)
		}
		wg.Wait()
	}

	passed := 0
	exempt := 0
	for _, r := range results {
		if r.OK {
			passed++
			if !r.HasChineseEmbeddedSubtitle && r.HasChineseAudio {
				exempt++
			}
		}
		blockers = append(blockers, r.Blockers...)
		warnings = append(warnings, r.Warnings...)
	}

	return GateResult{
		OK:                      len(blockers) == 0,
		Policy:                  policy,
		ProbeToolFound:          true,
		TargetCount:             len(results),
		PassedCount:             passed,
		FailedCount:             len(results) - passed,
		ExemptChineseAudioCount: exempt,
		Items:                   results,
		Blockers:                dedupeSorted(blockers),
		Warnings:                dedupeSorted(warnings),
	}
}

func dedupeSorted(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, s := range items {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
