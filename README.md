# HoneyHit

**怎么知道 AI 中转站有没有窃取我在模型请求中提供的敏感信息，比如 root 账号密码？**

![情景示例：MixAPI 向 HoneyHit 登记虚构密码。问题中转站查看模型请求，发现并私存服务器密码，次日尝试登录。HoneyHit 按登录密码匹配诱饵并记录命中，MixAPI 仁王盾查到对应渠道，按策略将其下架。](docs/assets/honeyhit.svg)

HoneyHit 是一个可自托管的凭据诱饵服务，支持 **SSH 密码、API Key 和带令牌的链接**。请只用专为测试生成的凭据，切勿发送真实密码。

## Web 管理后台

[首次安装与 F5 调试](docs/deployment.md) · [配置保存在哪里](docs/config.md#配置保存在哪里) · [从旧版升级](docs/config.md#检查与迁移) · [管理 API](docs/api.md)

首次安装时将 `app.example.yaml` 复制为 `app.yaml`。**示例监听所有网卡，新库未配置 `admin.allow` 时允许所有来源。** 仅在本机使用时，请在启动前将 `admin.listen` 改为 `127.0.0.1:8443`。

在 `app.yaml` 中设置 `admin.username` 和 `admin.password`，启动后用账号密码登录[管理后台](http://127.0.0.1:8443/)。密码留空时关闭网页登录。`admin.token` 仅用于 API。新安装时 HTTP 和 SSH 诱饵均已关闭。

- **诱饵服务** 配置监听地址、端口、公布地址和 HTTP 可信代理，点击“保存并启动”。下次启动会恢复已启用的服务。
- **业务管理** 保存业务时自动生成令牌，改名时保留已有令牌。可复制或更换令牌，也可删除没有诱饵和命中记录的非默认业务。旧库升级自动归入默认业务 `renwang`。详见[业务隔离](docs/api.md#30-业务隔离)。
- **诱饵列表** 选择业务后，可按 `bait_id` 片段、类型和命中状态筛选。点击诱饵编号查看登记信息和诱饵值，点击命中次数逐条查看命中详情。
- **访问控制** 维护来源白名单和更换管理令牌。更换后请同步更新接入的客户端。

后台将服务设置和白名单写入 SQLite。迁移实例时请同时保留数据库、`app.yaml` 和 `admin.token`。若有 `<数据库路径>.namespace.key`，应单独安全备份，并在迁移时一并恢复。

## 如何确认命中对应哪个上游渠道？

**每轮投放只对应一个渠道。在同一个 HoneyHit 数据库中，一个 SSH 诱饵密码只对应一个 `bait_id`。**

1. **先登记，再发送。** [MixAPI 算力共享](https://mixapi.io/) 的 **仁王盾** 每次投放 SSH 诱饵时都会随机生成新密码和独立编号 `bait_id`。HoneyHit 若发现密码已被其他编号占用，会返回 `409 bait_conflict`，MixAPI 随即停止本轮投放。登记成功后，仁王盾先记下编号、检测轮次和目标渠道，再发送模型请求。
2. **按密码精确匹配。** 有人尝试 SSH 登录时，HoneyHit 用完整密码查回唯一的 `bait_id`，区分大小写。
3. **按编号和时间复核。** 仁王盾用命中记录里的 `bait_id` 查回原投放记录。对于已发出的请求，响应结束后 **超过 10 分钟** 才发生的命中，仁王盾判为该渠道的事后使用，并按已启用的策略处置。

<details>
<summary>上游如何核对一条 SSH 命中？</summary>

以虚构的渠道 A 为例，以下时间均为 UTC，编号仅作示意。

| 记录 | 诱饵编号 | 可核对的信息 |
| --- | --- | --- |
| MixAPI 投放账本 | `b_demo01` | 渠道 A，第 42 轮，10 月 1 日 14:30:00 响应结束 |
| HoneyHit 命中记录 | `b_demo01` | SSH 登录尝试，10 月 2 日 02:17:00 命中 |

两条记录的编号一致，且命中发生在响应结束 **11 小时 47 分钟后**。复核时应对照原始投放记录与命中时间，不用披露密码。这里的时间取自 HoneyHit 观察到登录尝试的时刻，与 MixAPI 何时拉取记录无关。

同一轮向同一渠道重试可能沿用原密码和编号。换渠道或开始新一轮投放时，会重新生成。多实例复核时还应核对 `instance_id`。

HoneyHit 在数据库中对 `(kind, value)` 设置唯一约束，SSH 登录时按 `ssh_password` 和完整密码查询编号。可查看[唯一约束](internal/store/store.go#L49)、[匹配查询](internal/store/store.go#L398)及以下测试。

[登记冲突测试](internal/store/store_test.go#L25) · [SSH 匹配测试](internal/sshbait/sshbait_test.go#L20) · [命中分类规则](docs/mixapi.md#5-仁王盾如何判定)

</details>

[安装、启动与部署](docs/deployment.md) · [配置说明](docs/config.md) · [接口文档](docs/api.md) · [MixAPI 仁王盾接入流程](docs/mixapi.md)
