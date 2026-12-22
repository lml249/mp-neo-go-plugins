package tmdb

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/redaction"
)

type SeasonInfo struct {
	SeasonNumber int    `json:"season_number"`
	EpisodeCount int    `json:"episode_count"`
	AirDate      string `json:"air_date"`
	Name         string `json:"name,omitempty"`
}

type NextEpisode struct {
	SeasonNumber  int    `json:"season_number"`
	EpisodeNumber int    `json:"episode_number"`
	AirDate       string `json:"air_date,omitempty"`
}

type MediaInfo struct {
	TMDBID           int          `json:"id"`
	Type             string       `json:"type,omitempty"`
	Title            string       `json:"title,omitempty"`
	Name             string       `json:"name,omitempty"`
	OriginalTitle    string       `json:"original_title,omitempty"`
	OriginalName     string       `json:"original_name,omitempty"`
	Status           string       `json:"status,omitempty"`
	FirstAirDate     string       `json:"first_air_date,omitempty"`
	LastAirDate      string       `json:"last_air_date,omitempty"`
	ReleaseDate      string       `json:"release_date,omitempty"`
	Year             string       `json:"year,omitempty"`
	NumberOfSeasons  int          `json:"number_of_seasons,omitempty"`
	NumberOfEpisodes int          `json:"number_of_episodes,omitempty"`
	NextEpisodeToAir *NextEpisode `json:"next_episode_to_air,omitempty"`
	Seasons          []SeasonInfo `json:"seasons,omitempty"`
}

func (m *MediaInfo) EffectiveTitle() string {
	if strings.TrimSpace(m.Title) != "" {
		return strings.TrimSpace(m.Title)
	}
	return strings.TrimSpace(m.Name)
}

func (m *MediaInfo) EffectiveOriginalTitle() string {
	if strings.TrimSpace(m.OriginalTitle) != "" {
		return strings.TrimSpace(m.OriginalTitle)
	}
	return strings.TrimSpace(m.OriginalName)
}

func (m *MediaInfo) EffectiveYear() string {
	if strings.TrimSpace(m.Year) != "" {
		return strings.TrimSpace(m.Year)
	}
	for _, d := range []string{m.FirstAirDate, m.ReleaseDate} {
		if len(d) >= 4 {
			return d[:4]
		}
	}
	return ""
}

type cacheEntry struct {
	info      *MediaInfo
	expiresAt time.Time
}

type Client struct {
	apiKey     string
	baseURL    string
	httpClient *http.Client
	ttl        time.Duration

	mu    sync.RWMutex
	cache map[string]cacheEntry
}

type Options struct {
	APIKey    string
	APIDomain string
	ProxyURL  string
	Timeout   time.Duration
	CacheTTL  time.Duration
	Transport http.RoundTripper
}

func NewClient(opts Options) *Client {
	domain := strings.TrimSpace(opts.APIDomain)
	if domain == "" {
		domain = "api.themoviedb.org"
	}
	baseURL := domain
	if !strings.HasPrefix(strings.ToLower(baseURL), "http://") && !strings.HasPrefix(strings.ToLower(baseURL), "https://") {
		baseURL = "https://" + baseURL
	}
	baseURL = strings.TrimRight(baseURL, "/")

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	ttl := opts.CacheTTL
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}

	transport := opts.Transport
	if transport == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		if proxyStr := strings.TrimSpace(opts.ProxyURL); proxyStr != "" {
			if parsed, err := url.Parse(proxyStr); err == nil {
				tr.Proxy = http.ProxyURL(parsed)
			}
		}
		transport = tr
	}

	return &Client{
		apiKey:  strings.TrimSpace(opts.APIKey),
		baseURL: baseURL,
		httpClient: &http.Client{
			Timeout:   timeout,
			Transport: transport,
		},
		ttl:   ttl,
		cache: make(map[string]cacheEntry),
	}
}

func (c *Client) Configured() bool {
	return c != nil && c.apiKey != ""
}

func (c *Client) FetchDetails(ctx context.Context, tmdbID int, mediaKind string) (*MediaInfo, error) {
	if c == nil || c.apiKey == "" {
		return nil, fmt.Errorf("tmdb_api_key_not_configured")
	}
	if tmdbID <= 0 {
		return nil, fmt.Errorf("invalid_tmdb_id")
	}
	kind := strings.ToLower(strings.TrimSpace(mediaKind))
	if kind != "movie" {
		kind = "tv"
	}

	cacheKey := fmt.Sprintf("%s:%d", kind, tmdbID)
	now := time.Now()
	c.mu.RLock()
	if entry, ok := c.cache[cacheKey]; ok && now.Before(entry.expiresAt) {
		c.mu.RUnlock()
		cp := *entry.info
		return &cp, nil
	}
	c.mu.RUnlock()

	endpoint := fmt.Sprintf("%s/3/%s/%d", c.baseURL, kind, tmdbID)
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("tmdb url error: %s", redaction.Error(err, 200, c.apiKey))
	}
	q := u.Query()
	q.Set("language", "zh-CN")
	useBearer := strings.Count(c.apiKey, ".") == 2 && len(c.apiKey) > 40
	if !useBearer {
		q.Set("api_key", c.apiKey)
	}
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("tmdb request build error: %s", redaction.Error(err, 200, c.apiKey))
	}
	req.Header.Set("Accept", "application/json")
	if useBearer {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tmdb request failed: %s", redaction.Error(err, 200, c.apiKey))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return nil, fmt.Errorf("tmdb read failed: %s", redaction.Error(err, 200, c.apiKey))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("tmdb http %d", resp.StatusCode)
	}

	var info MediaInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, fmt.Errorf("tmdb json parse failed: %s", redaction.Error(err, 200, c.apiKey))
	}
	info.Type = kind
	if info.TMDBID == 0 {
		info.TMDBID = tmdbID
	}
	info.Year = info.EffectiveYear()

	c.mu.Lock()
	c.cache[cacheKey] = cacheEntry{
		info:      &info,
		expiresAt: time.Now().Add(c.ttl),
	}
	c.mu.Unlock()

	cp := info
	return &cp, nil
}
