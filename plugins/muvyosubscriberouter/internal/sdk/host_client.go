package sdk

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/lml249/mp-neo-go-plugins/plugins/muvyosubscriberouter/internal/redaction"
)

// HostClient communicates with MoviePilot-Neo-Go host capability bridge over Unix Domain Socket.
type HostClient struct {
	socketPath string
	token      string
	httpClient *http.Client
}

func NewHostClient(socketPath, token string) *HostClient {
	sock := strings.TrimSpace(socketPath)
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			if sock == "" {
				return nil, fmt.Errorf("MP_HOST_SOCKET is not configured")
			}
			return dialer.DialContext(ctx, "unix", sock)
		},
	}
	return &HostClient{
		socketPath: sock,
		token:      strings.TrimSpace(token),
		httpClient: &http.Client{
			Transport: tr,
			Timeout:   30 * time.Second,
		},
	}
}

func (c *HostClient) Available() bool {
	return c != nil && c.socketPath != ""
}

func (c *HostClient) doJSON(ctx context.Context, method, path string, reqBody any, respOut any) (int, error) {
	if !c.Available() {
		return 0, fmt.Errorf("host socket not configured")
	}
	var bodyReader io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return 0, err
		}
		bodyReader = bytes.NewReader(b)
	}
	endpoint := "http://host" + path
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set(HeaderPluginToken, c.token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("host %s %s failed: %s", method, path, redaction.Error(err, 200, c.token))
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return resp.StatusCode, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("host %s %s http %d: %s", method, path, resp.StatusCode, redaction.Text(string(raw), 200, c.token))
	}
	if respOut != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, respOut); err != nil {
			return resp.StatusCode, fmt.Errorf("host %s %s decode failed: %w", method, path, err)
		}
	}
	return resp.StatusCode, nil
}

// KV API

func (c *HostClient) KVGet(ctx context.Context, key string, out any) (bool, error) {
	var raw json.RawMessage
	status, err := c.doJSON(ctx, http.MethodGet, "/host/v1/kv/"+url.PathEscape(key), nil, &raw)
	if status == http.StatusNotFound {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false, nil
	}
	// Support both wrapped {"value": ...} and direct JSON payloads
	var envelope struct {
		Value json.RawMessage `json:"value"`
		Found *bool           `json:"found"`
	}
	if err := json.Unmarshal(trimmed, &envelope); err == nil && (len(envelope.Value) > 0 || envelope.Found != nil) {
		if envelope.Found != nil && !*envelope.Found {
			return false, nil
		}
		if len(envelope.Value) == 0 || bytes.Equal(bytes.TrimSpace(envelope.Value), []byte("null")) {
			return false, nil
		}
		if err := json.Unmarshal(envelope.Value, out); err != nil {
			return false, err
		}
		return true, nil
	}
	if err := json.Unmarshal(trimmed, out); err != nil {
		return false, err
	}
	return true, nil
}

func (c *HostClient) KVPut(ctx context.Context, key string, value any) error {
	_, err := c.doJSON(ctx, http.MethodPut, "/host/v1/kv/"+url.PathEscape(key), map[string]any{"value": value}, nil)
	return err
}

func (c *HostClient) KVDelete(ctx context.Context, key string) error {
	status, err := c.doJSON(ctx, http.MethodDelete, "/host/v1/kv/"+url.PathEscape(key), nil, nil)
	if status == http.StatusNotFound {
		return nil
	}
	return err
}

// Config API

