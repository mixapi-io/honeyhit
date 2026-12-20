# HoneyHit 部署

## 启动

解压发布包，进入 `honeyhit` 所在目录。首次运行只需两条命令。

```bash
cp -i app.example.yaml app.yaml
./honeyhit
```

已有 `config.yml` 的用户先按[迁移说明](config.md#检查与迁移)升级。按 `Ctrl+C` 停止服务。

新安装默认只启动管理后台。程序会在当前目录创建数据库 `honeyhit.db` 和管理令牌文件 `admin.token`，重启后继续使用。

打开 [http://127.0.0.1:8443/](http://127.0.0.1:8443/)，使用 `admin.token` 的内容登录。进入“诱饵服务”配置 HTTP 或 SSH，点击“保存并启动”。在“诱饵列表”可以搜索已登记的 `bait_id`。

<details>
<summary>从源码编译</summary>

使用 Go 1.27.2 或更高版本，在仓库根目录执行以下命令，再按上面的步骤启动。

```bash
go build -o ./honeyhit ./cmd/honeyhit
```

</details>

## VS Code 调试

用 VS Code 打开仓库根目录，安装 Go 扩展和 Delve，按 **F5** 启动 `HoneyHit (bin)`。首次启动会创建 `bin/`，在没有 `bin/app.yaml` 或旧版 `bin/config.yml` 时复制示例配置。后续启动保留已有配置。

调试进程的工作目录是 `bin/`。默认数据库为 `bin/honeyhit.db`，登录令牌位于 `bin/admin.token`，与根目录的运行数据独立。示例监听 `0.0.0.0:8443`，新库未配置 `admin.allow` 时允许所有 IP 访问，管理接口仍需令牌。若端口已占用，请调整 `bin/app.yaml` 中的 `admin.listen`。

## 检查服务

在另一个终端执行以下命令，返回 `{"ok":true}` 即表示服务正常。

```bash
curl -fsS http://127.0.0.1:8443/api/v1/healthz
```

接入同机的 [MixAPI 仁王盾](mixapi.md) 时，管理地址填 `http://127.0.0.1:8443`，管理令牌填 `admin.token` 文件里的内容。

<details>
<summary>可选：在本机验证一次 HTTP 命中</summary>

先在后台将 HTTP 监听设为 `127.0.0.1:8080`，公布地址填 `localhost`，点击“保存并启动”。在服务运行目录打开另一个终端，登记并访问一个仅用于本机演示的链接，再查询命中。

```bash
api=http://127.0.0.1:8443/api/v1
auth="Authorization: Bearer $(cat admin.token)"
curl -fsS "$api/baits" -H "$auth" -H 'Content-Type: application/json' \
  -d '{"baits":[{"bait_id":"demo_01","kind":"url_token","value":"local_demo_link_01"}]}'
curl -sS -o /dev/null -w 'HTTP %{http_code}\n' http://127.0.0.1:8080/share/local_demo_link_01
curl -fsS "$api/hits?after=0" -H "$auth"
```

链接返回 `HTTP 404` 是正常现象。最后一条命令的 `hits` 中应有 `demo_01` 的记录。

</details>

## 对外部署

在[管理后台](config.md#诱饵服务)中按需配置服务，保存后立即生效。

- **HTTP 诱饵** 将公布地址填为自己的域名，按 [nginx 示例](../deploy/nginx.conf.example) 配置 HTTPS 转发。
- **SSH 诱饵** 填写公布地址，将监听地址和端口设为未被真实 SSH 服务占用的端口，例如 `:2222`。
- **管理接口** 保持本机访问。跨机器接入时使用[加密内网和来源白名单](config.md#跨机器管理)，不要把管理端口开放到公网。

使用固定的运行目录。数据库可能包含诱饵值、请求详情和 SSH 主机私钥，请限制配置、令牌、数据库和备份的访问权限。升级前先停服并备份，参见[迁移说明](config.md#检查与迁移)。
