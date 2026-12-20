# HoneyHit 配置说明

首次运行时将 `config.example.yml` 复制为 `config.yml`，无需修改即可在本机[启动服务](deployment.md)。HoneyHit 从当前工作目录读取配置，修改后需重启。已有部署可继续使用[旧版配置](#检查与迁移)。

## 常用配置

示例模板只启用本机 HTTP 诱饵。对外部署时，按需保留下面的协议，并换成自己的域名或 IP。

```yaml
baits:
  http:
    advertised_hosts: [api.example.com, cdn.example.com]
  ssh:
    advertised_hosts: [ssh.example.com, 203.0.113.10]
    listen: ":2222"  # 避开真实 SSH 服务的端口
```

- `advertised_hosts` 是通过 [管理接口](api.md#31-get-info--服务信息与诱饵面地址) 公布给调用方的地址列表。只填主机名或 IP，省略协议、端口和路径。IPv6 地址写成 `"2001:db8::1"`，无需方括号。
- `listen` 是 HoneyHit 实际绑定的本地地址和端口。每个协议只启动一个监听器。多个 SSH 地址共用同一个端口，旧客户端使用列表中的第一个地址。
- 省略协议或将对应的 `advertised_hosts` 设为 `[]` 即可关闭该诱饵。只需管理接口时可写 `baits: {}`。

### HTTP 反向代理

HTTP 诱饵对外公布 HTTPS 地址，由 [nginx](../deploy/nginx.conf.example) 终结 HTTPS。同机部署可直接使用默认值。若 nginx 在另一台机器上，假设 HoneyHit 的内网地址为 `10.0.0.10`，nginx 为 `10.0.0.11`，可这样配置：

```yaml
baits:
  http:
    advertised_hosts: [api.example.com]
    listen: "10.0.0.10:8080"
    real_ip_from: [10.0.0.11]
```

`real_ip_from` 只决定是否采信代理提供的 `X-Real-IP` 和 `X-Real-Port`。其他来源的请求仍会被处理，命中记录使用 TCP 对端地址。通过防火墙限制只有该代理能访问 HTTP 监听端口。

### 跨机器管理

管理接口使用明文 HTTP，默认仅在本机监听。跨机器管理时使用加密内网，将两个 IP 分别替换为 HoneyHit 和管理客户端的内网地址。

```yaml
admin:
  listen: "10.0.0.10:8443"
  allow: [10.0.0.20]
```

**管理令牌** 默认在首次启动时生成，保存在工作目录的 `admin.token` 文件中（权限 `0600`），以后自动复用。显式设置 `admin.token` 配置项时优先使用配置中的值。

## 配置项

| 新配置项 | 默认值 | 旧配置项 |
| --- | --- | --- |
| `database.path` | `./honeyhit.db`，父目录需存在且可写 | `db_path` |
| `admin.listen` | `127.0.0.1:8443` | `admin_listen` |
| `admin.allow` | `[127.0.0.1]`，管理和健康检查允许的 IP 或 CIDR 列表，不能为空 | `admin_allow_cidrs` |
| `admin.token` | 自动生成或读取令牌文件，手动指定时至少 32 字节 | `admin_token` |
| `baits.http.advertised_hosts` | `[]`，示例模板为 `[localhost]` | `public_hosts` |
| `baits.http.listen` | `127.0.0.1:8080` | `http_listen` |
| `baits.http.real_ip_from` | `["127.0.0.1/32", "::1/128"]`，填 `[]` 也使用默认值 | `trusted_proxies` |
| `baits.ssh.advertised_hosts` | `[]` | `public_ssh_host`（单个字符串） |
| `baits.ssh.listen` | `:22` | `ssh_listen` |

## 检查与迁移

旧版平铺配置继续沿用原默认值。一个文件只使用一种格式，混用新旧字段、填写未知字段或包含多个 YAML 文档都会导致启动失败。

1. 升级前停服，备份配置、`admin.token`（如有）和数据库。保持工作目录不变，使用 systemd 时设置 `WorkingDirectory`，使用容器时持久化运行目录。
2. 按上表一次性迁移字段。**旧配置省略 `db_path` 时，迁移后请显式设置 `database.path` 为 `/data/honeyhit.db`**，以保留实例标识和命中记录。
3. 保留原管理令牌和白名单。旧配置要求填写 `admin_allow_cidrs`，省略 `admin_listen` 时监听 `:8443`。跨机器管理时请显式配置 `admin.listen` 和 `admin.allow`。
4. 将非空的 `public_ssh_host` 改成单元素列表，例如 `advertised_hosts: [ssh.example.com]`。原值为空时省略 SSH 配置。

从更早版本迁移时，移除启动参数 `-config`。如客户端校验 `/api/v1/info` 的 `service` 字段，请更新为 `honeyhit`。