func (c *HostClient) GetConfig(ctx context.Context) (json.RawMessage, error) {
	var raw json.RawMessage
	_, err := c.doJSON(ctx, http.MethodGet, "/host/v1/config", nil, &raw)
	if err != nil {
		return nil, err
	}
	var env struct {
		Config json.RawMessage `json:"config"`
		Data   json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err == nil {
		if len(env.Config) > 0 {
			return env.Config, nil
		}
		if len(env.Data) > 0 {
			return env.Data, nil
		}
	}
	return raw, nil
}

func (c *HostClient) PutConfig(ctx context.Context, cfg any) error {
	_, err := c.doJSON(ctx, http.MethodPut, "/host/v1/config", cfg, nil)
	return err
}

// Subscribes API

func (c *HostClient) ListSubscribes(ctx context.Context) ([]HostSubscribe, error) {
	var raw json.RawMessage
	_, err := c.doJSON(ctx, http.MethodGet, "/host/v1/subscribes", nil, &raw)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var list []HostSubscribe
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	var env struct {
		Items      []HostSubscribe `json:"items"`
		Subscribes []HostSubscribe `json:"subscribes"`
		Data       []HostSubscribe `json:"data"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, err
	}
	if len(env.Items) > 0 {
		return env.Items, nil
	}
	if len(env.Subscribes) > 0 {
		return env.Subscribes, nil
	}
	return env.Data, nil
}

func (c *HostClient) UpdateSubscribeState(ctx context.Context, ids []int, state string) (*SetSubscribeStateResponse, error) {
	var resp SetSubscribeStateResponse
	_, err := c.doJSON(ctx, http.MethodPost, "/host/v1/subscribes/state", UpdateSubscribeStateRequest{
		IDs:   ids,
		State: state,
	}, &resp)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if !resp.VerifyID(id) {
			return &resp, fmt.Errorf("host subscribe state %s not confirmed for id=%d (updated=%v failed=%v)", state, id, resp.UpdatedIDs, resp.FailedIDs)
		}
	}
	return &resp, nil
}

func (c *HostClient) AddSubscribeHistory(ctx context.Context, req AddSubscribeRequest) error {
	var resp APIResponse
	_, err := c.doJSON(ctx, http.MethodPost, "/host/v1/subscribes/history", req, &resp)
	if err != nil {
		return err
	}
	if !resp.Success {
		msg := resp.Message
		if msg == "" {
			msg = "success=false"
		}
		return fmt.Errorf("host add subscribe history rejected: %s", redaction.Text(msg, 200, c.token))
	}
	return nil
}

func (c *HostClient) RemoveSubscribes(ctx context.Context, ids []int) (*RemoveSubscribesResponse, error) {
	var resp RemoveSubscribesResponse
	_, err := c.doJSON(ctx, http.MethodPost, "/host/v1/subscribes/remove", RemoveSubscribesRequest{
		IDs: ids,
	}, &resp)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if !resp.VerifyID(id) {
			return &resp, fmt.Errorf("host remove subscribe not confirmed for id=%d (deleted=%v failed=%v)", id, resp.DeletedIDs, resp.FailedIDs)
		}
	}
	return &resp, nil
}

// MediaServer Refresh API (mode: "by_path", one request per exact path)

func (c *HostClient) RefreshMediaServer(ctx context.Context, paths []string, mediaType string) (map[string]any, error) {
	if len(paths) == 0 {
		return map[string]any{"ok": false, "error": "no_paths"}, nil
	}
	refreshed := 0
	failed := 0
	var errs []string
	for _, p := range paths {
		var resp MediaServerRefreshResponse
		_, err := c.doJSON(ctx, http.MethodPost, "/host/v1/mediaserver/refresh", MediaServerRefreshRequest{
			Server:    "",
			Mode:      "by_path",
			Path:      p,
			MediaType: mediaType,
		}, &resp)
		if err != nil {
			failed++
			errs = append(errs, redaction.Error(err, 200, c.token))
			continue
		}
		if !resp.Success {
			failed++
			msg := resp.Message
			if msg == "" {
				msg = "refresh_not_ok"
			}
			errs = append(errs, redaction.Text(msg, 200, c.token))
			continue
		}
		refreshed++
	}
	return map[string]any{
		"ok":              refreshed > 0 && failed == 0,
		"partial_failure": refreshed > 0 && failed > 0,
		"refreshed_count": refreshed,
		"failed_count":    failed,
		"path_count":      len(paths),
		"errors":          errs,
	}, nil
}

// Notify API

func (c *HostClient) SendNotify(ctx context.Context, req NotifySendRequest) error {
	if req.Type == "" {
		req.Type = "subscribe"
	}
	_, err := c.doJSON(ctx, http.MethodPost, "/host/v1/notify/send", req, nil)
	return err
}
