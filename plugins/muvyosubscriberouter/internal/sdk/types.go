package sdk

import (
	"encoding/json"
	"os"
	"strings"
)

const (
	HeaderPluginToken   = "X-Plugin-Token"
	HeaderMPPluginToken = "X-MP-Plugin-Token"
)

type Env struct {
	PluginID     string
	PluginSocket string
	HostSocket   string
	HostToken    string
	PluginDir    string
	DataDir      string
	TempDir      string
	CoreVersion  string
	FFprobeBin   string
	ParentWatch  string
}

func LoadEnv() Env {
	id := strings.TrimSpace(os.Getenv("MP_PLUGIN_ID"))
	if id == "" {
		id = "MuvyoSubscribeRouter"
	}
	return Env{
		PluginID:     id,
		PluginSocket: strings.TrimSpace(os.Getenv("MP_PLUGIN_SOCKET")),
		HostSocket:   strings.TrimSpace(os.Getenv("MP_HOST_SOCKET")),
		HostToken:    strings.TrimSpace(os.Getenv("MP_HOST_TOKEN")),
		PluginDir:    strings.TrimSpace(os.Getenv("MP_PLUGIN_DIR")),
		DataDir:      strings.TrimSpace(os.Getenv("MP_PLUGIN_DATA_DIR")),
		TempDir:      strings.TrimSpace(os.Getenv("MP_PLUGIN_TEMP_DIR")),
		CoreVersion:  strings.TrimSpace(os.Getenv("MP_CORE_VERSION")),
		FFprobeBin:   strings.TrimSpace(os.Getenv("MP_PLUGIN_BIN_FFPROBE")),
		ParentWatch:  strings.TrimSpace(os.Getenv("MP_PARENT_WATCH")),
	}
}

type SidebarNavItem struct {
	Title string `json:"title"`
	Icon  string `json:"icon,omitempty"`
	Path  string `json:"path,omitempty"`
}

type CronJobSpec struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Schedule string `json:"schedule"`
}

type HealthResponse struct {
	OK         bool             `json:"ok"`
	PluginID   string           `json:"plugin_id"`
	Version    string           `json:"version"`
	APIVersion int              `json:"api_version"`
	Enabled    bool             `json:"enabled"`
	UptimeSec  int64            `json:"uptime_sec"`
	SidebarNav []SidebarNavItem `json:"sidebar_nav,omitempty"`
	CronJobs   []CronJobSpec    `json:"cron_jobs,omitempty"`
}

type InitRequest struct {
	PluginID         string          `json:"plugin_id"`
	StorageNamespace string          `json:"storage_namespace"`
	Superuser        string          `json:"superuser"`
	CoreVersion      string          `json:"core_version"`
	DataDir          string          `json:"data_dir"`
	TempDir          string          `json:"temp_dir"`
	Config           json.RawMessage `json:"config"`
}

type InitResponse struct {
	OK         bool             `json:"ok"`
	Enabled    bool             `json:"enabled"`
	Message    string           `json:"message,omitempty"`
	SidebarNav []SidebarNavItem `json:"sidebar_nav,omitempty"`
	CronJobs   []CronJobSpec    `json:"cron_jobs,omitempty"`
}

type StopResponse struct {
	Success bool `json:"success"`
}

// HostSubscribe mirrors MoviePilot-Neo-Go /host/v1/subscribes item fields.
type HostSubscribe struct {
	ID                  int     `json:"id"`
	Name                string  `json:"name"`
	Year                string  `json:"year"`
	Type                string  `json:"type"`
	TMDBID              int     `json:"tmdbid"`
	DoubanID            string  `json:"doubanid,omitempty"`
	BangumiID           int     `json:"bangumiid,omitempty"`
	EpisodeGroup        string  `json:"episode_group,omitempty"`
	Season              int     `json:"season"`
	TotalEpisode        int     `json:"total_episode"`
	BestVersion         bool    `json:"best_version"`
	BestVersionFull     bool    `json:"best_version_full"`
	ReplaceOldOnUpgrade bool    `json:"replace_old_on_upgrade"`
	HoldForBestVersion  bool    `json:"hold_for_best_version"`
	VersionRules        string  `json:"-"`
	VersionRulesPresent bool    `json:"-"`
	Username            string  `json:"username"`
	State               string  `json:"state"`
	Description         string  `json:"description,omitempty"`
	Poster              string  `json:"poster,omitempty"`
	Backdrop            string  `json:"backdrop,omitempty"`
	Vote                float64 `json:"vote,omitempty"`
	Date                string  `json:"date,omitempty"`
}

