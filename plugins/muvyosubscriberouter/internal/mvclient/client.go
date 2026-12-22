package mvclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/config"
	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/redaction"
)

type ClientError struct {
	Message  string
	Status   int
	Endpoint string
}

func (e *ClientError) Error() string {
	return e.Message
}

func newClientError(msg string, status int, endpoint string, secrets ...string) *ClientError {
	return &ClientError{
		Message:  redaction.Text(msg, 500, secrets...),
		Status:   status,
		Endpoint: endpoint,
	}
}

type Client struct {
	baseURL    string
	apiKey     string
	authScheme string
	timeout    time.Duration
	storage    string
	httpClient *http.Client
}

type Options struct {
	BaseURL    string
	APIKey     string
	AuthScheme string
	Timeout    time.Duration
	Storage    string
	HTTPClient *http.Client
}

func New(opts Options) (*Client, error) {
	scheme := strings.ToLower(strings.TrimSpace(opts.AuthScheme))
	if scheme == "" {
		scheme = "x-api-key"
	}
	if scheme != "x-api-key" && scheme != "bearer" {
		return nil, fmt.Errorf("unsupported auth_scheme: %s", scheme)
	}
	if strings.ContainsAny(opts.APIKey, "\r\n") {
		return nil, newClientError("invalid api_key: contains newline characters", 0, "")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	storage := strings.TrimSpace(opts.Storage)
	if storage == "" {
		storage = "115-default"
	}
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: timeout}
	}
	return &Client{
		baseURL:    strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/"),
		apiKey:     strings.TrimSpace(opts.APIKey),
		authScheme: scheme,
		timeout:    timeout,
		storage:    storage,
		httpClient: hc,
	}, nil
}

func (c *Client) APIKey() string {
	if c == nil {
		return ""
	}
	return c.apiKey
}

func (c *Client) secrets(extra ...string) []string {
	out := make([]string, 0, 1+len(extra))
	if c.apiKey != "" {
		out = append(out, c.apiKey)
	}
	for _, s := range extra {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

type rawResponse struct {
	OK         bool
	HTTPOK     bool
	APISuccess bool
	Status     int
	Parsed     any
	Payload    any
}

func (c *Client) requestJSON(ctx context.Context, method, reqPath string, payload any, timeout time.Duration, extraSecrets ...string) (*rawResponse, error) {
	if c.baseURL == "" {
		return nil, newClientError("mv3 base_url is not configured", 0, reqPath)
	}
	fullURL := c.baseURL
	if strings.HasPrefix(reqPath, "/") {
		fullURL += reqPath
	} else {
		fullURL += "/" + reqPath
	}

	var bodyReader io.Reader
	hasJSON := payload != nil
	if hasJSON {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, newClientError("marshal payload failed", 0, reqPath)
		}
		bodyReader = bytes.NewReader(b)
	}

	if timeout <= 0 {
		timeout = c.timeout
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, method, fullURL, bodyReader)
	if err != nil {
		return nil, newClientError(
			fmt.Sprintf("request build failed for %s %s: %v", method, reqPath, err),
			0, reqPath, c.secrets(extraSecrets...)...,
		)
	}
	req.Header.Set("Accept", "application/json")
	if hasJSON {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.apiKey != "" {
		if c.authScheme == "bearer" {
			req.Header.Set("Authorization", "Bearer "+c.apiKey)
		} else {
			req.Header.Set("X-API-Key", c.apiKey)
		}
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, newClientError(
			fmt.Sprintf("request failed for %s %s: %s", method, reqPath, redaction.Error(err, 300, c.secrets(extraSecrets...)...)),
			0, reqPath, c.secrets(extraSecrets...)...,
		)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return nil, newClientError(
			fmt.Sprintf("read failed for %s %s: %s", method, reqPath, redaction.Error(err, 300, c.secrets(extraSecrets...)...)),
			resp.StatusCode, reqPath, c.secrets(extraSecrets...)...,
		)
	}

	parsed := parseJSON(raw)
	httpOK := resp.StatusCode >= 200 && resp.StatusCode < 300
	apiOK := apiSuccess(parsed)
	return &rawResponse{
		OK:         httpOK && apiOK,
		HTTPOK:     httpOK,
		APISuccess: apiOK,
		Status:     resp.StatusCode,
		Parsed:     parsed,
		Payload:    unwrapPayload(parsed),
	}, nil
}

func parseJSON(raw []byte) any {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return map[string]any{}
	}
	var out any
	if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
		return map[string]any{"raw": redaction.Text(trimmed, 300)}
	}
	return out
}

