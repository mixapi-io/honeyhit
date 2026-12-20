# HoneyHit 配置说明

首次运行时将 `config.example.yml` 复制为 `config.yml`，无需修改即可在本机[启动服务](deployment.md)。HoneyHit 从当前工作目录读取配置，修改后需重启。

**管理令牌** 默认留空。首次启动时，HoneyHit 在当前目录生成 `admin.token`（权限 `0600`），以后自动复用。需要接入管理接口时，读取文件中的令牌即可。已有 `admin_token` 的部署继续使用原值。

## 常用配置

按需修改模板中的对应字段。HTTP 和 SSH 可以单独启用，也可以同时启用。

```yaml
public_hosts: ["bait.example.com"]  # HTTP 诱饵域名，填 [] 关闭
public_ssh_host: "ssh.example.com"  # SSH 诱饵主机名或 IP，留空关闭
ssh_listen: ":2222"                # 避开真实 SSH 管理端口
```

将示例域名换成自己的域名。HTTP 诱饵由 nginx 提供 HTTPS，默认转发到 `127.0.0.1:8080`。若代理在另一台机器上，调整 `http_listen` 和 `trusted_proxies`，只允许该代理访问。

### 跨机器管理

管理接口使用明文 HTTP。仅在加密内网中使用以下配置，将两个 IP 分别替换为 HoneyHit 和管理客户端的内网地址。

```yaml
admin_listen: "10.0.0.10:8443"
admin_allow_cidrs: ["10.0.0.20"]
```

## 配置项

下表列出省略字段时的行为。模板将数据库放在当前目录，并将管理接口限制在本机，建议保留这两项设置。

| 字段 | 省略时 | 用途 |
| --- | --- | --- |
| `db_path` | `/data/honeyhit.db` | SQLite 路径，模板为 `./honeyhit.db`。父目录需存在且可写。 |
| `admin_token` | 自动生成或读取 `admin.token` | 可手动指定至少 32 字节的随机令牌。 |
| `admin_listen` | `:8443`（所有接口） | 管理地址，模板为 `127.0.0.1:8443`。 |
| `admin_allow_cidrs` | 必填 | 允许管理和健康检查的来源 IP 或 CIDR 列表。 |
| `public_hosts` | `[]` | HTTP 诱饵域名列表，不含协议、端口和路径。 |
| `http_listen` | `127.0.0.1:8080` | HTTP 诱饵监听地址。 |
| `trusted_proxies` | `["127.0.0.1/32", "::1/128"]` | 信任这些代理提供的来源 IP 和端口。填 `[]` 也使用默认值。 |
| `public_ssh_host` | `""` | SSH 诱饵主机名或 IP，不含端口。 |
| `ssh_listen` | `:22` | SSH 监听地址，端口也会返回给调用方。 |

## 检查与迁移

- 找不到配置时，检查工作目录。使用 systemd 时设置 `WorkingDirectory`，使用容器时持久化运行目录。
- 升级前先停服，备份配置、`admin.token`（如有）和数据库。保留原管理令牌和白名单，让 `db_path` 指向原库，以保留实例标识和命中记录。
- 从旧版迁移时，把设置写入 `config.yml`，移除启动参数 `-config`。如客户端校验 `/api/v1/info` 的 `service` 字段，请更新为 `honeyhit`。