func (s *HostSubscribe) UnmarshalJSON(data []byte) error {
	type alias HostSubscribe
	var aux alias
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	*s = HostSubscribe(aux)

	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawMap); err == nil {
		if rawVal, exists := rawMap["version_rules"]; exists {
			s.VersionRulesPresent = true
			trimmed := strings.TrimSpace(string(rawVal))
			if trimmed == "" || trimmed == "null" || trimmed == `""` || trimmed == "[]" || trimmed == "{}" {
				s.VersionRules = ""
			} else {
				var str string
				if err := json.Unmarshal(rawVal, &str); err == nil {
					s.VersionRules = strings.TrimSpace(str)
				} else {
					s.VersionRules = trimmed
				}
			}
		}
	}
	return nil
}

type UpdateSubscribeStateRequest struct {
	IDs   []int  `json:"ids"`
	State string `json:"state"`
}

type SetSubscribeStateResponse struct {
	Success    *bool  `json:"success,omitempty"`
	Message    string `json:"message,omitempty"`
	UpdatedIDs []int  `json:"updated_ids"`
	FailedIDs  []int  `json:"failed_ids"`
}

func (r *SetSubscribeStateResponse) VerifyID(id int) bool {
	if r == nil {
		return false
	}
	if r.Success != nil && !*r.Success {
		return false
	}
	for _, fid := range r.FailedIDs {
		if fid == id {
			return false
		}
	}
	for _, uid := range r.UpdatedIDs {
		if uid == id {
			return true
		}
	}
	return false
}

// AddSubscribeRequest aligns strictly with MoviePilot-Neo-Go pluginsdk.AddSubscribeRequest.
type AddSubscribeRequest struct {
	Title        string  `json:"title"`
	Year         string  `json:"year,omitempty"`
	Type         string  `json:"type"`
	TMDBID       int     `json:"tmdbid,omitempty"`
	DoubanID     string  `json:"doubanid,omitempty"`
	BangumiID    int     `json:"bangumiid,omitempty"`
	EpisodeGroup string  `json:"episode_group,omitempty"`
	Season       int     `json:"season,omitempty"`
	Poster       string  `json:"poster,omitempty"`
	Vote         float64 `json:"vote,omitempty"`
	TotalEpisode int     `json:"total_episode,omitempty"`
	Username     string  `json:"username,omitempty"`
}

type APIResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message,omitempty"`
}

type RemoveSubscribesRequest struct {
	IDs []int `json:"ids"`
}

type RemoveSubscribesResponse struct {
	Success    *bool  `json:"success,omitempty"`
	Message    string `json:"message,omitempty"`
	DeletedIDs []int  `json:"deleted_ids"`
	FailedIDs  []int  `json:"failed_ids"`
}

func (r *RemoveSubscribesResponse) VerifyID(id int) bool {
	if r == nil {
		return false
	}
	if r.Success != nil && !*r.Success {
		return false
	}
	for _, fid := range r.FailedIDs {
		if fid == id {
			return false
		}
	}
	for _, did := range r.DeletedIDs {
		if did == id {
			return true
		}
	}
	return false
}

// MediaServerRefreshRequest aligns strictly with MoviePilot-Neo-Go pluginsdk.MediaServerRefreshRequest.
type MediaServerRefreshRequest struct {
	Server    string `json:"server"`
	Mode      string `json:"mode"`
	Path      string `json:"path"`
	MediaType string `json:"media_type,omitempty"`
}

type MediaServerRefreshResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message,omitempty"`
}

type NotifySendRequest struct {
	Title string `json:"title"`
	Text  string `json:"text"`
	Type  string `json:"type,omitempty"`
}