func apiSuccess(parsed any) bool {
	m, ok := parsed.(map[string]any)
	if !ok {
		return true
	}
	if v, exists := m["success"]; exists {
		return toBool(v)
	}
	if v, exists := m["ok"]; exists {
		return toBool(v)
	}
	if v, exists := m["code"]; exists {
		switch c := v.(type) {
		case float64:
			return c == 0 || c == 200
		case int:
			return c == 0 || c == 200
		case string:
			lc := strings.ToLower(strings.TrimSpace(c))
			return lc == "0" || lc == "200" || lc == "success" || lc == "ok"
		default:
			return false
		}
	}
	return true
}

func unwrapPayload(parsed any) any {
	m, ok := parsed.(map[string]any)
	if !ok {
		return parsed
	}
	for _, key := range []string{"data", "result", "payload"} {
		if v, exists := m[key]; exists && v != nil {
			return v
		}
	}
	return parsed
}

var nonResultArrayKeys = map[string]struct{}{
	"engine_details": {}, "engines": {}, "engine_stats": {}, "warnings": {},
	"errors": {}, "channels": {}, "facets": {}, "filters": {},
	"meta": {}, "metadata": {}, "diagnostics": {}, "stats": {}, "timings": {},
}

func extractRows(payload any) []map[string]any {
	if list, ok := payload.([]any); ok {
		return toDictSlice(list)
	}
	m, ok := payload.(map[string]any)
	if !ok {
		return nil
	}
	for _, key := range []string{"items", "files", "list", "results", "children", "data"} {
		if list, ok := m[key].([]any); ok {
			return toDictSlice(list)
		}
	}
	for _, key := range []string{"data", "result", "payload"} {
		if nested, ok := m[key].(map[string]any); ok {
			if rows := extractRows(nested); len(rows) > 0 {
				return rows
			}
		}
	}
	return nil
}

func extractSearchRows(payload any) []map[string]any {
	if list, ok := payload.([]any); ok {
		return toDictSlice(list)
	}
	m, ok := payload.(map[string]any)
	if !ok {
		return nil
	}
	for _, key := range []string{"items", "results", "list", "data"} {
		if list, ok := m[key].([]any); ok {
			return toDictSlice(list)
		}
	}
	for _, key := range []string{"data", "result", "payload"} {
		if nested, ok := m[key].(map[string]any); ok {
			if rows := extractSearchRows(nested); len(rows) > 0 {
				return rows
			}
		}
	}
	// Channel-keyed map fallback (excluding diagnostic metadata arrays)
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var merged []map[string]any
	for _, k := range keys {
		list, ok := m[k].([]any)
		if !ok {
			continue
		}
		if _, skip := nonResultArrayKeys[strings.ToLower(strings.TrimSpace(k))]; skip {
			continue
		}
		for _, item := range list {
			row, ok := item.(map[string]any)
			if !ok {
				continue
			}
			cp := make(map[string]any, len(row)+1)
			for rk, rv := range row {
				cp[rk] = rv
			}
			if StringField(cp, "channel") == "" {
				cp["channel"] = k
			}
			merged = append(merged, cp)
		}
	}
	return merged
}

func toDictSlice(list []any) []map[string]any {
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func StringField(row map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := row[k]; ok && v != nil {
			s := formatScalar(v)
			if s != "" {
				return s
			}
		}
	}
	return ""
}

func formatScalar(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case float64:
		if val == float64(int64(val)) {
			return strconv.FormatInt(int64(val), 10)
		}
		return strconv.FormatFloat(val, 'f', -1, 64)
	case int:
		return strconv.Itoa(val)
	case int64:
		return strconv.FormatInt(val, 10)
	case bool:
		return strconv.FormatBool(val)
	default:
		return fmt.Sprintf("%v", val)
	}
}

func toBool(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case float64:
		return b != 0
	case int:
		return b != 0
	case string:
		s := strings.ToLower(strings.TrimSpace(b))
		return s == "true" || s == "1" || s == "yes" || s == "ok"
	default:
		return false
	}
}

