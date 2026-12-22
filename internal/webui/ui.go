package webui

import "github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"

// StandardCommunityHTML returns a self-contained sandbox iframe UI for MoviePilot-Neo-Go
// community plugins using the official mp-plugin-bridge v1 postMessage protocol.
// Plugins expose /_proxy/state (GET), /_proxy/config (POST), /_proxy/run (POST), /_proxy/clear (POST).
const StandardCommunityHTML = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<title>MoviePilot Plugin Panel</title>
<style>
:root {
  --bg: #0f1117; --card: #161922; --card-alt: #1c202c; --border: #2a2f3d;
  --text: #e8ecf4; --muted: #929ab0; --accent: #7c6bf2; --accent-hover: #6c5ae0;
  --ok: #22c55e; --warn: #f59e0b; --err: #ef4444; --input-bg: #10131a;
}
[data-theme="light"] {
  --bg: #f6f7fb; --card: #ffffff; --card-alt: #f0f2f7; --border: #dfe3ec;
  --text: #16181f; --muted: #5e6679; --accent: #6c5ae0; --accent-hover: #5846cc;
  --input-bg: #ffffff;
}
* { box-sizing: border-box; }
body { margin: 0; padding: 16px; background: var(--bg); color: var(--text); font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif; font-size: 13px; line-height: 1.5; }
.header { display: flex; flex-wrap: wrap; justify-content: space-between; align-items: center; gap: 12px; margin-bottom: 16px; padding: 14px 16px; background: var(--card); border: 1px solid var(--border); border-radius: 12px; }
.title { font-size: 16px; font-weight: 600; display: flex; align-items: center; gap: 8px; }
.badge { font-size: 11px; padding: 2px 8px; border-radius: 999px; background: rgba(124,107,242,.18); color: var(--accent); font-weight: 500; }
.badge.ok { background: rgba(34,197,94,.16); color: var(--ok); }
.badge.off { background: rgba(146,154,176,.16); color: var(--muted); }
.subtitle { color: var(--muted); font-size: 12px; margin-top: 2px; }
.actions { display: flex; gap: 8px; flex-wrap: wrap; }
button { border: 1px solid var(--border); background: var(--card-alt); color: var(--text); padding: 7px 14px; border-radius: 8px; cursor: pointer; font-size: 12px; font-weight: 500; transition: .15s; }
button:hover { border-color: var(--accent); }
button.primary { background: var(--accent); border-color: var(--accent); color: #fff; }
button.primary:hover { background: var(--accent-hover); }
button.danger { color: var(--err); border-color: rgba(239,68,68,.35); }
button:disabled { opacity: .5; cursor: not-allowed; }
.kpis { display: grid; grid-template-columns: repeat(auto-fit, minmax(150px, 1fr)); gap: 10px; margin-bottom: 16px; }
.kpi { background: var(--card); border: 1px solid var(--border); border-radius: 10px; padding: 12px 14px; }
.kpi-label { color: var(--muted); font-size: 11px; }
.kpi-val { font-size: 18px; font-weight: 700; margin-top: 4px; word-break: break-all; }
.card { background: var(--card); border: 1px solid var(--border); border-radius: 12px; padding: 16px; margin-bottom: 14px; }
.card h3 { margin: 0 0 12px; font-size: 14px; font-weight: 600; display: flex; justify-content: space-between; align-items: center; }
.grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(260px, 1fr)); gap: 12px; }
.field { display: flex; flex-direction: column; gap: 4px; }
.field.full { grid-column: 1 / -1; }
.field label { font-size: 12px; font-weight: 500; color: var(--text); }
.field .hint { font-size: 11px; color: var(--muted); }
input[type=text], input[type=number], input[type=password], textarea, select {
  width: 100%; background: var(--input-bg); border: 1px solid var(--border); color: var(--text);
  border-radius: 8px; padding: 7px 10px; font-size: 12px; font-family: inherit;
}
textarea { min-height: 76px; resize: vertical; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; }
.check { flex-direction: row; align-items: center; gap: 8px; padding-top: 6px; }
.check input { width: 16px; height: 16px; accent-color: var(--accent); }
.notice { padding: 10px 12px; border-radius: 8px; background: var(--card-alt); border: 1px solid var(--border); color: var(--muted); font-size: 12px; margin-bottom: 12px; white-space: pre-wrap; word-break: break-all; }
table { width: 100%; border-collapse: collapse; font-size: 12px; }
th, td { text-align: left; padding: 8px 10px; border-bottom: 1px solid var(--border); vertical-align: top; }
th { color: var(--muted); font-weight: 500; }
.empty { text-align: center; color: var(--muted); padding: 20px; }
.toast { position: fixed; right: 16px; bottom: 16px; padding: 9px 14px; border-radius: 8px; background: #1f2433; border: 1px solid var(--accent); color: #fff; font-size: 12px; display: none; z-index: 99; }
</style>
</head>
<body>
<div class="header">
  <div>
    <div class="title"><span id="p-title">加载中...</span><span id="p-ver" class="badge"></span><span id="p-state" class="badge off"></span></div>
    <div id="p-sub" class="subtitle"></div>
  </div>
  <div class="actions">
    <button id="btn-refresh">刷新</button>
    <button id="btn-run" class="primary">立即执行</button>
    <button id="btn-save" class="primary">保存配置</button>
  </div>
</div>
<div id="p-notice" class="notice" style="display:none"></div>
<div id="kpis" class="kpis"></div>
<div class="card">
  <h3>插件配置</h3>
  <form id="cfg-form" class="grid"></form>
</div>
<div class="card">
  <h3><span>运行记录 / 历史</span><button id="btn-clear" class="danger">清空记录</button></h3>
  <div id="hist-wrap"><div class="empty">暂无记录</div></div>
</div>
<div id="toast" class="toast"></div>
<script>
const pending = new Map();
let seq = 1;
function callBridge(method, payload) {
  return new Promise((resolve, reject) => {
    const id = 'req-' + (seq++);
    const timer = setTimeout(() => { pending.delete(id); reject(new Error('Bridge timeout')); }, 60000);
    pending.set(id, { resolve, reject, timer });
    window.parent.postMessage({ channel: 'mp-plugin-bridge', version: 1, type: 'request', id, method, payload }, '*');
  });
}
window.addEventListener('message', (e) => {
  const d = e.data;
  if (!d || d.channel !== 'mp-plugin-bridge') return;
  if (d.type === 'theme' && d.theme) {
    document.documentElement.setAttribute('data-theme', d.theme);
  }
  if (d.type === 'response' && d.id && pending.has(d.id)) {
    const p = pending.get(d.id);
    clearTimeout(p.timer);
    pending.delete(d.id);
    if (d.ok) p.resolve(d.data);
    else p.reject(new Error(d.error || 'Request failed'));
  }
});
function notifyResize() {
  const h = Math.max(document.body.scrollHeight + 24, 420);
  window.parent.postMessage({ channel: 'mp-plugin-bridge', version: 1, type: 'resize', height: h }, '*');
}
function showToast(msg, isErr) {
  callBridge('toast', { level: isErr ? 'error' : 'success', title: msg }).catch(() => {});
  const t = document.getElementById('toast');
  t.textContent = msg;
  t.style.borderColor = isErr ? 'var(--err)' : 'var(--accent)';
  t.style.display = 'block';
  setTimeout(() => t.style.display = 'none', 3200);
}
async function apiFetch(subPath, method = 'GET', bodyObj = null) {
  const payload = { path: subPath, method, headers: {} };
  if (bodyObj !== null) {
    payload.headers['Content-Type'] = 'application/json';
    payload.body = JSON.stringify(bodyObj);
  }
  const res = await callBridge('fetch', payload);
  let data = {};
  try { data = JSON.parse(res.body || '{}'); } catch { data = { raw: res.body }; }
  if (!res.ok) throw new Error(data.message || data.detail || ('HTTP ' + res.status));
  return data;
}
let currentFields = [];
function renderState(s) {
  document.getElementById('p-title').textContent = s.title || s.plugin_id || 'Plugin';
  document.getElementById('p-ver').textContent = s.version ? ('v' + s.version) : '';
  const st = document.getElementById('p-state');
  st.textContent = s.enabled ? '已启用' : '未启用';
  st.className = 'badge ' + (s.enabled ? 'ok' : 'off');
  document.getElementById('p-sub').textContent = s.subtitle || '';
  const nEl = document.getElementById('p-notice');
  if (s.notice) { nEl.textContent = s.notice; nEl.style.display = 'block'; } else { nEl.style.display = 'none'; }
  document.getElementById('btn-run').style.display = s.can_run === false ? 'none' : '';
  const kpiWrap = document.getElementById('kpis');
  kpiWrap.innerHTML = '';
  (s.kpis || []).forEach(k => {
    const div = document.createElement('div');
    div.className = 'kpi';
    div.innerHTML = '<div class="kpi-label"></div><div class="kpi-val"></div>';
    div.querySelector('.kpi-label').textContent = k.label;
    div.querySelector('.kpi-val').textContent = String(k.value ?? '');
    kpiWrap.appendChild(div);
  });
  currentFields = s.fields || [];
  const cfg = s.config || {};
  const form = document.getElementById('cfg-form');
  form.innerHTML = '';
  currentFields.forEach(f => {
    const wrap = document.createElement('div');
    wrap.className = 'field' + (f.full ? ' full' : '') + (f.type === 'boolean' ? ' check' : '');
    const val = cfg[f.key] !== undefined ? cfg[f.key] : (f.default ?? '');
    if (f.type === 'boolean') {
      const inp = document.createElement('input');
      inp.type = 'checkbox'; inp.id = 'f_' + f.key; inp.checked = Boolean(val);
      const lbl = document.createElement('label'); lbl.htmlFor = inp.id; lbl.textContent = f.label;
      wrap.appendChild(inp); wrap.appendChild(lbl);
    } else {
      const lbl = document.createElement('label'); lbl.htmlFor = 'f_' + f.key; lbl.textContent = f.label;
      wrap.appendChild(lbl);
      let el;
      if (f.type === 'textarea') {
        el = document.createElement('textarea'); el.value = Array.isArray(val) ? val.join('\n') : String(val ?? '');
      } else if (f.type === 'select') {
        el = document.createElement('select');
        (f.options || []).forEach(o => {
          const opt = document.createElement('option'); opt.value = o.value; opt.textContent = o.label;
          if (String(val) === String(o.value)) opt.selected = true;
          el.appendChild(opt);
        });
      } else {
        el = document.createElement('input');
        el.type = f.type === 'number' ? 'number' : (f.type === 'password' ? 'password' : 'text');
        el.value = Array.isArray(val) ? val.join(',') : String(val ?? '');
      }
      el.id = 'f_' + f.key;
      if (f.placeholder) el.placeholder = f.placeholder;
      wrap.appendChild(el);
    }
    if (f.hint) {
      const h = document.createElement('div'); h.className = 'hint'; h.textContent = f.hint;
      wrap.appendChild(h);
    }
    form.appendChild(wrap);
  });
  const hw = document.getElementById('hist-wrap');
  const cols = s.history_columns || [];
  const rows = s.history || [];
  if (!rows.length || !cols.length) {
    hw.innerHTML = '<div class="empty">暂无记录</div>';
  } else {
    const tbl = document.createElement('table');
    const thead = document.createElement('thead');
    const trh = document.createElement('tr');
    cols.forEach(c => { const th = document.createElement('th'); th.textContent = c.label; trh.appendChild(th); });
    thead.appendChild(trh); tbl.appendChild(thead);
    const tbody = document.createElement('tbody');
    rows.slice(0, 100).forEach(r => {
      const tr = document.createElement('tr');
      cols.forEach(c => { const td = document.createElement('td'); td.textContent = String(r[c.key] ?? ''); tr.appendChild(td); });
      tbody.appendChild(tr);
    });
    tbl.appendChild(tbody);
    hw.innerHTML = ''; hw.appendChild(tbl);
  }
  setTimeout(notifyResize, 60);
}
function collectConfig() {
  const out = {};
  currentFields.forEach(f => {
    const el = document.getElementById('f_' + f.key);
    if (!el) return;
    if (f.type === 'boolean') out[f.key] = el.checked;
    else if (f.type === 'number') out[f.key] = el.value === '' ? 0 : Number(el.value);
    else out[f.key] = el.value;
  });
  return out;
}
async function load() {
  try {
    const res = await apiFetch('/state', 'GET');
    renderState(res.data || res);
  } catch (e) { showToast('加载状态失败: ' + e.message, true); }
}
document.getElementById('btn-refresh').onclick = load;
document.getElementById('btn-save').onclick = async () => {
  try {
    await apiFetch('/config', 'POST', collectConfig());
    showToast('配置已保存');
    await load();
  } catch (e) { showToast('保存失败: ' + e.message, true); }
};
document.getElementById('btn-run').onclick = async () => {
  const btn = document.getElementById('btn-run');
  btn.disabled = true; btn.textContent = '执行中...';
  try {
    const r = await apiFetch('/run', 'POST', {});
    showToast((r.message || (r.data && r.data.message)) || '执行完成');
    await load();
  } catch (e) { showToast('执行失败: ' + e.message, true); }
  finally { btn.disabled = false; btn.textContent = '立即执行'; }
};
document.getElementById('btn-clear').onclick = async () => {
  try {
    await apiFetch('/clear', 'POST', {});
    showToast('已清空记录');
    await load();
  } catch (e) { showToast('清空失败: ' + e.message, true); }
};
callBridge('getTheme', {}).then(r => {
  if (r && r.theme) document.documentElement.setAttribute('data-theme', r.theme);
}).catch(() => {});
window.parent.postMessage({ channel: 'mp-plugin-bridge', version: 1, type: 'ready' }, '*');
load();
</script>
</body>
</html>
`

// FieldSpec defines a UI field rendered by StandardCommunityHTML.
type FieldSpec struct {
	Key         string         `json:"key"`
	Label       string         `json:"label"`
	Type        string         `json:"type"` // boolean | text | number | password | textarea | select
	Hint        string         `json:"hint,omitempty"`
	Placeholder string         `json:"placeholder,omitempty"`
	Default     any            `json:"default,omitempty"`
	Full        bool           `json:"full,omitempty"`
	Options     []SelectOption `json:"options,omitempty"`
}

// SelectOption represents an option for select fields.
type SelectOption struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// KPI defines a top summary metric card.
type KPI struct {
	Label string `json:"label"`
	Value any    `json:"value"`
}

// Column defines a history table column.
type Column struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

// PanelState is returned by GET /_proxy/state and converted into declarative pluginsdk.UISchema.
type PanelState struct {
	PluginID       string                     `json:"plugin_id"`
	Title          string                     `json:"title"`
	Subtitle       string                     `json:"subtitle"`
	Version        string                     `json:"version"`
	Enabled        bool                       `json:"enabled"`
	Notice         string                     `json:"notice,omitempty"`
	CanRun         bool                       `json:"can_run"`
	RunLabel       string                     `json:"run_label,omitempty"`
	KPIs           []KPI                      `json:"kpis,omitempty"`
	Fields         []FieldSpec                `json:"fields"`
	Config         map[string]any             `json:"config"`
	HistoryColumns []Column                   `json:"history_columns,omitempty"`
	History        []map[string]any           `json:"history,omitempty"`
	ExtraActions   []pluginsdk.UIActionButton `json:"-"`
	ExtraTabs      []pluginsdk.UITab          `json:"-"`
}
