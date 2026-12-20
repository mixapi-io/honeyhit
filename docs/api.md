# HoneyHit 接口约定 v1

HoneyHit 是一套可独立部署的凭据诱饵服务。调用方登记专门生成的 SSH 密码、API Key 或 URL 令牌，HoneyHit 记录命中时间、来源和请求详情，供调用方增量拉取。第 5 节以 [MixAPI 算力共享](https://mixapi.io/) 的仁王盾为例，介绍如何用这些事件复核上游渠道的异常访问。

## 0. 设计边界

- **渠道归属由调用方保管。** 登记时只需提供 `bait_id`、类型和诱饵值。调用方应随机生成 `bait_id`，避免在标识或诱饵值中写入供应商名称。
- **只存命中，不存噪音。** 没对上任何诱饵的访问（扫描器爆破等）不落明细，只按天计数。
- **不做判定。** HoneyHit 只如实记录命中事件；「即时访问 / 事后使用」等判定由调用方结合投放时间完成。
- **单机自包含。** Web 后台内嵌在可执行文件中，运行时使用本地 SQLite、启动配置和管理令牌文件。同一调用方可以接入多个实例。

## 1. 端口与对外诱饵面

新安装时只启用管理端口。下表的 `http.listen` 和 `ssh.listen` 对应 `GET /settings` 中的服务配置，`admin.listen` 来自 `app.yaml`。

| 监听 | 默认 | 用途 | 鉴权 |
|---|---|---|---|
| `ssh.listen` | `:22` | SSH 诱饵 | 无（公网） |
| `http.listen` | `127.0.0.1:8080`（明文 HTTP，由前置 nginx 终结 HTTPS） | URL 诱饵、API key 诱饵 | 无（公网经 nginx） |
| `admin.listen` | `127.0.0.1:8443`（明文 HTTP，示例配置监听 `0.0.0.0:8443`） | 管理接口（第 3 节） | IP 白名单 + Bearer token |

SSH 诱饵与真实 SSH 服务应使用不同的监听地址或端口。例如，真实 SSH 已占用 22 端口时，可将诱饵配置为 `:2222`。

### 1.1 SSH 诱饵

- 服务端 banner 仿 `SSH-2.0-OpenSSH_8.9p1 Ubuntu-3ubuntu0.10`，host key 首次启动生成并持久化（换机器后不变需手工迁移）。
- 只开放 `password` 认证；**所有密码一律认证失败**（失败前随机延迟 0.5–2s），`publickey` 与其他方式直接拒绝。单连接最多 6 次尝试，之后断开。
- 匹配：**只按密码匹配**，与用户名无关（盗用者可能换 `ubuntu`/`admin` 尝试）；用户名照实记录。
- v1 不提供假 shell，不记录命令。

### 1.2 HTTP 诱饵

- HTTPS 由前置 nginx 终结（证书、80→443 跳转均由 nginx 处理，参考[部署说明](deployment.md#对外部署)），HoneyHit 只监听明文 HTTP。
- 客户端地址：直连对端在 `http.real_ip_from` 内时取 `X-Real-IP` / `X-Real-Port`（这两个头不计入明细 `headers`），否则取 TCP 对端地址，伪造的这两个头原样留在明细里。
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
- 同一请求同时满足两类时各记一条。若一次 HTTP 请求同时命中多个业务，各自的 HTTP 明细只保留匹配位置 `matched_in`，不保存共享路径、请求头、查询参数和正文等内容。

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

下文路径相对于 `http://<admin_host>:<admin_port>/api/v1`。管理端口使用明文 HTTP，仅在本机或加密内网开放。Web 后台在同一端口的根路径 `/` 使用账号密码登录。浏览器会话仅限 `/console/`，不能用于下列客户端接口。

- 除 `GET /healthz` 外，所有管理 API 均需请求头 `Authorization: Bearer <token>`。管理员使用工作目录中的 `admin.token`，业务客户端使用后台生成的业务令牌。
- 首次初始化时省略 `admin.allow` 允许所有 IP。后续使用 SQLite 中保存的白名单。名单外的新连接会被直接关闭。已建立的连接在白名单变更后也会重新检查来源。
- 请求和响应使用 JSON。时间戳统一为 RFC 3339 格式的 UTC 时间，精确到毫秒，例如 `2026-10-01T08:30:12.345Z`。请保持服务器时钟同步，便于与调用方的请求时间核对。
- 错误响应采用统一格式。

  ```json
  {"error":{"code":"bait_conflict","message":"bait_id already registered with different value"}}
  ```

  | HTTP | code | 含义 |
  |---|---|---|
  | 400 | `invalid_request` | 请求体、参数或设置无效 |
  | 401 | `unauthorized` | token 错误 |
  | 403 | `forbidden` | 已建立的连接不再符合当前白名单 |
  | 404 | `not_found` | 资源不存在 |
  | 409 | `bait_conflict` | 同 `bait_id` 内容不同，或同 `kind` 的值已被其他 `bait_id` 占用 |
  | 409 | `default_namespace` | 不能删除默认业务 `renwang` |
  | 409 | `namespace_not_empty` | 业务已有诱饵或命中记录，不能删除 |
  | 409 | `listen_failed` | 绑定新地址失败，保留原设置 |
  | 413 | `too_many_items` | 单次登记超过 100 条 |
  | 500 | `internal` | 内部错误，可重试 |

### 3.0 业务隔离

每个业务有固定标识 `namespace`、可修改的显示名称和一枚独立令牌。标识匹配 `^[a-z][a-z0-9_-]{0,47}$`。首次启动或旧库升级时自动创建 `renwang`。旧数据和原管理令牌不带参数的请求均归属该业务，原实例 ID、诱饵编号、命中编号和游标可继续使用。

| 仅管理员可用的接口 | 行为 |
|---|---|
| `GET /namespaces` | 返回 `namespaces` 数组，包含 namespace、label、token_set、token_copyable、baits_total、hits_total |
| `PUT /namespaces/{id}` | 传入 `{"label":"商户诱饵"}`，返回 `namespace` 和 `label`。新建业务或保存没有令牌的业务时，自动生成并额外返回 `token`。已有令牌保持不变且不回显 |
| `DELETE /namespaces/{id}` | 删除没有诱饵和命中记录的非默认业务，返回 `namespace`。该业务令牌立即失效 |
| `POST /namespaces/{id}/token` | 生成或更换业务令牌，返回一次 `token`，旧业务令牌立即失效 |
| `DELETE /namespaces/{id}/token` | 撤销业务令牌，保留登记和历史命中。再次保存该业务会生成新令牌 |

管理员可通过查询参数 `?namespace=merchant` 在下列数据接口选择已有业务。业务令牌只能操作绑定的业务，尝试切换返回 403，不能调用设置或业务管理接口。新业务令牌保存鉴权摘要和密文。`token_copyable` 表示已有加密副本，旧版仅存摘要的令牌仍可鉴权。登录后台点击「复制令牌」时，浏览器通过受会话保护的 `POST /console/api/v1/namespaces/{id}/token/copy` 获取当前令牌，管理和业务 Bearer 令牌均不能调用复制接口。撤销访问不影响监听器和历史诱饵。不要在 URL、日志、前端配置中放置令牌。

`/info`、批量登记、列表及命中响应增加顶层 `namespace`。`/info` 另有 `business_token` 布尔字段。诱饵与命中计数按业务返回，未匹配和抑制计数仅管理员可见，口径为整个实例。业务间共享全局唯一约束，跨业务重复登记即使值相同也返回 409，查其他业务编号返回 404。命中在分页前按业务过滤，编号允许有间隔。调用方为每个实例和业务独立保存游标。

### 3.1 `GET /info` —— 服务信息与诱饵面地址

调用方通过 `surfaces` 获取运行中的服务地址。已停止和启动失败的服务均返回空地址列表。要区分这两种情况，请查看 [`GET /settings`](#37-后台设置)。

响应 200：

```json
{
  "service": "honeyhit",
  "namespace": "renwang",
  "business_token": false,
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
- `surfaces.ssh.hosts` 按配置顺序列出 `ssh.advertised_hosts`，共用 `surfaces.ssh.port` 指定的监听端口。
- `surfaces.ssh.host` 保留给旧客户端，取列表第一项。SSH 关闭时，`hosts` 为 `[]`，`host` 为空串，`port` 为 `0`。
- `surfaces.http.base_urls` 按 `http.advertised_hosts` 顺序返回 HTTPS 地址，HTTP 关闭时为 `[]`。

### 3.2 `POST /baits` —— 登记诱饵（批量、幂等）

请求：

```json
{
  "baits": [
    {"bait_id": "b_01J9Z8K3QW7M5X2N4P6R8T0V1A", "kind": "ssh_password", "value": "Nginx@2026xk7"},
    {"bait_id": "b_01J9Z8K3QW7M5X2N4P6R8T0V1B", "kind": "api_key",      "value": "example_only_key_00000000"},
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
{"bait_id": "b_01J9Z8K3QW7M5X2N4P6R8T0V1A", "kind": "ssh_password", "created_at": "2026-10-01T08:30:12.345Z", "hit_count": 2, "last_hit_at": "2026-10-04T19:02:44.120Z", "last_hit_ip": "198.51.100.23"}
```

`last_hit_ip` 是 `last_hit_at` 对应的来源 IP。若同一毫秒有多条命中，取其中 `hit_id` 最大的一条。尚未命中时，两个字段均为 `null`。

响应中不回显 `value`。不存在时返回 404 `not_found`。仅登录管理后台后，可在诱饵详情中点击「显示」，通过 `POST /console/api/v1/baits/{bait_id}/reveal` 查看当前业务下这一条诱饵的登记值。管理和业务 Bearer 令牌均不能调用此接口。

v1 不提供单个 `bait_id` 的删除或停用接口。停止 HTTP 或 SSH 服务会关闭相应监听端口，已登记的诱饵及历史命中仍保留在数据库中。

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

例如，`GET /baits?q=demo_&kind=url_token&limit=25&offset=0` 查询编号包含 `demo_` 的 URL 诱饵。返回记录按 `created_at` 降序排列，登记时间相同时按 `bait_id` 升序排列。每项与单条诱饵查询相同，不返回 `value`。

| 参数 | 可选值及默认行为 |
| --- | --- |
| `q` | 区分大小写的编号片段，最多 64 个 `[A-Za-z0-9_-]` 字符，省略时匹配所有编号 |
| `kind` | `ssh_password`、`api_key` 或 `url_token`，省略时返回全部类型 |
| `has_hits` | `true` 只返回命中过的诱饵，`false` 只返回未命中的诱饵，省略时不限。与编号、类型条件一起在分页前生效 |
| `limit` | 每页 1 到 1000 条，默认 25 |
| `offset` | 跳过的记录数，非负整数，默认 0。当 `has_more` 为真时，加上本页记录数查询下一页 |

```json
{
  "baits": [
    {"bait_id":"demo_01","kind":"url_token","created_at":"2026-10-01T08:00:00.000Z","hit_count":0,"last_hit_at":null,"last_hit_ip":null}
  ],
  "has_more": false
}
```

#### 按诱饵查看命中记录

`GET /baits/{bait_id}/hits?limit=25` 只返回当前业务下该诱饵的命中记录。响应包含 `namespace`、`hits` 和 `has_more`，单条记录字段与 §3.4 相同。按 `observed_at` 从新到旧排列，同一毫秒内按 `hit_id` 降序排列。没有匹配记录时 `hits` 为空数组。

- `limit` 默认为 25，取值为 1 到 1000。
- 首次请求省略 `before`。若 `has_more` 为真，将本页最后一条记录的 `hit_id` 作为下一页的 `before`，例如 `GET /baits/demo_01/hits?before=101&limit=25`。下一页不重复该条记录。

### 3.7 后台设置

以下接口均需管理令牌。每个 `PUT` 请求替换对应设置，使用完整 JSON 对象，最大 64 KiB。未知字段会导致请求失败。

| 接口 | 说明 |
| --- | --- |
| `GET /settings` | 返回 `allow`、`http` 和 `ssh`，服务对象包含配置、实际状态 `running` 和可选的启动错误 `error`。不返回管理令牌 |
| `PUT /settings/services/http` | 替换 HTTP 配置，返回更新后的服务对象 |
| `PUT /settings/services/ssh` | 替换 SSH 配置，字段同 HTTP，省略 `real_ip_from` |
| `PUT /settings/allow` | 请求和响应均形如 `{"allow":["127.0.0.1","::1"]}`，需保留当前连接来源 |
| `PUT /settings/token` | 请求为 `{"token":"<新管理令牌>"}`，成功返回 `{"ok":true}`，旧令牌立即失效 |

例如，`GET /settings` 在 HTTP 正常运行、SSH 已停止时可返回以下内容。

```json
{
  "allow": ["127.0.0.1", "::1"],
  "http": {
    "enabled": true,
    "listen": "127.0.0.1:8080",
    "advertised_hosts": ["api.example.com", "cdn.example.com"],
    "real_ip_from": ["127.0.0.1/32", "::1/128"],
    "running": true
  },
  "ssh": {
    "enabled": false,
    "listen": ":2222",
    "advertised_hosts": ["ssh.example.com"],
    "running": false
  }
}
```

`enabled` 是保存的启停设置，`running` 表示当前是否在监听。若 `enabled` 为 `true` 但 `running` 为 `false`，请查看 `error`，修正配置后重新提交。主动停止服务时 `enabled` 和 `running` 均为 `false`。

向 `PUT /settings/services/http` 提交以下内容可在保留上例地址和可信代理的同时停止 HTTP 服务。

```json
{
  "enabled": false,
  "listen": "127.0.0.1:8080",
  "advertised_hosts": ["api.example.com", "cdn.example.com"],
  "real_ip_from": ["127.0.0.1/32", "::1/128"]
}
```

- 只提交配置字段。响应中的 `running` 和 `error` 是只读字段。省略 `enabled` 等同于 `false`，省略或清空 `real_ip_from` 将不再信任代理。
- 启动时将 `enabled` 设为 `true`，并提供至少一个公布地址。监听冲突返回 `409 listen_failed`，原设置和运行中的监听器保持不变。
- 更新白名单时，`allow` 至少要有一项，且须包含当前连接来源。管理令牌至少需要 32 个可打印 ASCII 字符，不含空格。

## 4. HoneyHit 配置项

程序从工作目录的 `app.yaml` 读取后台账号密码配置、`admin.listen` 和 `database.path`，首次初始化后台设置时还会读取可选的 `admin.allow`。服务配置和白名单持久化在 SQLite，令牌单独保存在 `admin.token`。详见[配置保存位置](config.md#配置保存在哪里)和[迁移说明](config.md#检查与迁移)。

## 5. MixAPI 仁王盾接入案例

MixAPI 在本地生成诱饵并通过 `POST /baits` 登记，保存渠道对应关系后才发送模型检测请求。HoneyHit 记录命中，MixAPI 每 5 分钟按实例调用 `GET /hits` 增量同步，再依据命中时间和原请求时间线分类。

[查看 MixAPI 仁王盾接入流程](mixapi.md)，了解投放与送达状态、分页游标、命中早于响应结束时的处理，以及即时访问和事后使用的判定规则。

## 6. 版本

接口路径带 `/api/v1`。字段只增不改；破坏性变更走 `/api/v2`，并在本文件记录。