func shareURLTail(shareURL string) string {
	u, err := url.Parse(strings.TrimSpace(shareURL))
	if err != nil {
		return ""
	}
	p := strings.TrimRight(u.Path, "/")
	if p == "" {
		return ""
	}
	idx := strings.LastIndex(p, "/")
	tail := p[idx+1:]
	if len(tail) >= 4 {
		return tail
	}
	return ""
}

func extractErrorMessage(parsed any, secrets ...string) string {
	m, ok := parsed.(map[string]any)
	if !ok {
		return ""
	}
	for _, k := range []string{"message", "detail", "error", "msg", "error_msg"} {
		v, exists := m[k]
		if !exists || v == nil {
			continue
		}
		if s, ok := v.(string); ok {
			if strings.TrimSpace(s) != "" {
				return redaction.Text(s, 300, secrets...)
			}
			continue
		}
		sanitized := redaction.Data(v, secrets...)
		if b, err := json.Marshal(sanitized); err == nil {
			return redaction.Text(string(b), 300, secrets...)
		}
		return redaction.Text(fmt.Sprintf("%v", sanitized), 300, secrets...)
	}
	return ""
}

func rowName(row map[string]any) string {
	return StringField(row, "name", "fn", "file_name", "filename", "n", "title")
}

func rowFileID(row map[string]any) string {
	return StringField(row, "file_id", "fid", "cid", "id")
}

func rowIsNonFolder(row map[string]any) bool {
	if b, ok := row["is_dir"].(bool); ok {
		return !b
	}
	if b, ok := row["is_folder"].(bool); ok {
		return !b
	}
	kind := strings.ToLower(strings.TrimSpace(StringField(row, "type", "kind", "category")))
	if kind == "folder" || kind == "dir" || kind == "directory" {
		return false
	}
	if kind == "file" || kind == "video" || kind == "subtitle" {
		return true
	}
	if fc, exists := row["fc"]; exists && fc != nil {
		if _, isBool := fc.(bool); !isBool {
			s := strings.TrimSpace(formatScalar(fc))
			if s == "0" {
				return false
			}
			if s == "1" {
				return true
			}
		}
	}
	if StringField(row, "file_id") != "" {
		return true
	}
	if StringField(row, "fid") != "" {
		hasParent := StringField(row, "cid", "folder_id") != ""
		hasPC := StringField(row, "pc", "pickcode") != ""
		size := RowSize(row)
		ext := strings.ToLower(path.Ext(rowName(row)))
		if hasParent || hasPC || size > 0 || ext != "" {
			return true
		}
	}
	return false
}

func RowSize(row map[string]any) int64 {
	for _, k := range []string{"size", "s"} {
		if v, ok := row[k]; ok && v != nil {
			switch n := v.(type) {
			case float64:
				return int64(n)
			case int64:
				return n
			case int:
				return int64(n)
			case string:
				if parsed, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64); err == nil {
					return parsed
				}
			}
		}
	}
	return 0
}

func extractFolderID(value any) string {
	switch v := value.(type) {
	case map[string]any:
		if id := StringField(v, "cid", "file_id", "folder_id", "id"); id != "" {
			return id
		}
		if fid := StringField(v, "fid"); fid != "" && StringField(v, "pc", "pickcode") == "" {
			return fid
		}
		if paths, ok := v["paths"].([]any); ok && len(paths) > 0 {
			if id := extractFolderID(paths[len(paths)-1]); id != "" {
				return id
			}
		}
		for _, key := range []string{"data", "folder", "result"} {
			if id := extractFolderID(v[key]); id != "" {
				return id
			}
		}
	case []any:
		if len(v) > 0 {
			return extractFolderID(v[0])
		}
	}
	return ""
}

// Public API methods

type HealthResult struct {
	OK       bool   `json:"ok"`
	Endpoint string `json:"endpoint,omitempty"`
	Status   int    `json:"status,omitempty"`
	Error    string `json:"error,omitempty"`
}

