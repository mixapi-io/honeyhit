# HoneyHit 部署

## 启动

解压发布包，进入 `honeyhit` 所在目录。首次运行只需两条命令。

```bash
cp -i config.example.yml config.yml
./honeyhit
```

已有 `config.yml` 时直接运行 `./honeyhit`。按 `Ctrl+C` 停止服务。

示例配置只在本机启动管理接口和 HTTP 诱饵，SSH 诱饵关闭。程序会在当前目录创建数据库 `honeyhit.db` 和管理令牌文件 `admin.token`，重启后继续使用。

<details>
<summary>从源码编译</summary>

使用 Go 1.27.2 或更高版本，在仓库根目录执行以下命令，再按上面的步骤启动。

```bash
go build -o ./honeyhit ./cmd/honeyhit
```

</details>

## 检查服务

在另一个终端执行以下命令，返回 `{"ok":true}` 即表示服务正常。

```bash
curl -fsS http://127.0.0.1:8443/api/v1/healthz
```

接入同机的 [MixAPI 仁王盾](mixapi.md) 时，管理地址填 `http://127.0.0.1:8443`，管理令牌填 `admin.token` 文件里的内容。

<details>
<summary>可选：在本机验证一次 HTTP 命中</summary>

在服务运行目录打开另一个终端，登记并访问一个仅用于本机演示的链接，再查询命中。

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

按需修改 [config.yml](config.md)，保存后重启。

- **HTTP 诱饵** 将 `baits.http.advertised_hosts` 中的 `localhost` 换成自己的域名，按 [nginx 示例](../deploy/nginx.conf.example) 配置 HTTPS 转发。
- **SSH 诱饵** 填写 `baits.ssh.advertised_hosts`，将 `baits.ssh.listen` 设为未被真实 SSH 服务占用的端口，例如 `:2222`。
- **管理接口** 保持本机访问。跨机器接入时使用[加密内网和来源白名单](config.md#跨机器管理)，不要把管理端口开放到公网。

使用固定的运行目录。数据库可能包含诱饵值、请求详情和 SSH 主机私钥，请限制配置、令牌、数据库和备份的访问权限。升级前先停服并备份，参见[迁移说明](config.md#检查与迁移)。
