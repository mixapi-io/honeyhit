# HoneyHit 接口约定 v1

HoneyHit 是一套可独立部署的凭据诱饵服务。调用方登记专门生成的 SSH 密码、API Key 或 URL 令牌，HoneyHit 记录命中时间、来源和请求详情，供调用方增量拉取。第 5 节以 [MixAPI 算力共享](https://mixapi.io/) 的仁王盾为例，介绍如何用这些事件复核上游渠道的异常访问。

## 0. 设计边界

- **渠道归属由调用方保管。** 登记时只需提供 `bait_id`、类型和诱饵值。调用方应随机生成 `bait_id`，避免在标识或诱饵值中写入供应商名称。
- **只存命中，不存噪音。** 没对上任何诱饵的访问（扫描器爆破等）不落明细，只按天计数。
- **不做判定。** HoneyHit 只如实记录命中事件；「即时访问 / 事后使用」等判定由调用方结合投放时间完成。
- **单机自包含。** 一个二进制 + 一个本地 SQLite 文件，可部署在任意 VPS；同一调用方可接多台 HoneyHit。

## 1. 端口与对外诱饵面

| 监听 | 默认 | 用途 | 鉴权 |
|---|---|---|---|
| `baits.ssh.listen` | `:22` | SSH 诱饵 | 无（公网） |
| `baits.http.listen` | `127.0.0.1:8080`（明文 HTTP，由前置 nginx 终结 HTTPS） | URL 诱饵、API key 诱饵 | 无（公网经 nginx） |
| `admin.listen` | `127.0.0.1:8443`（明文 HTTP，示例配置监听 `0.0.0.0:8443`） | 管理接口（第 3 节） | IP 白名单 + Bearer token |

真实 SSH 管理口须改到其他端口并仅放行运维 IP，由部署方在系统层处理，不属于 HoneyHit。

### 1.1 SSH 诱饵

- 服务端 banner 仿 `SSH-2.0-OpenSSH_8.9p1 Ubuntu-3ubuntu0.10`，host key 首次启动生成并持久化（换机器后不变需手工迁移）。
- 只开放 `password` 认证；**所有密码一律认证失败**（失败前随机延迟 0.5–2s），`publickey` 与其他方式直接拒绝。单连接最多 6 次尝试，之后断开。
- 匹配：**只按密码匹配**，与用户名无关（盗用者可能换 `ubuntu`/`admin` 尝试）；用户名照实记录。
- v1 不提供假 shell，不记录命令。

### 1.2 HTTP 诱饵

- HTTPS 由前置 nginx 终结（证书、80→443 跳转均由 nginx 处理，参考 `deploy/nginx.conf.example`），HoneyHit 只监听明文 HTTP。
- 客户端地址：直连对端在 `baits.http.real_ip_from` 内时取 `X-Real-IP` / `X-Real-Port`（这两个头不计入明细 `headers`），否则取 TCP 对端地址，伪造的这两个头原样留在明细里。
- 响应头 `Server: nginx`，任何路径都不暴露 HoneyHit 身份。
- **API key 诱饵：** 路径 `/v1/*`（任意方法）。从以下位置取候选 key，任一与已登记的 `api_key` 完全相等即命中：
  - `Authorization: Bearer <key>`
  - `x-api-key` / `api-key` / `x-goog-api-key` 头
  - 查询参数 `key`

  无论是否命中都返回同一个 401（OpenAI 风格）：

  ```json
  {"error":{"message":"Incorrect API key provided.","type":"invalid_request_error","param":null,"code":"invalid_api_key"}}
  ```
- **URL 诱饵：** 对请求路径按 `/` 切段，任一段与已登记的 `url_token` 完全相等即命中（例如 `https://<host>/<token>/config.yml`、`https://<host>/share/<token>`，路径其余部分由调用方自由拼装）。不论是否命中都返回 nginx 风格 404 页面。
- 同一请求同时满足两类时各记一条。

### 1.3 去抖与上限

- 同一 `bait_id` + 同一 `source_ip` + 同一 `channel` 在 10 秒内只记第一条，其余丢弃并计入 `suppressed_total`。
- 单个诱饵每天最多记录 1000 条，超出部分丢弃并计数。
- 命中明细至少保留 400 天。

## 2. 诱饵值格式

匹配一律**精确、区分大小写**。值由调用方生成；同一 `kind` 下值必须全局唯一。

| kind | 约束 | 调用方生成建议 |
|---|---|---|
| `ssh_password` | 8–64 个可打印 ASCII，不含空白 | 像真人设的，如 `Nginx@2026xk7` |
| `api_key` | 20–200 个可打印 ASCII，不含空白 | 仿中转站 `sk-` + 48 位小写 hex |
| `url_token` | 16–64 位 `[A-Za-z0-9_-]` | 22 位 base64url 随机串 |

## 3. 管理接口

- 基址：`http://<admin_host>:<admin_port>/api/v1`（明文 HTTP；管理口只应经 Tailscale 等已加密的内网访问，不对公网开放）
- 鉴权：`Authorization: Bearer <token>`（常量时间比较）；新库省略 `admin.allow` 时允许所有 IP，设置白名单后对名单外的来源直接断开连接（不返回 HTTP 响应）。
- 请求/响应均为 `application/json; charset=utf-8`；时间一律 RFC 3339、UTC、毫秒精度（如 `2026-10-01T08:30:12.345Z`）。HoneyHit 所在机器必须开启 NTP，调用方会用这些时间与投放时间比较。
- 错误统一格式：

  ```json
  {"error":{"code":"bait_conflict","message":"bait_id already registered with different value"}}
  ```

  | HTTP | code | 含义 |
  |---|---|---|
  | 400 | `invalid_request` | 字段缺失或格式不符第 2 节 |
  | 401 | `unauthorized` | token 错误 |
  | 404 | `not_found` | 资源不存在 |
  | 409 | `bait_conflict` | 同 `bait_id` 内容不同，或同 `kind` 的值已被其他 `bait_id` 占用 |
  | 413 | `too_many_items` | 单次登记超过 100 条 |
  | 500 | `internal` | 内部错误，可重试 |

### 3.1 `GET /info` —— 服务信息与诱饵面地址

调用方据此拼装请求文本，不需要在自己那边另配诱饵域名/IP。

响应 200：

```json
{
  "service": "honeyhit",
  "version": "1.0.0",
  "instance_id": "c7f3e1d2",
  "now": "2026-10-01T08:30:12.345Z",
  "surfaces": {
    "ssh":  {"host": "203.0.113.10", "hosts": ["203.0.113.10", "ssh.example.com"], "port": 22},
    "http": {"base_urls": ["https://cdn-mirror-example.net"]}
  },
  "counters": {
    "baits_total": 42,
    "hits_total": 3,
    "unmatched_ssh_attempts_today": 18234,
    "unmatched_http_requests_today": 912,
    "suppressed_total": 7
  }
}
```

- `instance_id` 随 SQLite 数据库持久化。迁移时沿用原库可保留实例标识。启用新库时，调用方应使用新实例对应的游标。
- `surfaces.ssh.hosts` 按配置顺序列出 `baits.ssh.advertised_hosts`，共用 `surfaces.ssh.port` 指定的监听端口。
- `surfaces.ssh.host` 保留给旧客户端，取列表第一项。SSH 关闭时，`hosts` 为 `[]`，`host` 为空串，`port` 为 `0`。
- `surfaces.http.base_urls` 按 `baits.http.advertised_hosts` 顺序返回 HTTPS 地址，HTTP 关闭时为 `[]`。

### 3.2 `POST /baits` —— 登记诱饵（批量、幂等）

请求：

```json
{
  "baits": [
    {"bait_id": "b_01J9Z8K3QW7M5X2N4P6R8T0V1A", "kind": "ssh_password", "value": "Nginx@2026xk7"},
    {"bait_id": "b_01J9Z8K3QW7M5X2N4P6R8T0V1B", "kind": "api_key",      "value": "sk-3f9c…（48 位 hex）"},
    {"bait_id": "b_01J9Z8K3QW7M5X2N4P6R8T0V1C", "kind": "url_token",    "value": "q7Hn2xV9cK4mP1sT8wZ3bA"}
  ]
}
```

- `bait_id`：1–64 位 `[A-Za-z0-9_-]`，调用方生成。
- 单次最多 100 条；**整批原子**：任一条校验失败或冲突，整批不落库。
- 幂等：同一 `bait_id` 且 `kind`、`value` 完全相同的重复登记返回 200，`created_at` 保持首次值，`created` 为 `false`。调用方超时后可直接重发。

响应 200：

```json
{
  "baits": [
    {"bait_id": "b_01J9Z8K3QW7M5X2N4P6R8T0V1A", "kind": "ssh_password", "created": true, "created_at": "2026-10-01T08:30:12.345Z"},
    {"bait_id": "b_01J9Z8K3QW7M5X2N4P6R8T0V1B", "kind": "api_key",      "created": true, "created_at": "2026-10-01T08:30:12.345Z"},
    {"bait_id": "b_01J9Z8K3QW7M5X2N4P6R8T0V1C", "kind": "url_token",    "created": true, "created_at": "2026-10-01T08:30:12.345Z"}
  ]
}
```

登记成功即生效：返回 200 之后发生的访问一定能被匹配。调用方必须**先登记成功、再投放**。

### 3.3 `GET /baits/{bait_id}` —— 查询单个诱饵

用于对账。响应 200：

```json
{"bait_id": "b_01J9Z8K3QW7M5X2N4P6R8T0V1A", "kind": "ssh_password", "created_at": "2026-10-01T08:30:12.345Z", "hit_count": 2, "last_hit_at": "2026-10-04T19:02:44.120Z"}
```

响应中不回显 `value`。不存在时返回 404 `not_found`。

v1 不提供删除或停用：诱饵可能在数月后才被使用，应长期有效。

### 3.4 `GET /hits?after=<hit_id>&limit=<n>` —— 增量拉取命中

- `after`：上次拉到的最大 `hit_id`，首次传 `0`。
- `limit`：1–1000，默认 500。
- `hit_id` 为正整数，**严格递增、按提交顺序分配**（单写者），所以 `after` 游标不会漏掉晚提交的记录。调用方按 `hit_id` 幂等入库，重复拉取无副作用。

响应 200：

```json
{
  "hits": [
    {
      "hit_id": 101,
      "bait_id": "b_01J9Z8K3QW7M5X2N4P6R8T0V1A",
      "kind": "ssh_password",
      "channel": "ssh",
      "observed_at": "2026-10-04T19:02:44.120Z",
      "source_ip": "198.51.100.23",
      "source_port": 51544,
      "ssh": {
        "username": "root",
        "client_version": "SSH-2.0-libssh2_1.10.0",
        "attempt_in_conn": 1
      }
    },
    {
      "hit_id": 102,
      "bait_id": "b_01J9Z8K3QW7M5X2N4P6R8T0V1B",
      "kind": "api_key",
      "channel": "http",
      "observed_at": "2026-10-05T02:11:09.004Z",
      "source_ip": "192.0.2.77",
      "source_port": 40122,
      "http": {
        "host": "cdn-mirror-example.net",
        "method": "POST",
        "path": "/v1/chat/completions",
        "query": "",
        "matched_in": "authorization",
        "user_agent": "OpenAI/Python 1.51.0",
        "headers": {"content-type": "application/json", "x-forwarded-for": "10.0.0.5"},
        "body_size": 213,
        "body_sha256": "9f2c…",
        "body_preview": "{\"model\":\"gpt-4o\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}"
      }
    }
  ],
  "next_after": 102,
  "has_more": false
}
```

字段说明：

- `channel`：`ssh` | `http`。
- `ssh.attempt_in_conn`：本连接内的第几次密码尝试（1 起）。
- `http.matched_in`：`authorization` | `x-api-key` | `api-key` | `x-goog-api-key` | `query_key` | `path`。
- `http.headers` 中的头名称转为小写，多值以 `, ` 连接。服务移除 `authorization`、`cookie`、本次请求中所有命中 API Key 的头，以及来自可信代理的 `x-real-ip` 和 `x-real-port`。
- `http.path` 保留完整路径，可能含 URL 诱饵。查询参数 `key` 命中时，服务会移除对应的 `key` 参数。路径、其他参数、请求头和正文预览都应按敏感数据处理。
- `http.body_preview`：请求体前 4 KiB（按 UTF-8 截断，非 UTF-8 内容做 base64 并加前缀 `base64:`）。
- 没有新命中时返回 `{"hits": [], "next_after": <after>, "has_more": false}`。

### 3.5 `GET /healthz` —— 存活探测

不需要 token（仍受 IP 白名单约束）。正常返回 200 `{"ok":true}`；SQLite 不可写或任一监听失败返回 503。

### 3.6 `GET /baits` —— 诱饵列表

支持 `q`（区分大小写的 `bait_id` 片段）、`kind`、`limit`（默认 25，范围 1 到 1000）和 `offset`（默认 0，非负整数）。按 `created_at` 降序、`bait_id` 升序返回。每项与单条诱饵查询相同，不返回 `value`。

```json
{
  "baits": [
    {"bait_id":"demo_01","kind":"url_token","created_at":"2026-10-01T08:00:00.000Z","hit_count":0,"last_hit_at":null}
  ],
  "has_more": false
}
```

### 3.7 后台设置

以下接口均需管理令牌。修改接口使用完整 JSON 对象，最大 64 KiB。

| 接口 | 说明 |
| --- | --- |
| `GET /settings` | 返回 `allow`、`http` 和 `ssh`，服务对象包含配置、实际状态 `running` 和可选的启动错误 `error`。不返回管理令牌 |
| `PUT /settings/services/http` | 替换 HTTP 配置，返回更新后的服务对象 |
| `PUT /settings/services/ssh` | 替换 SSH 配置，字段同 HTTP，省略 `real_ip_from` |
| `PUT /settings/allow` | 请求和响应均形如 `{"allow":["127.0.0.1","::1"]}`，需保留当前连接来源 |
| `PUT /settings/token` | 请求为 `{"token":"<新管理令牌>"}`，成功返回 `{"ok":true}`，旧令牌立即失效 |

例如，向 `PUT /settings/services/http` 提交以下配置即可启用本机 HTTP 服务。

```json
{
  "enabled": true,
  "listen": "127.0.0.1:8080",
  "advertised_hosts": ["localhost"],
  "real_ip_from": ["127.0.0.1/32", "::1/128"]
}
```

设 `enabled` 为 `false` 可停止服务。只提交配置字段，不提交 `running` 或 `error`。监听冲突返回 `409 listen_failed` 并保留原配置。`GET /info` 只公布运行中的服务。

## 4. HoneyHit 配置项

HoneyHit 从当前工作目录的 `app.yaml` 读取 `admin.listen` 和 `database.path`。在管理地址根路径登录 Web 后台配置服务、访问白名单及管理令牌。详见[配置和旧版本迁移说明](config.md)。

## 5. MixAPI 仁王盾接入案例

MixAPI 在本地生成诱饵并通过 `POST /baits` 登记，保存渠道对应关系后才发送模型检测请求。HoneyHit 记录命中，MixAPI 每 5 分钟按实例调用 `GET /hits` 增量同步，再依据命中时间和原请求时间线分类。

[查看 MixAPI 仁王盾接入流程](mixapi.md)，了解投放与送达状态、分页游标、命中早于响应结束时的处理，以及即时访问和事后使用的判定规则。

## 6. 版本

接口路径带 `/api/v1`。字段只增不改；破坏性变更走 `/api/v2`，并在本文件记录。