func (c *Client) HealthCheck(ctx context.Context) HealthResult {
	var lastErr string
	probeTimeout := c.timeout
	if probeTimeout > 10*time.Second {
		probeTimeout = 10 * time.Second
	}
	for _, ep := range []string{"/api/v1/system/health", "/api/v1/config", "/api/v1/strm/config", "/openapi.json"} {
		res, err := c.requestJSON(ctx, http.MethodGet, ep, nil, probeTimeout)
		if err != nil {
			lastErr = err.Error()
			continue
		}
		if res.HTTPOK {
			return HealthResult{OK: true, Endpoint: ep, Status: res.Status}
		}
		lastErr = fmt.Sprintf("http %d on %s", res.Status, ep)
	}
	if lastErr == "" {
		lastErr = "unreachable"
	}
	return HealthResult{OK: false, Error: redaction.Text(lastErr, 300, c.apiKey)}
}

type SearchResult struct {
	OK          bool             `json:"ok"`
	Status      int              `json:"status"`
	Items       []map[string]any `json:"items"`
	ResultCount int              `json:"result_count"`
}

func (c *Client) SearchResources(ctx context.Context, keyword string, channels, engines []string) (SearchResult, error) {
	body := map[string]any{"keyword": strings.TrimSpace(keyword)}
	var cleanEngines []string
	for _, e := range engines {
		if t := strings.TrimSpace(e); t != "" {
			cleanEngines = append(cleanEngines, t)
		}
	}
	if len(cleanEngines) > 0 {
		body["engines"] = cleanEngines
	} else if len(channels) > 0 {
		var cleanChannels []string
		for _, ch := range channels {
			if t := strings.TrimSpace(ch); t != "" {
				cleanChannels = append(cleanChannels, t)
			}
		}
		if len(cleanChannels) > 0 {
			body["channels"] = cleanChannels
		}
	}
	res, err := c.requestJSON(ctx, http.MethodPost, "/api/v1/resource-search/search", body, c.timeout)
	if err != nil {
		return SearchResult{}, err
	}
	items := extractSearchRows(res.Payload)
	return SearchResult{
		OK:          res.OK,
		Status:      res.Status,
		Items:       items,
		ResultCount: len(items),
	}, nil
}

type ParseShareResult struct {
	OK          bool   `json:"ok"`
	Status      int    `json:"status"`
	ShareCode   string `json:"share_code"`
	ReceiveCode string `json:"receive_code"`
}

func (c *Client) ParseShare(ctx context.Context, shareURL, receiveCode string) (ParseShareResult, error) {
	body := map[string]any{"share_url": shareURL}
	if receiveCode != "" {
		body["receive_code"] = receiveCode
	}
	res, err := c.requestJSON(ctx, http.MethodPost, "/api/v1/share-transfer/parse", body, c.timeout, shareURL, shareURLTail(shareURL), receiveCode)
	if err != nil {
		return ParseShareResult{}, err
	}
	payload, _ := res.Payload.(map[string]any)
	sc := StringField(payload, "share_code", "shareCode", "shareId", "share_id")
	rc := StringField(payload, "receive_code", "receiveCode", "password", "pwd")
	if rc == "" {
		rc = receiveCode
	}
	return ParseShareResult{
		OK:          res.OK && sc != "",
		Status:      res.Status,
		ShareCode:   sc,
		ReceiveCode: rc,
	}, nil
}

type BrowseResult struct {
	OK        bool             `json:"ok"`
	Status    int              `json:"status"`
	FolderID  string           `json:"folder_id,omitempty"`
	Items     []map[string]any `json:"items"`
	ItemCount int              `json:"item_count"`
	Error     string           `json:"error,omitempty"`
}

func (c *Client) BrowseShare(ctx context.Context, shareCode, receiveCode, cid string, limit int) (BrowseResult, error) {
	if cid == "" {
		cid = "0"
	}
	if limit <= 0 {
		limit = 1150
	}
	body := map[string]any{
		"share_code": shareCode,
		"cid":        cid,
		"limit":      limit,
	}
	if receiveCode != "" {
		body["receive_code"] = receiveCode
	}
	if c.storage != "" {
		body["storage"] = c.storage
	}
	res, err := c.requestJSON(ctx, http.MethodPost, "/api/v1/share-transfer/browse", body, c.timeout, shareCode, receiveCode)
	if err != nil {
		return BrowseResult{}, err
	}
	items := extractRows(res.Payload)
	return BrowseResult{
		OK:        res.OK,
		Status:    res.Status,
		Items:     items,
		ItemCount: len(items),
	}, nil
}

