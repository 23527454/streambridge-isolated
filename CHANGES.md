# 本修改版相对上游原仓库的改动

## 基线与来源

- 上游原仓库：[suoten/streambridge](https://github.com/suoten/streambridge)（[Gitee 镜像](https://gitee.com/suoten/streambridge)）
- 当前修改版：[23527454/streambridge-isolated](https://github.com/23527454/streambridge-isolated)
- 来源与授权说明：[NOTICE.md](NOTICE.md)
- 说明：上游原源码快照未带 `.git` 元数据；整理时保留了原项目的 README、部署文档和 `suoten/streambridge` 上游链接，并在文档顶部标注来源。上文链接所指的 Release / Docker 产物属于上游，不是本修改版发布。

## 新增与变更

### 1. 独立流管理（`internal/session`）

- 修改 [internal/session/manager.go](internal/session/manager.go)，新增 [internal/session/isolated.go](internal/session/isolated.go)。
- 保留原 `Manager.sessions` map、按 URL 扫描共享复用的 `Play` 逻辑、原 `Stop` 行为。
- 新增独立 `isolatedSessions`（按 streamId）与 `isolatedByKey`（按 `{sourceURL, clientID}`）map，并对独立 map 加锁。
- 独立 streamId 使用 `iso_` + 完整 UUID；共享 streamId 仍为 `stream_` + 12 位 UUID。
- `PlayIsolated` 以 `(sourceURL, clientId)` 幂等：相同 key 复用，不同 `clientId` 拉同一 URL 会各自创建输入源；停止后相同 key 可重新创建新流。
- `Stop` 只删共享 map；传入独立流 ID 时返回明确的类型错配错误。`StopIsolated` 只删独立 map；传入共享流 ID 时同样返回类型错配错误，二者互不误停。
- `StopIsolated` 等待会话分发循环结束再返回；分发退出时关闭订阅者 channel，并关闭 H265→H264 转码器、等待其 ffmpeg 子进程结束。
- 共享流和独立流统一计入 `performance.max_streams`，并通过配额预约计数处理并发创建；新增可选 `performance.max_isolated_streams`（默认 `0`，仅总额受 `max_streams` 约束）。
- `/api/streams` 原有字段保持兼容，仅追加 `isolated`；独立流额外追加 `clientId`。

### 2. HTTP 接口（`internal/server`）

- 修改 [internal/server/http.go](internal/server/http.go)：
  - `GET|POST /api/play-isolated?url=...&format=flv&clientId=...`（query 参数，沿用 `/api/play` 风格；不使用 JSON body）
  - `POST /api/stop-isolated?id=<iso-streamId>`（query 参数）
  - 成功响应在旧 `play` 字段基础上追加 `isolated: true`、`clientId` / `isolated: true`
  - 旧 `/api/stop` 传独立流 ID 返回 `409`；新 `/api/stop-isolated` 传共享流 ID 返回 `409`；重复关流返回 `404` 且无副作用
  - `/api/docs` 同步登记新端点
- 完善完整接口文档：[docs/ISOLATED_STREAM_API.md](docs/ISOLATED_STREAM_API.md)，包含 curl、`/api/streams` 示例、`clientId` 规则、资源消耗和清理语义。

### 3. 配置（`internal/config`）

- 修改 [internal/config/config.go](internal/config/config.go) 与 [configs/streambridge.yaml](configs/streambridge.yaml)：新增可选 `performance.max_isolated_streams`，默认 `0` 不改变旧配置行为。
- 未修改 `go.mod` / `go.sum`，未引入新的第三方依赖。
- 原代码中 `max_viewers_per_stream` 并未在订阅入口实际执行硬限制；为保持旧共享行为，本次未改变这一点，并在独立流文档中说明。

### 4. JavaScript SDK（增量）

- 修改 [sdk/javascript/streambridge.js](sdk/javascript/streambridge.js) 与服务端内嵌副本 [internal/server/web/streambridge.js](internal/server/web/streambridge.js)，版本升至 `1.4.0`。
- 新增 `StreamBridge.playIsolated(options)`（必须提供 `clientId`）、`startIsolatedStream(gateway, source, clientId, format?)`、`stopIsolatedStream(gateway, streamId)`。
- 原 `StreamBridge.play`、`startStream`、`startHLS`、`stopStream`、`listStreams` 的签名和默认调用路径保持不变；原 `play(...).destroy()` 仍调用 `/api/stop`；独立流 `playIsolated(...).destroy()` 调用 `/api/stop-isolated`。
- 更新 [sdk/README.md](sdk/README.md) 的增量示例与来源说明。

### 5. 测试与验收

- 新增 [internal/session/manager_test.go](internal/session/manager_test.go) 与 [internal/server/http_isolated_test.go](internal/server/http_isolated_test.go)。
- 覆盖：不同 `clientId` 独立；同 `url + clientId` 幂等；停止后重拉；共享流按 URL 复用不变；共享/独立双向误停保护；并发创建与重复停止；配额和失败回滚；`/api/streams` 字段兼容。
- 已执行 `go test ./...`、`go vet ./...`（Go 1.23.12），并通过本地 gortsplib RTSP 服务 + ffmpeg 视频测试源完成真实 RTSP 端到端验证（两个独立上游连接、单停不影响另一个、共享复用、双向错误关闭保护、幂等与停止后重拉）。
- 真实 RTSP 验证使用视频测试源与本地 RTSP 服务，未使用真实摄像头；音频轨和 H265 ffmpeg 转码路径未在真实源上单独验证。默认 `enable_h265_transcode: false` 不启动 ffmpeg。

### 6. 构建与产物

- 新增 [scripts/build_all.sh](scripts/build_all.sh) 与 [scripts/build_all.ps1](scripts/build_all.ps1)：使用 `CGO_ENABLED=0` 交叉编译，产出 `dist/` 下的 Linux amd64/arm64、Windows amd64/arm64 及 macOS amd64/arm64，并生成 `dist/SHA256SUMS.txt`。
- 当前 `dist/` 已包含预编译产物及其 SHA-256 校验清单，已纳入仓库版本管理。
- Linux 产物为静态 ELF；目标机如启用 H265 转码，仍需自行安装对应架构的外部 `ffmpeg`，默认配置不依赖 ffmpeg。

## 兼容性摘要

- 原 `/api/play`、`/api/stop`、`/api/streams` 已有字段语义与默认行为保持不变。
- 仅旧 `/api/stop` 行为有一处必要的错误语义增强：传入独立流 ID 时不再把它当作普通未知 ID，而是返回 `409` 并明确说明应使用新接口；不会停止独立流。
- 独立流使用独立 map / key / ID 命名空间；共享流的 key 生成和 URL 复用逻辑未改。

## 维护说明

- 本修改版独立维护，与上游原项目非官方关联。
- 合并上游更新时，应保留本文件与 `README` 顶部的来源说明，并确认独立流测试仍通过。
