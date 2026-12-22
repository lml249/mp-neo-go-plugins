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
bash scripts/build.sh registry                # 打包全部插件并生成 registry.json
GOARCH_TARGET=arm64 bash scripts/build.sh all # 覆盖目标平台，默认 linux/amd64
```

产物为 `dist/<ID>-<version>-<goos>-<goarch>.tar.gz` 与 `dist/SHA256SUMS`。打包工具按各插件的 `manifest.yaml` 收集文件，并在打包后重新打开产物自检，任何一项不通过都会失败退出。

构建可复现：同一份源码用同一版本的 Go 构建，得到的 `.tar.gz` 逐字节相同，与构建时间、目录和 git 状态无关。打包工具会固定 `GOAMD64=v1`（其他架构同样取固定基线，如 `GOARM64=v8.0`、`GOARM=7`），清空 `GOFLAGS`、`GOEXPERIMENT`，并忽略 `go env -w` 的设置和 `go.work`，所以本机 Go 环境不影响产物。换用其他 Go 版本时哈希会变；当前 `registry.json` 对应的包由 Go 1.27.4 构建，也可用 `go version <二进制>` 查看。

## 安装

推荐按下一节添加插件源后在插件市场安装，后续可直接升级。也可以在插件管理页面手动上传 `.tar.gz`。安装后到插件详情页填写配置并启用。

## 作为插件源使用

在 Web UI 的插件源设置中添加：

```text
https://raw.githubusercontent.com/lml249/mp-neo-go-plugins/main/registry.json
```

- 目前只提供 `linux/amd64` 的安装包，其他平台请自行构建。
- 本仓库的 DoubanSync 与 ShowMak3r19/MoviePilot-Plugins 中的插件同 ID。如果已添加那个源，建议停用，以免升级时被另一个版本覆盖。

### 发布新版本

1. 修改插件并提升 `manifest.yaml` 中的 `version`。已发布的版本不可变，内容有任何变化都要用新版本号。
2. 打包并生成索引：`bash scripts/build.sh registry`。仓库现有的 `registry.json` 视为已发布版本的依据：同一版本的 `sha256` 或 `size` 有变化时会报错退出，不改写索引。遇到这种情况应升级版本号；如果是 Go 版本不同造成的，请换回原来的 Go 版本。
3. 提交源码与 `registry.json`。提交后重新执行 `bash scripts/build.sh all`，确认 `dist/SHA256SUMS` 与 `registry.json` 中的 `sha256` 一致。
4. 为每个有新版本的插件打独立 tag `<ID>-v<version>`（如 `DoubanSync-v1.1.0`）并推送该 tag，再基于它创建 Release，上传 `dist/<ID>-<version>-linux-amd64.tar.gz`。没有新版本的插件不要重复发布，也不要替换已有资产。创建后把资产下载回来，核对其 `sha256` 与 `registry.json` 一致。
5. 推送 `main`。放在最后是因为 `registry.json` 一旦生效，其中的下载地址就必须可用。

`registry.json` 的 `updated_at` 取生成时 HEAD 的提交时间，即发布提交的上一个提交，不取当前时间，因此同一提交上重复生成的结果相同。提交后不需要再重新生成。

## 许可

本仓库以 [GPL-3.0](LICENSE) 发布。构建依赖 `github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk`，由 Go module 在构建时下载，本仓库不包含其源码。