type ReceiveShareResult struct {
	OK           bool   `json:"ok"`
	Status       int    `json:"status"`
	FileIDCount  int    `json:"file_id_count"`
	TargetPath   string `json:"target_path"`
	ErrorMessage string `json:"error_message,omitempty"`
	Response     any    `json:"response,omitempty"`
}

func (c *Client) ReceiveShare(ctx context.Context, shareCode string, fileIDs []string, targetPath, receiveCode string) (ReceiveShareResult, error) {
	cleanIDs := make([]string, 0, len(fileIDs))
	for _, id := range fileIDs {
		if t := strings.TrimSpace(id); t != "" {
			cleanIDs = append(cleanIDs, t)
		}
	}
	body := map[string]any{
		"share_code":  shareCode,
		"file_ids":    cleanIDs,
		"target_path": targetPath,
	}
	if receiveCode != "" {
		body["receive_code"] = receiveCode
	}
	if c.storage != "" {
		body["storage"] = c.storage
	}
	secs := c.secrets(shareCode, receiveCode)
	res, err := c.requestJSON(ctx, http.MethodPost, "/api/v1/share-transfer/receive", body, c.timeout, shareCode, receiveCode)
	if err != nil {
		return ReceiveShareResult{}, err
	}
	errMsg := ""
	if !res.OK {
		errMsg = extractErrorMessage(res.Parsed, secs...)
		if errMsg == "" {
			errMsg = fmt.Sprintf("http %d", res.Status)
		}
	}
	return ReceiveShareResult{
		OK:           res.OK,
		Status:       res.Status,
		FileIDCount:  len(cleanIDs),
		TargetPath:   targetPath,
		ErrorMessage: errMsg,
		Response:     redaction.Data(res.Payload, secs...),
	}, nil
}

func (c *Client) GetCloudInfo(ctx context.Context, cloudPath, fileID string) (map[string]any, bool, int, error) {
	q := url.Values{}
	q.Set("storage", c.storage)
	if fileID != "" {
		q.Set("file_id", fileID)
	}
	if cloudPath != "" {
		q.Set("path", cloudPath)
	}
	res, err := c.requestJSON(ctx, http.MethodGet, "/api/v1/files/cloud/info?"+q.Encode(), nil, c.timeout)
	if err != nil {
		return nil, false, 0, err
	}
	payload, _ := res.Payload.(map[string]any)
	return payload, res.OK, res.Status, nil
}

func (c *Client) BrowseCloudFolder(ctx context.Context, folderID, cloudPath string, limit int) (BrowseResult, error) {
	cid := strings.TrimSpace(folderID)
	if cid == "" && cloudPath != "" {
		payload, _, _, err := c.GetCloudInfo(ctx, cloudPath, "")
		if err != nil {
			return BrowseResult{}, err
		}
		cid = extractFolderID(payload)
	}
	if cid == "" {
		return BrowseResult{OK: false, Error: "folder_id_not_found"}, nil
	}
	if limit <= 0 {
		limit = 1150
	}
	q := url.Values{}
	q.Set("cid", cid)
	q.Set("limit", strconv.Itoa(limit))
	q.Set("storage", c.storage)

	res, err := c.requestJSON(ctx, http.MethodGet, "/api/v1/files/cloud/browse?"+q.Encode(), nil, c.timeout)
	if err != nil {
		return BrowseResult{}, err
	}
	if !res.HTTPOK {
		res, err = c.requestJSON(ctx, http.MethodGet, "/api/v1/files/115/browse?"+q.Encode(), nil, c.timeout)
		if err != nil {
			return BrowseResult{}, err
		}
	}
	items := extractRows(res.Payload)
	return BrowseResult{
		OK:        res.OK,
		Status:    res.Status,
		FolderID:  cid,
		Items:     items,
		ItemCount: len(items),
	}, nil
}

func (c *Client) findChildFolder(ctx context.Context, parentID, name string) (string, error) {
	q := url.Values{}
	q.Set("cid", parentID)
	q.Set("limit", "1000")
	q.Set("storage", c.storage)
	res, err := c.requestJSON(ctx, http.MethodGet, "/api/v1/files/115/browse?"+q.Encode(), nil, c.timeout)
	if err != nil {
		return "", err
	}
	if !res.HTTPOK {
		res, err = c.requestJSON(ctx, http.MethodGet, "/api/v1/files/cloud/browse?"+q.Encode(), nil, c.timeout)
		if err != nil {
			return "", err
		}
	}
	if !res.HTTPOK {
		return "", nil
	}
	for _, row := range extractRows(res.Payload) {
		if rowIsNonFolder(row) {
			continue
		}
		if rowName(row) == name {
			if fid := extractFolderID(row); fid != "" {
				return fid, nil
			}
			if fid := rowFileID(row); fid != "" {
				return fid, nil
			}
		}
	}
	return "", nil
}

