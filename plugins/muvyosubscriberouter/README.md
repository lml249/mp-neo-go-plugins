# MuvyoSubscribeRouter (MoviePilot-Neo-Go Plugin API v1)

本目录为 `MuvyoSubscribeRouter`（原 Python v0.3.1）的 **纯 Go 标准库**（零外部依赖）移植版本，面向 `4Nest/moviepilot-neo-go`（`v1.0.3+`，Linux `amd64` Docker 容器）。

## 核心特性
- **零第三方依赖**：纯 Go 1.27 标准库，支持 `CGO_ENABLED=0 GOOS=linux GOARCH=amd64` 离线秒编静态单二进制。
- **10 秒防竞态轮询**：通过本地 UDS 轮询 `GET /host/v1/subscribes` 捕捉未处理过的 `state=='N'` 新订阅，命中完结剧后立即 `POST /host/v1/subscribes/state` 设为 `S` 暂停，抢在宿主 5 分钟定时首搜前接管；失败或连载剧放行时恢复为 `R`。
- **内置 TMDB v3 客户端**：直取完整剧集状态（`status`、`next_episode_to_air`、`last_air_date`、`seasons`）并带内存 TTL 缓存；未配置 `tmdb_api_key` 或查询失败时严格 Fail-Safe 放行 PT。
- **内封中文字幕门禁**：调用 `MP_PLUGIN_BIN_FFPROBE` 或 PATH `ffprobe` 校验内封音轨与中文字幕（`auto`/`required`），不通过时停在 staging 等待人工复核，**绝不整理、绝不生成 STRM、绝不删除云盘文件**。
- **配置 100% 向前兼容**：保留原 `plugin.MuvyoSubscribeRouter` 全部 JSON 字段名，新增 `tmdb_api_key`、`tmdb_api_domain`、`tmdb_proxy_url`、`poll_interval_sec`。
- **自包含管理界面**：`ui/panel.html` 零外链 CDN，遵循 `community` sandbox iframe 的 `mp-plugin-bridge` v1 `postMessage` 协议。

## 本地验证与打包

在仓库根目录执行：

```bash
# 静态检查
go vet ./plugins/muvyosubscriberouter/...

# 竞态检测与全量测试
go test -race ./plugins/muvyosubscriberouter/...

# 交叉编译 linux/amd64 静态单二进制、打包并自检
bash scripts/build.sh muvyosubscriberouter
```

打包产物位于仓库根目录的 `dist/`（已被 `.gitignore` 忽略）：
- `dist/MuvyoSubscribeRouter-1.0.1-linux-amd64.tar.gz`（含 `manifest.yaml`、`muvyo-subscribe-router`、`ui/panel.html`）
- `dist/SHA256SUMS`

## 安装与配置
1. 在 MoviePilot-Neo-Go 管理界面上传安装 `MuvyoSubscribeRouter-1.0.1-linux-amd64.tar.gz`（或解压至插件目录后重载）。
2. 在插件管理页面确认/补充 `mv_base_url`、`mv_api_key`、`tmdb_api_key` 与路径守卫参数（`staging_root`、`cloud_organize_root`、`mv3_strm_root`、`emby_strm_root`）。
3. 先点击「健康检查」与「Dry-Run 试跑」确认 MV3 连通性、`ffprobe` 可用性与选源结果，再开启「启用插件」。
