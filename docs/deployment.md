# HoneyHit 部署

## 启动

已有实例请先看[备份与升级](config.md#检查与迁移)。首次从 `config.yml` 升级时，提前复制 `app.yaml` 会跳过旧配置导入。

新安装时解压发布包，进入 `honeyhit` 所在目录。**示例监听 `0.0.0.0:8443`，首次初始化时省略 `admin.allow` 允许所有 IP。** 以下命令创建仅限本机访问的配置，适用于空的运行目录。

```bash
umask 077
(set -C && sed 's/0\.0\.0\.0:8443/127.0.0.1:8443/' app.example.yaml > app.yaml) &&
  vi app.yaml  # 填写 admin.username 和 admin.password
./honeyhit
```

1. 在同一台机器上打开 [http://127.0.0.1:8443/](http://127.0.0.1:8443/)。首次启动会创建 `honeyhit.db` 和 `admin.token`，用配置的后台账号密码登录。管理令牌供 API 使用。
2. 在“诱饵服务”中填写监听地址、端口和公布地址，点击“保存并启动”。新安装时两种诱饵均处于停止状态。
3. 在“诱饵列表”中搜索调用方登记的 `bait_id`。按 `Ctrl+C` 可停止前台进程，重新运行 `./honeyhit` 后会恢复已启用的服务。

<details>
<summary>从源码编译</summary>

使用 Go 1.27.2 或更高版本，在仓库根目录执行以下命令，再按上面的步骤启动。

```bash
go build -o ./honeyhit ./cmd/honeyhit
```

</details>

## VS Code 调试

用 VS Code 打开仓库根目录，安装 Go 扩展和 Delve，按 **F5** 启动 `HoneyHit (bin)`。首次启动会创建 `bin/`，当 `bin/app.yaml` 和 `bin/config.yml` 都不存在时复制示例配置。后续启动保留已有配置。

调试进程的工作目录是 `bin/`。默认数据库为 `bin/honeyhit.db`，在 `bin/app.yaml` 中设置登录账号和密码，API 令牌位于 `bin/admin.token`，与根目录的运行数据独立。示例监听 `0.0.0.0:8443`，新库未配置 `admin.allow` 时允许所有 IP 访问，管理接口仍需令牌。若端口已占用，请调整 `bin/app.yaml` 中的 `admin.listen`。

## 检查服务

在另一个终端执行以下命令。健康检查无需令牌，但受管理白名单限制。

```bash
curl -fsS http://127.0.0.1:8443/api/v1/healthz
```

返回 `{"ok":true}` 表示数据库可写，且没有已报告的监听故障。主动停止所有诱饵后，健康检查仍可成功。要确认客户端可用的地址，请查看后台运行状态和 [`GET /api/v1/info`](api.md#31-get-info--服务信息与诱饵面地址) 的 `surfaces`。

接入同机的 [MixAPI 仁王盾](mixapi.md) 时，管理地址填 `http://127.0.0.1:8443`，优先使用在「业务管理」中生成的 `renwang` 业务令牌，旧客户端仍可使用原管理令牌。详见[多业务升级步骤](mixapi.md#从仁王盾单业务升级)。

<details>
<summary>可选：在本机验证一次 HTTP 命中</summary>

先在后台将 HTTP 监听设为 `127.0.0.1:8080`，公布地址填 `localhost`，点击“保存并启动”。在服务运行目录打开另一个终端，登记并访问一个仅用于本机演示的链接，再查询命中。

```bash
api=http://127.0.0.1:8443/api/v1
auth="Authorization: Bearer $(cat admin.token)"
curl -fsS "$api/baits" -H "$auth" -H 'Content-Type: application/json' \
  -d '{"baits":[{"bait_id":"demo_01","kind":"url_token","value":"local_demo_link_01"}]}'
curl -sS -o /dev/null -w 'HTTP %{http_code}\n' http://127.0.0.1:8080/share/local_demo_link_01
curl -fsS "$api/baits/demo_01" -H "$auth"
unset auth
```

链接返回 `HTTP 404` 是正常现象。直接访问本机端口时，如果保留了默认的可信代理列表，日志可能提示缺少 `X-Real-IP`。此时服务会使用连接的来源地址。

查询结果中的 `hit_count` 应至少为 1，`last_hit_at` 应有值。也可以在“诱饵列表”中搜索 `demo_01`。

</details>

## 对外部署

在[管理后台](config.md#诱饵服务)中按需配置服务，保存后立即生效。

- **HTTP 诱饵** 将公布地址填为自己的域名，按 [nginx 示例](../deploy/nginx.conf.example) 配置 HTTPS 转发。
- **SSH 诱饵** 填写公布地址，将监听地址和端口设为未被真实 SSH 服务占用的端口，例如 `:2222`。
- **管理接口** 保持本机访问。跨机器接入时使用[加密内网和来源白名单](config.md#跨机器管理)，不要把管理端口开放到公网。

### 为 HTTP 诱饵增加域名

例如，已有 `api.example.com`，希望同时使用 `cdn.example.com`。两个域名可以共用一个 HTTP 监听端口。HoneyHit 只向调用方公布地址，DNS、证书和 Nginx 需单独配置。

1. 将新域名指向相同的入口。确认客户端访问的 HTTPS 证书覆盖新域名。若使用 CDN，也要检查回源域名和源站证书。
2. 在 Nginx 的相关虚拟主机中将 `server_name` 更新为 `server_name api.example.com cdn.example.com;`。保留原有的 `Host` 转发规则，两个域名都代理到 HTTP 诱饵端口。同机示例使用 `127.0.0.1:8080`，管理端口 `8443` 只供后台和管理 API 使用。
3. 执行 `nginx -t`，成功后重载 Nginx。分别检查两个域名的 HTTPS 连接。访问根路径通常会返回 HoneyHit 的 404 页面。
4. 在“诱饵服务 → HTTP 诱饵 → 公布地址”中保留原域名，另起一行填写新域名，点击“保存配置”。确认 `GET /api/v1/info` 的 `surfaces.http.base_urls` 包含两个 HTTPS 地址。

如果 Nginx 前还有 CDN，先在 Nginx 中配置可信的上游来源，再向 HoneyHit 转发客户端 IP。HoneyHit 的 `real_ip_from` 填写与它直接建立连接的代理地址。无法确定客户端源端口时，可在 Nginx 中使用 `proxy_set_header X-Real-Port "";` 清除该头。收到有效的 `X-Real-IP` 后，HoneyHit 会将缺失的端口记为 `0`。