type EnsureFolderResult struct {
	OK            bool             `json:"ok"`
	Aborted       bool             `json:"aborted,omitempty"`
	TargetPath    string           `json:"target_path"`
	FinalFolderID string           `json:"final_folder_id"`
	Steps         []map[string]any `json:"steps"`
	ErrorMessage  string           `json:"error_message,omitempty"`
}

func (c *Client) Ensure115Folder(ctx context.Context, targetPath string, shouldStop func() bool) (EnsureFolderResult, error) {
	var segments []string
	for _, seg := range strings.Split(strings.Trim(targetPath, "/"), "/") {
		if seg != "" {
			segments = append(segments, seg)
		}
	}
	if len(segments) == 0 {
		return EnsureFolderResult{}, errors.New("target_path must contain at least one segment")
	}
	fullTarget := "/" + strings.Join(segments, "/")
	parentID := "0"
	var steps []map[string]any
	curPath := ""

	for _, seg := range segments {
		if shouldStop != nil && shouldStop() {
			return EnsureFolderResult{OK: false, Aborted: true, TargetPath: fullTarget, Steps: steps}, nil
		}
		curPath += "/" + seg
		existing, err := c.findChildFolder(ctx, parentID, seg)
		if err != nil {
			return EnsureFolderResult{}, err
		}
		if existing != "" {
			parentID = existing
			steps = append(steps, map[string]any{"path": curPath, "action": "reused", "folder_id": parentID})
			continue
		}
		if shouldStop != nil && shouldStop() {
			return EnsureFolderResult{OK: false, Aborted: true, TargetPath: fullTarget, Steps: steps}, nil
		}
		body := map[string]any{"parent_id": parentID, "name": seg}
		if c.storage != "" {
			body["storage"] = c.storage
		}
		res, err := c.requestJSON(ctx, http.MethodPost, "/api/v1/files/115/folder", body, c.timeout)
		if err != nil {
			return EnsureFolderResult{}, err
		}
		fid := extractFolderID(res.Payload)
		if res.OK && fid == "" {
			fid, _ = c.findChildFolder(ctx, parentID, seg)
		}
		ok := res.OK && fid != ""
		steps = append(steps, map[string]any{"path": curPath, "action": "created", "ok": ok, "folder_id": fid})
		if !ok {
			errMsg := "folder_id_not_found"
			if !res.OK {
				errMsg = extractErrorMessage(res.Parsed, c.secrets()...)
				if errMsg == "" {
					errMsg = fmt.Sprintf("http %d", res.Status)
				}
			}
			return EnsureFolderResult{
				OK:           false,
				TargetPath:   fullTarget,
				Steps:        steps,
				ErrorMessage: errMsg,
			}, nil
		}
		parentID = fid
	}
	return EnsureFolderResult{
		OK:            true,
		TargetPath:    fullTarget,
		FinalFolderID: parentID,
		Steps:         steps,
	}, nil
}

type OrganizeFile struct {
	Name          string `json:"name"`
	SourcePath    string `json:"source_path"`
	SourceFileID  string `json:"source_file_id"`
	IsCloudSource bool   `json:"is_cloud_source"`
}

type OrganizeRequest struct {
	Files                   []OrganizeFile
	TargetDir               string
	StrmDir                 string
	TMDBID                  int
	Mode                    string
	IsCloudTarget           bool
	CopySubtitles           bool
	EnablePrimaryCategory   bool
	EnableSecondaryCategory bool
	Background              bool
	Timeout                 time.Duration
}

type OrganizeResult struct {
	OK                 bool           `json:"ok"`
	Status             int            `json:"status"`
	Blockers           []string       `json:"blockers"`
	ResolvedTargetDirs []string       `json:"resolved_target_dirs"`
	ResolvedStrmDirs   []string       `json:"resolved_strm_dirs"`
	Counts             map[string]int `json:"counts,omitempty"`
	Response           any            `json:"response,omitempty"`
}

