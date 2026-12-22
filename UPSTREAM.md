# 上游来源

## DoubanSync 与 internal/webui

- 仓库：https://github.com/ShowMak3r19/MoviePilot-Plugins
- commit：`9d195396d6d28b71680478f7c73209cdf91456d6`
- 许可：GPL-3.0（上游 `LICENSE.md`，原文即本仓库的 `LICENSE`）
- fork 日期：2026-12-22
- 署名：DoubanSync 的 Go 版作者为 ShowMak3r19，移植自 [jxxghp/MoviePilot-Plugins](https://github.com/jxxghp/MoviePilot-Plugins)

| 上游路径 | 本仓库路径 | 状态 |
| --- | --- | --- |
| `plugins.go/doubansync/main.go` | `plugins/doubansync/main.go` | 已修改 |
| `plugins.go/doubansync/main_test.go` | `plugins/doubansync/main_test.go` | 已修改 |
| `plugins.go/doubansync/manifest.yaml` | `plugins/doubansync/manifest.yaml` | 已修改 |
| `plugins.go/internal/webui/*.go` | `internal/webui/*.go` | 未修改 |

`plugins/doubansync/binding_test.go` 为本仓库新增。

### 改动摘要（1.0.5 → 1.1.0，2026-12-22，lml249）

- `users` 每项支持 `豆瓣ID:Emby用户名`，订阅归属到绑定的 Emby 用户；老格式 `豆瓣ID` 继续可用。
- 新增配置 `default_username`，默认 `豆瓣想看`，即上游原先写死的用户名。
- 历史记录新增可选字段 `username`，面板历史与订阅通知显示归属用户。
- 版本号改为只从内嵌的 `manifest.yaml` 读取。
- RSS 拉取函数可在测试中替换。
- `main_test.go` 只加了文件头，并把测试数据里的豆瓣用户名换成 `example`，断言未变。
- import 路径改为本仓库 module。

## MuvyoSubscribeRouter

lml249 自有项目，由原 `muvyo-subscribe-router` 仓库的 Go 版迁入，不涉及第三方上游。
