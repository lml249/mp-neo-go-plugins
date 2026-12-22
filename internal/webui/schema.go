package webui

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// ToUISchema converts PanelState into a native MoviePilot-Neo-Go declarative JSON UI Schema.
// Declarative UI renders natively inside PluginDetailPage without sandbox iframe or HTML asset headers.
func (s PanelState) ToUISchema() *pluginsdk.UISchema {
	var headerActions []pluginsdk.UIActionButton
	if s.CanRun {
		label := strings.TrimSpace(s.RunLabel)
		if label == "" {
			label = "立即执行"
		}
		headerActions = append(headerActions, pluginsdk.UIActionButton{
			ID:           "run",
			Label:        label,
			Variant:      "primary",
			Icon:         "play",
			Action:       "/run",
			Method:       "POST",
			RefreshAfter: true,
		})
	}
	if len(s.ExtraActions) > 0 {
		headerActions = append(headerActions, s.ExtraActions...)
	}

	statusVal := "未启用"
	statusTone := "neutral"
	if s.Enabled {
		statusVal = "已启用"
		statusTone = "success"
	}
	kpis := make([]pluginsdk.KPICard, 0, len(s.KPIs)+1)
	kpis = append(kpis, pluginsdk.KPICard{
		ID:    "enabled_state",
		Label: "插件状态",
		Value: statusVal,
		Hint:  formatVersionHint(s.Version),
		Tone:  statusTone,
	})
	for i, k := range s.KPIs {
		kpis = append(kpis, pluginsdk.KPICard{
			ID:    fmt.Sprintf("kpi_%d", i+1),
			Label: k.Label,
			Value: fmt.Sprint(k.Value),
			Tone:  "info",
		})
	}

	fields := make([]pluginsdk.UIFormField, 0, len(s.Fields))
	for _, f := range s.Fields {
		ft := strings.ToLower(strings.TrimSpace(f.Type))
		if ft == "" {
			ft = "text"
		}
		uiField := pluginsdk.UIFormField{
			Key:         f.Key,
			Label:       f.Label,
			Type:        ft,
			Placeholder: f.Placeholder,
			Help:        f.Hint,
			Default:     f.Default,
		}
		if f.Full || ft == "textarea" {
			uiField.ColSpan = 2
		}
		if len(f.Options) > 0 {
			opts := make([]pluginsdk.UIOption, 0, len(f.Options))
			for _, o := range f.Options {
				opts = append(opts, pluginsdk.UIOption{
					Label: o.Label,
					Value: o.Value,
				})
			}
			uiField.Options = opts
		}
		fields = append(fields, uiField)
	}

	var configSections []pluginsdk.UISection
	if strings.TrimSpace(s.Notice) != "" {
		configSections = append(configSections, pluginsdk.UISection{
			ID:          "notice",
			Title:       "说明",
			Description: strings.TrimSpace(s.Notice),
			Kind:        pluginsdk.SectionKindAlert,
			Tone:        "info",
		})
	}
	configSections = append(configSections, pluginsdk.UISection{
		ID:           "config_form",
		Title:        "插件配置",
		Description:  "修改后点击下方「保存配置」立即生效",
		Kind:         pluginsdk.SectionKindForm,
		DataAction:   "/config",
		SubmitAction: "/config",
		SubmitMethod: "POST",
		Fields:       fields,
	})

	tabs := []pluginsdk.UITab{
		{
			ID:       "config",
			Label:    "插件配置",
			Sections: configSections,
		},
	}

	if len(s.ExtraTabs) > 0 {
		tabs = append(tabs, s.ExtraTabs...)
	}

	if len(s.HistoryColumns) > 0 {
		cols := make([]pluginsdk.UITableColumn, 0, len(s.HistoryColumns))
		for _, c := range s.HistoryColumns {
			col := pluginsdk.UITableColumn{
				Key:   c.Key,
				Label: c.Label,
				Type:  "text",
			}
			if c.Key == "time" || strings.Contains(c.Key, "count") || strings.Contains(c.Key, "id") {
				col.Mono = true
			}
			cols = append(cols, col)
		}
		rows := s.History
		if len(rows) > 100 {
			rows = rows[:100]
		}
		badge := ""
		if len(s.History) > 0 {
			badge = strconv.Itoa(len(s.History))
		}
		tabs = append(tabs, pluginsdk.UITab{
			ID:    "history",
			Label: "运行记录",
			Badge: badge,
			Sections: []pluginsdk.UISection{
				{
					ID:        "history_table",
					Title:     "最近运行记录",
					Kind:      pluginsdk.SectionKindDataTable,
					Columns:   cols,
					Rows:      rows,
					EmptyText: "暂无运行记录",
				},
				{
					ID:   "history_actions",
					Kind: pluginsdk.SectionKindActionBar,
					Actions: []pluginsdk.UIActionButton{
						{
							ID:             "clear_history",
							Label:          "清空运行记录",
							Variant:        "danger",
							Action:         "/clear",
							Method:         "POST",
							ConfirmTitle:   "确认清空运行记录？",
							ConfirmMessage: "仅清空历史展示记录，不会修改插件配置。",
							RefreshAfter:   true,
						},
					},
				},
			},
		})
	}

	tabs = append(tabs, pluginsdk.UITab{
		ID:    "logs",
		Label: "运行日志",
		Sections: []pluginsdk.UISection{
			{
				ID:       "plugin_logs",
				Title:    s.Title + " 专属日志",
				Kind:     pluginsdk.SectionKindLogStream,
				LogScope: "plugin:" + s.PluginID,
			},
		},
	})

	return &pluginsdk.UISchema{
		SchemaVersion: pluginsdk.UISchemaVersion,
		PluginID:      s.PluginID,
		Title:         s.Title,
		Subtitle:      s.Subtitle,
		RenderMode:    pluginsdk.RenderModeJSONSchema,
		KPIs:          kpis,
		HeaderActions: headerActions,
		Tabs:          tabs,
	}
}

func formatVersionHint(ver string) string {
	v := strings.TrimSpace(ver)
	if v == "" {
		return ""
	}
	if strings.HasPrefix(v, "v") || strings.HasPrefix(v, "V") {
		return v
	}
	return "v" + v
}