func organizeStatusBlocked(status string) bool {
	norm := strings.ToLower(strings.TrimSpace(status))
	if norm == "" {
		return false
	}
	switch norm {
	case "ok", "success", "succeeded", "done", "completed", "moved", "copied":
		return false
	}
	for _, tok := range []string{"fail", "error", "skip", "block", "reject", "exist", "conflict", "abort", "cancel", "deny"} {
		if strings.Contains(norm, tok) {
			return true
		}
	}
	return false
}

func evaluateOrganizeOutcome(payload any, expectedFileCount int, targetDir, strmDir string) (bool, map[string]int, []string, []string, []string) {
	m, ok := payload.(map[string]any)
	if !ok {
		return true, nil, nil, nil, nil
	}
	counts := make(map[string]int)
	for _, key := range []string{"success", "failed", "skipped"} {
		v, exists := m[key]
		if !exists || v == nil {
			continue
		}
		if _, isBool := v.(bool); isBool {
			continue
		}
		switch n := v.(type) {
		case float64:
			counts[key] = int(n)
		case int:
			counts[key] = n
		case string:
			if parsed, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
				counts[key] = parsed
			}
		}
	}

	var blockers []string
	if counts["failed"] > 0 {
		blockers = append(blockers, "organize_failed_items")
	}
	if counts["skipped"] > 0 {
		blockers = append(blockers, "organize_skipped_items")
	}
	if succ, hasSucc := counts["success"]; hasSucc && expectedFileCount > 0 && succ < expectedFileCount {
		blockers = append(blockers, "organize_success_count_below_expected")
	}

	normRoot := config.NormalizeCloudPath(targetDir)
	normStrmRoot := config.NormalizeCloudPath(strmDir)
	var resolvedDirs []string
	var itemStrmDirs []string

	recordStrmDir := func(candidate string, bucket *[]string) {
		if config.HasDotSegments(candidate) {
			return
		}
		normCand := config.NormalizeCloudPath(candidate)
		if normStrmRoot != "" && normCand != "" && normCand != normStrmRoot && strings.HasPrefix(normCand, normStrmRoot+"/") {
			rel := strings.Trim(normCand[len(normStrmRoot)+1:], "/")
			if rel != "" && !config.IsPureCategoryRelPath(rel) {
				appendUnique(bucket, normCand)
			}
		}
	}

	if items, ok := m["items"].([]any); ok {
		for _, item := range items {
			row, ok := item.(map[string]any)
			if !ok {
				continue
			}
			statusText := StringField(row, "status", "message", "error")
			if organizeStatusBlocked(statusText) {
				blockers = append(blockers, "organize_blocked_item_status")
			}
			newPath := strings.ReplaceAll(strings.TrimSpace(StringField(row, "new_path", "target_path")), "\\", "/")
			if idx := strings.LastIndex(newPath, "/"); idx > 0 {
				parentDir := config.NormalizeCloudPath(newPath[:idx])
				if parentDir != "" && !config.HasDotSegments(newPath) && parentDir != normRoot && (normRoot == "" || strings.HasPrefix(parentDir, normRoot+"/")) {
					appendUnique(&resolvedDirs, parentDir)
				}
			}
			if sd := strings.ReplaceAll(strings.TrimSpace(StringField(row, "strm_dir")), "\\", "/"); sd != "" {
				recordStrmDir(sd, &itemStrmDirs)
			}
			if sp := strings.ReplaceAll(strings.TrimSpace(StringField(row, "strm_path")), "\\", "/"); sp != "" {
				if idx := strings.LastIndex(sp, "/"); idx > 0 {
					recordStrmDir(sp[:idx], &itemStrmDirs)
				}
			}
		}
	}

	for _, topKey := range []string{"dest_dir", "output_dir", "organized_dir"} {
		raw := StringField(m, topKey)
		if config.HasDotSegments(raw) {
			continue
		}
		val := config.NormalizeCloudPath(raw)
		if val != "" && val != normRoot && (normRoot == "" || strings.HasPrefix(val, normRoot+"/")) {
			appendUnique(&resolvedDirs, val)
		}
	}

	resolvedStrmDirs := append([]string(nil), itemStrmDirs...)
	if len(resolvedStrmDirs) == 0 {
		if topStrm := strings.ReplaceAll(strings.TrimSpace(StringField(m, "strm_dir")), "\\", "/"); topStrm != "" {
			recordStrmDir(topStrm, &resolvedStrmDirs)
		}
	}

	sort.Strings(blockers)
	blockers = dedupeStrings(blockers)
	return len(blockers) == 0, counts, blockers, resolvedDirs, resolvedStrmDirs
}

