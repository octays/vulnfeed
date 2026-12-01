# 飞书长连接探针

此程序只用于验证飞书应用发送测试卡片及通过长连接接收按钮操作；不会保存回执或完成业务确认。需要飞书企业自建应用已启用机器人、已添加至测试群，并在开放平台的「事件与回调 → 回调配置」选择长连接、订阅 `card.action.trigger`，按平台要求发布配置。应用需具备发送群消息的权限。

在安全的运行环境中设置 `FEISHU_APP_ID`、`FEISHU_APP_SECRET` 和测试群 `FEISHU_CHAT_ID`；不要把密钥写入仓库或终端命令历史。机器必须能够主动访问飞书 API 和长连接地址。

先在一个终端启动接收器：

```sh
go run .
```

确认连接成功后，在另一个具有相同环境变量的终端执行：

```sh
go run . --send-test-card
```

在测试群点击“测试连接”。成功时，飞书显示“连接测试成功，未提交正式回执”，接收器日志输出操作者、群及消息标识。不要将这些标识、应用密钥或完整回调内容公开。测试后停止探针。点击失败时检查应用是否发布、回调是否订阅、机器人是否在群内及网络连接，并保留脱敏后的错误码。

探针模式不接入 Vulnfeed，不能作为正式回执系统或生产服务运行。

## 实验性回执桥接

`go run . --bridge` 通过长连接接收回调并同步转发到 Vulnfeed。飞书应用、群和租户在 Vulnfeed 的影响确认页面配置，桥接进程通过受保护的内部接口获取所有已启用应用的凭证，分别建立长连接并在配置更新后重连。App Secret 保存在 Vulnfeed SQLite 数据库中，管理页面不会返回明文，数据库和备份应限制访问。

部署仍需为 Vulnfeed 和桥接进程配置相同的 `VULNFEED_FEISHU_BRIDGE_TOKEN`（至少 32 字节的随机密钥），桥接进程还需配置 `VULNFEED_FEISHU_BRIDGE_URL`，例如 `http://127.0.0.1:9000/api/internal/feishu/card-action`。HTTP 仅允许回环地址；跨主机通信必须使用 HTTPS。桥接密钥不要使用飞书 App Secret，持有桥接密钥的进程可以获取应用凭证并代表飞书转交回调，必须严格限制访问。

仅当内部接口返回成功时，桥接才向飞书显示提交成功。Tenant Key 可以留空：应用收到第一条来自已投递卡片且经授权的回执时，系统会识别并保存租户标识。应用创建后还需在页面绑定群、确认人、应用身份和团队，并为确认人授予对应团队群的确认权限。部署后应使用测试群核验发送、提交和撤销授权；该版本尚未完成真实环境端到端验证。

使用仓库自带 Compose 可启用桥接服务：先以环境变量提供两服务共用的随机 `VULNFEED_FEISHU_BRIDGE_TOKEN`，再执行 `docker compose --profile feishu up -d --build`。桥接容器共享 Vulnfeed 网络命名空间，通过本机回环连接内部接口。请确保 Vulnfeed 镜像已更新到本次实现，且监听端口与 Compose 配置一致。

## 单用户信息测试

`--user-info <open_id>` 用应用凭证（tenant token）调通讯录单用户接口，验证姓名/部门可见性与服务端解析链路一致（`user_id_type=open_id`、`department_id_type=department_id`）：

```sh
FEISHU_APP_ID=cli_xxx FEISHU_APP_SECRET=xxx go run . --user-info ou_xxx
```

返回 `name="" department_ids=[]` 表示应用的数据可见范围未生效（通讯录权限范围需改全部成员并发布新版本）；返回姓名和部门 ID 后会继续查询首个部门名。仅用于诊断，不写任何数据。

## 本机随服务启动

在仓库根目录执行一次 `make feishu-bridge`，随后从仓库根目录启动 Vulnfeed，服务会自动启动并管理本机桥接进程；若桥接进程异常退出会重试。首次启动会在数据库所在目录创建仅当前用户可读的 `.feishu-bridge-token`。如果显式设置了 `VULNFEED_FEISHU_BRIDGE_TOKEN`，则使用外部管理模式，不自动启动桥接，以便与 Compose 等独立部署配合。清理 `target` 后需要重新执行构建。
