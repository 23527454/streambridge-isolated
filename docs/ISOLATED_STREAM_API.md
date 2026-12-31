# StreamBridge 独立拉流 / 独立关流 API

> **来源说明**：本文档描述的独立流接口是本仓库在 [suoten/streambridge](https://github.com/suoten/streambridge)（上游原仓库）基础上新增的修改，不属于上游官方功能；当前修改版仓库为 [23527454/streambridge-isolated](https://github.com/23527454/streambridge-isolated)。原有共享流接口及其字段语义保持上游行为不变。完整来源与改动见 [NOTICE.md](../NOTICE.md) 与 [CHANGES.md](../CHANGES.md)。

本文档描述在原有共享拉流能力之上新增的“独立流”接口。原有 `/api/play`、`/api/stop`、`/api/streams` 的旧字段、共享复用逻辑和 JavaScript SDK 的 `play`/`stopStream` 默认行为保持不变。独立与否由调用方是否调用新接口决定。

## 1. 新旧接口区别

| 能力 | 共享流（原接口，不变） | 独立流（新增） |
|------|------------------------|----------------|
| 拉流 | `GET /api/play?url=...&format=flv` | `GET /api/play-isolated?url=...&format=flv&clientId=...`（`POST` + 相同 query 也可） |
| 关流 | `POST /api/stop?id=<streamId>` | `POST /api/stop-isolated?id=<streamId>` |
| 复用键 | 仅 `url`（原有扫描逻辑未改） | `(url, clientId)` 精确匹配 |
| streamId | `stream_` + 12 位 UUID | `iso_` + 完整 UUID |
| 存储 | 原 `Manager.sessions` map | 独立 `isolatedSessions` / `isolatedByKey` map |
| `/api/streams` 标记 | `"isolated": false` | `"isolated": true`，并追加 `"clientId"` |

新接口沿用仓库现有 API 的 **query 参数风格**，不使用 JSON 请求体：

- 与 `GET /api/play` 对齐，`GET /api/play-isolated` 是首选形式。
- 同时接受 `POST /api/play-isolated`，参数仍放在 URL query 中（兼容习惯用 POST 的调用方）。
- `POST /api/stop-isolated` 与 `POST /api/stop` 一样从 query 读取 `id`。

## 2. 独立拉流

### 请求

```http
GET /api/play-isolated?url=<source-url>&format=flv&clientId=<unique-client-id>
```

`POST /api/play-isolated?...` 参数完全相同，同样只用 query。

| 参数 | 必填 | 说明 |
|------|------|------|
| `url` | 是 | 与 `/api/play` 相同的输入 URL 和协议校验，例如 `rtsp://...`、`rtsps://...`、`rtmp://...` |
| `clientId` | 是 | 调用方定义的唯一客户端/会话 ID，规则见第 5 节 |
| `format` | 否 | 与 `/api/play` 一样原样回显，默认 `flv`；不改变流创建方式 |

### 成功响应

与原 `/api/play` 的 `wsUrl`、`streamId`、`format`、`source` 全部兼容，并追加 `isolated` 和 `clientId`：

```json
{
  "wsUrl": "ws://127.0.0.1:8080/ws/iso_2f6f8d0a-5dd1-4f0e-8b37-4ac6f3d79d1e",
  "streamId": "iso_2f6f8d0a-5dd1-4f0e-8b37-4ac6f3d79d1e",
  "format": "flv",
  "source": "rtsp://192.168.1.64:554/Streaming/Channels/101",
  "isolated": true,
  "clientId": "page-tab-7f3a"
}
```

- 返回的 `wsUrl` 可直接用于原 WebSocket-FLV 播放路径；该 `streamId` 也能用于 `/live/<streamId>`、`/hls/<streamId>.m3u8`、`/whep/<streamId>` 和 `/api/stats?id=<streamId>`。
- 相同 `url + clientId` 重复调用（包括并发调用）返回同一个 `streamId`，不会创建第二条上游流。
- 不同 `clientId` 即使 `url` 完全相同，也会创建不同的 `streamId`、不同的 `Session` 和不同的输入源实例。
- 复用判断使用调用方传入的原始 `url` 字符串与 `clientId`，不做 URL 规范化或 `clientId` 去空格。

### 错误响应

沿用仓库统一错误 JSON：

```json
{"error": true, "code": 400, "reason": "缺少 clientId 参数"}
```

常见状态码：缺少/非法参数 `400`；方法错误 `405`；输入源启动失败或达到流数上限 `500`。

### curl 示例

```bash
# 页面 A 独立拉流
curl -sS -G 'http://127.0.0.1:8080/api/play-isolated' \
  --data-urlencode 'url=rtsp://192.168.1.64:554/Streaming/Channels/101' \
  --data-urlencode 'format=flv' \
  --data-urlencode 'clientId=page-a'

# 页面 B 独立拉流（同一 RTSP，另一个 clientId）
curl -sS -G 'http://127.0.0.1:8080/api/play-isolated' \
  --data-urlencode 'url=rtsp://192.168.1.64:554/Streaming/Channels/101' \
  --data-urlencode 'format=flv' \
  --data-urlencode 'clientId=page-b'

# POST + query 别名也可用
curl -sS -X POST -G 'http://127.0.0.1:8080/api/play-isolated' \
  --data-urlencode 'url=rtsp://192.168.1.64:554/Streaming/Channels/101' \
  --data-urlencode 'clientId=page-c'
```

（`curl -X POST -G` 会把 `--data-urlencode` 参数拼到 URL query；服务端不读取 JSON body。）

## 3. 独立关流

### 请求

```http
POST /api/stop-isolated?id=<iso-streamId>
```

### 成功响应

```json
{"status": "stopped", "id": "iso_2f6f8d0a-5dd1-4f0e-8b37-4ac6f3d79d1e", "isolated": true}
```

### curl 示例

```bash
curl -sS -X POST -G 'http://127.0.0.1:8080/api/stop-isolated' \
  --data-urlencode 'id=iso_2f6f8d0a-5dd1-4f0e-8b37-4ac6f3d79d1e'
```

### 错误与重复调用

- 传入共享流 `stream_...` ID：返回 `409 Conflict`，`reason` 明确说明“是共享流，请使用 /api/stop”，**不会停止该共享流**。
- 传入不存在的 ID、已停止的独立流 ID，或重复并发关流中非首次的请求：返回 `404 Not Found`，无副作用。重复调用是安全的，不会崩溃或二次清理。
- 旧 `POST /api/stop?id=<iso-...>`：返回 `409 Conflict`，`reason` 明确说明“是独立流，请使用 /api/stop-isolated”，**不会停止该独立流**。
- 停止一个独立流不会关闭其他 `clientId` 的独立流，也不会关闭共享流。
- 拉流时输入源启动失败会在返回前释放配额；停止后可以用同一 `url + clientId` 重新拉流，并获得新的 `iso_` streamId。

## 4. `/api/streams` 与隔离规则

`/api/streams` 返回共享流和独立流的合并列表。旧字段 `id`、`source`、`type`、`viewers`、`uptime`、`frames`、`bytesIn`、`videoCodec`、`audioCodec` 的名称和语义不变，仅追加字段：

```json
[
  {
    "id": "stream_12ab34cd56ef",
    "source": "rtsp://192.168.1.64:554/Streaming/Channels/101",
    "type": "rtsp",
    "viewers": 2,
    "uptime": 18,
    "frames": 450,
    "bytesIn": 123456,
    "videoCodec": "h264",
    "audioCodec": "aac",
    "isolated": false
  },
  {
    "id": "iso_2f6f8d0a-5dd1-4f0e-8b37-4ac6f3d79d1e",
    "source": "rtsp://192.168.1.64:554/Streaming/Channels/101",
    "type": "rtsp",
    "viewers": 1,
    "uptime": 7,
    "frames": 175,
    "bytesIn": 45678,
    "videoCodec": "h264",
    "audioCodec": "aac",
    "isolated": true,
    "clientId": "page-a"
  }
]
```

隔离规则：

1. 独立流只保存在独立 map 和独立 key 空间中，不参与旧 `/api/play` 的按 URL 扫描复用。
2. 独立流 ID 使用 `iso_` 前缀，共享流仍使用 `stream_` 前缀，ID 不会相撞。
3. `Manager.Get` 仍可同时找到两类流，因此已有播放出口（WebSocket-FLV、HTTP-FLV、HLS、WHEP、stats）对独立流可用。
4. `Stop` 仅查/删共享 map；`StopIsolated` 仅查/删独立 map。两条路径不会互删。
5. 同一 `clientId` 的多个浏览器观看者仍然共享这一条独立流；需要每个观看者各自一条上游流时，必须给每个观看者不同的 `clientId`。

## 5. `clientId` 规则

- 必填，服务端不会自动生成或回退为空值。
- 必须是合法 UTF-8，长度 1–128 个 Unicode 字符。
- 不能是纯空白，不能包含控制字符；不会自动 trim，前后空格也会作为 key 的一部分。
- 建议使用随机 UUID、`tab-<uuid>` 或“用户 ID + 页面实例 ID”。只要在相同 `url` 下唯一，就能得到不同独立流。
- 相同 `url + clientId` 是幂等键；不同 `url` 相同 `clientId` 会创建不同独立流。

## 6. 资源消耗与限制

- 每个独立流会独立调用输入源并占用一条上游连接、解码/缓冲和分发 goroutine；两个不同 `clientId` 拉同一 RTSP 会建立两个独立上游连接，而不是共享一条。
- 启用 H265→H264 转码且目标机有 `ffmpeg` 时，每个 H265 独立流会各自拥有一个 ffmpeg 子进程；默认 `enable_h265_transcode: false` 时不会启动 ffmpeg。
- `performance.max_streams` 是共享流 + 独立流的总数上限；独立流不会绕过它。并发 `/api/play` 和 `/api/play-isolated` 通过配额预约计数，不能同时超卖。
- 新增可选配置 `performance.max_isolated_streams`（默认 `0`）：
  ```yaml
  performance:
    max_streams: 500
    max_isolated_streams: 20   # 可选；0 表示不额外限制，仍受 max_streams 约束
    max_viewers_per_stream: 50
  ```
- 为保持旧行为，本次没有改变原代码对 `max_viewers_per_stream` 的实际执行方式：基线代码只声明了该配置，并未在订阅入口执行硬限制；独立流沿用相同的现有订阅路径，因此同样没有新增观看者数量拒绝逻辑。不要把该配置当作已经生效的硬限制。
- 不修改 `go.mod`，不引入第三方依赖；ffmpeg 仍只作为可选的外部转码依赖，目标机需把对应架构的 ffmpeg 放在 PATH。

## 7. 停止清理要求与行为

`POST /api/stop-isolated` 成功返回前会执行：

1. 在独立 map 中原子删除 streamId 记录与 `(url, clientId)` 幂等键，并释放配额；其他独立流和共享流不受影响。
2. 取消该会话的 context，调用其 `Source.Stop()` 关闭上游连接/读取。
3. 关闭并移除该会话的全部订阅者 channel，使 WebSocket-FLV、HTTP-FLV、HLS/WHEP 消费者退出；WebRTC 转发 goroutine 随后关闭对应 PeerConnection。
4. 等待该会话分发 goroutine 结束；分发退出时同步关闭 H265→H264 `Transcoder`，取消并等待 ffmpeg 子进程退出。正常清理在返回前完成。
5. 清理超时上限为 10 秒；超时会返回 500 并在错误中说明已从管理器移除但后台清理超时，不会留下可被再次误停的 map 记录。

旧 `/api/stop` 仍保持原来的异步清理语义（原实现不等待分发退出），仅用于共享流；这不是本次新增独立流的清理路径。

## 8. JavaScript SDK 最小增量

浏览器 SDK 位于 [`sdk/javascript/streambridge.js`](../sdk/javascript/streambridge.js)，服务端内嵌副本位于 [`internal/server/web/streambridge.js`](../internal/server/web/streambridge.js)。版本常量更新为 `1.4.0`，以下原 API 不变：

```js
// 旧页面继续完全按原方式使用
const player = StreamBridge.play({ container: '#player', source: rtspUrl });
// player.destroy() 内部仍调用旧的 /api/stop
```

需要独立流的新页面只改调用方法，并传 `clientId`：

```js
const player = StreamBridge.playIsolated({
  container: '#player',
  source: 'rtsp://192.168.1.64:554/Streaming/Channels/101',
  mode: 'auto',              // auto 默认 FLV；也支持 hls / webrtc（H265 转码仍受原配置影响）
  clientId: 'tab-' + crypto.randomUUID(),
  onError: (err) => console.error(err),
});
// 关闭页面/组件时：
player.destroy();            // 独立 Player 自动调用 /api/stop-isolated
```

增量导出的底层方法：

```js
const info = await StreamBridge.startIsolatedStream(gateway, source, clientId, 'flv');
await StreamBridge.stopIsolatedStream(gateway, info.streamId);
```

- 原有 `StreamBridge.play`、`startStream`、`startHLS`、`stopStream`、`listStreams` 的函数签名和默认路径未改；没有旧的 `StreamBridge.stop` 方法被改名或改写。
- 新增 `playIsolated`、`startIsolatedStream`、`stopIsolatedStream`；`playIsolated` 需要 `options.clientId`，否则同步抛错。
- `playIsolated(...).destroy()` 走 `/api/stop-isolated`；`mode: 'hls'`/自动回退 HLS 时仍使用同一独立 streamId 的 `/hls/<streamId>.m3u8`，不会改回共享 `/hls/play`。
- 原有 `play(...).destroy()` 仍走 `/api/stop`，不会误停独立流。

对于不走 SDK 的前端，最小改动就是：把 `GET /api/play?...` 改成 `GET /api/play-isolated?...&clientId=<唯一值>`，并由页面实例保存返回的 `streamId`；页面销毁时把 `POST /api/stop?id=<id>` 改成 `POST /api/stop-isolated?id=<id>`。不要把旧页面的 `play/stop` 全局替换，只有需要独立上游连接的页面才切换。

## 9. 测试覆盖

仓库新增：

- `internal/session/manager_test.go`：同一 RTSP URL 不同 `clientId` 独立、同 key 并发幂等、停止后重拉、重复/并发停止、共享/独立双向误停保护、配额与失败回滚。
- `internal/server/http_isolated_test.go`：直接请求 `/api/play-isolated`、`/api/stop-isolated`、`/api/streams`、`/api/play`、`/api/stop` 的 HTTP 层端到端测试（使用注入的 RTSP 输入源替身，不依赖真实摄像头）。

执行：

```bash
CGO_ENABLED=0 go test ./...
CGO_ENABLED=0 go vet ./...
```

HTTP 测试覆盖了需求中的 6 组用例；该自动化测试的“RTSP”是经真实路由/参数校验/Manager 路径的进程内替身输入源，不建立真实 RTSP 网络连接。真实摄像头/RTSP 服务器验证仍需在目标现场执行。