func (c *Client) OrganizeTransfer(ctx context.Context, req OrganizeRequest) (OrganizeResult, error) {
	mode := req.Mode
	if mode == "" {
		mode = "move"
	}
	if mode != "move" && mode != "copy" {
		return OrganizeResult{}, fmt.Errorf("unsupported organize mode: %s", mode)
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = 180 * time.Second
	}
	body := map[string]any{
		"files":                     req.Files,
		"target_dir":                req.TargetDir,
		"is_cloud_target":           req.IsCloudTarget,
		"mode":                      mode,
		"strm_dir":                  req.StrmDir,
		"tmdb_id":                   req.TMDBID,
		"enable_primary_category":   req.EnablePrimaryCategory,
		"enable_secondary_category": req.EnableSecondaryCategory,
		"copy_subtitles":            req.CopySubtitles,
		"copy_non_media":            false, // CRITICAL: always false
		"background":                req.Background,
	}
	res, err := c.requestJSON(ctx, http.MethodPost, "/api/v1/organize/transfer", body, timeout)
	if err != nil {
		return OrganizeResult{}, err
	}
	okOutcome, counts, blockers, resolvedTargets, resolvedStrms := evaluateOrganizeOutcome(res.Payload, len(req.Files), req.TargetDir, req.StrmDir)
	return OrganizeResult{
		OK:                 res.OK && okOutcome,
		Status:             res.Status,
		Blockers:           blockers,
		ResolvedTargetDirs: resolvedTargets,
		ResolvedStrmDirs:   resolvedStrms,
		Counts:             counts,
		Response:           redaction.Data(res.Payload, c.apiKey),
	}, nil
}

type GenerateStrmRequest struct {
	SourceDir               string
	TargetDir               string
	Cloud                   bool
	Incremental             bool
	Overwrite               bool
	EnablePrimaryCategory   bool
	EnableSecondaryCategory bool
	Timeout                 time.Duration
}

type GenerateStrmResult struct {
	OK       bool `json:"ok"`
	Status   int  `json:"status"`
	Response any  `json:"response,omitempty"`
}

func (c *Client) GenerateStrm(ctx context.Context, req GenerateStrmRequest) (GenerateStrmResult, error) {
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = 180 * time.Second
	}
	var storageVal any
	if c.storage != "" {
		storageVal = c.storage
	}
	body := map[string]any{
		"source_dir":                req.SourceDir,
		"target_dir":                req.TargetDir,
		"cloud":                     req.Cloud,
		"storage":                   storageVal,
		"incremental":               req.Incremental,
		"overwrite":                 req.Overwrite,
		"organize":                  false, // CRITICAL: always false
		"openlist":                  false,
		"enable_primary_category":   req.EnablePrimaryCategory,
		"enable_secondary_category": req.EnableSecondaryCategory,
	}
	res, err := c.requestJSON(ctx, http.MethodPost, "/api/v1/strm/generate", body, timeout)
	if err != nil {
		return GenerateStrmResult{}, err
	}
	return GenerateStrmResult{
		OK:       res.OK,
		Status:   res.Status,
		Response: redaction.Data(res.Payload, c.apiKey),
	}, nil
}

// BuildRedirectProbeURL builds an in-memory redirect URL for ffprobe. Never log or persist this return value.
func (c *Client) BuildRedirectProbeURL(cloudPath, pickcode string) string {
	if cloudPath == "" || pickcode == "" || c.baseURL == "" {
		return ""
	}
	q := url.Values{}
	q.Set("path", cloudPath)
	q.Set("pickcode", pickcode)
	return c.baseURL + "/redirect?" + q.Encode()
}

func appendUnique(slice *[]string, val string) {
	for _, s := range *slice {
		if s == val {
			return
		}
	}
	*slice = append(*slice, val)
}

func dedupeStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, s := range items {
		appendUnique(&out, s)
	}
	return out
}
