# mp-neo-go-plugins

[MoviePilot-Neo-Go](https://github.com/4Nest/moviepilot-neo-go) 的 Go 插件集合（Plugin API v1，`runtime: binary`）。

| 插件 | 版本 | 目录 |
| --- | --- | --- |
| DoubanSync（豆瓣想看） | 1.1.0 | [plugins/doubansync](plugins/doubansync) |
| MuvyoSubscribeRouter（Muvyo 完结订阅分流） | 1.0.1 | [plugins/muvyosubscriberouter](plugins/muvyosubscriberouter) |

## 插件说明

### DoubanSync

定时同步豆瓣用户的「想看」RSS，经 TMDB 匹配、媒体库与订阅查重后自动添加订阅。fork 自 ShowMak3r19/MoviePilot-Plugins，增加了豆瓣账号与 Emby 用户的绑定，来源与改动见 [UPSTREAM.md](UPSTREAM.md)。

`users` 配置用逗号分隔，每项支持两种写法：

| 写法 | 订阅归属 |
| --- | --- |
| `123456` | `default_username`（默认 `豆瓣想看`），不查询 Emby |
| `123456:alice` | Emby 用户 `alice`，不区分大小写，以 Emby 中的规范用户名为准 |

- Emby 调用失败，或任意一台 Emby 返回空用户列表时，名单视为不完整：名单里找不到的用户直接使用配置里写的用户名，并记录告警。
- 所有 Emby 都返回了用户列表但找不到该用户时，本轮跳过这个豆瓣账号，不建订阅也不标记已处理，修正后下一轮自动补上。
- 同一豆瓣 ID 重复出现时以第一个为准；`123456:` 这类缺少一侧的写法会被忽略并告警。
- 插件 ID 与存储命名空间仍为 `DoubanSync`，可直接覆盖上游版本，原有配置、历史和去重标记继续有效。

### MuvyoSubscribeRouter

监听新增订阅，对已完结剧集（及可选电影）优先走外置 Muvyo/MV3 的盘搜、转存、内封中文字幕门禁与云盘整理，失败时回退 PT。详见[插件 README](plugins/muvyosubscriberouter/README.md)。

## 构建

需要 Go 1.27 或更高版本。

```bash
go vet ./...
go test -race ./...

bash scripts/build.sh all                     # 打包全部插件
bash scripts/build.sh doubansync              # 只打包一个（参数为 plugins/ 下的目录名）
GOARCH_TARGET=arm64 bash scripts/build.sh all # 覆盖目标平台，默认 linux/amd64
```

产物为 `dist/<ID>-<version>-<goos>-<goarch>.tar.gz` 与 `dist/SHA256SUMS`。打包工具按各插件的 `manifest.yaml` 收集文件，并在打包后重新打开产物自检，任何一项不通过都会失败退出。

## 安装

在 MoviePilot-Neo-Go 的插件管理页面上传对应的 `.tar.gz`，再到插件详情页填写配置并启用。

## 许可

本仓库以 [GPL-3.0](LICENSE) 发布。构建依赖 `github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk`，由 Go module 在构建时下载，本仓库不包含其源码。
