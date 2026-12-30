# TaskFlow

TaskFlow 是一个跨平台任务编排与执行服务，通过 API 定义和运行自定义任务，无需另行部署第三方调度服务。它基于有向无环图（DAG）调度步骤：有依赖的步骤按依赖顺序执行，互不依赖的步骤可以并行执行。

你可以通过 API 批量运行 Shell、PowerShell、Python 等脚本，用于自动化运维、进程巡检、软件安装与卸载、应用更新和补丁安装。

## 任务编排

![TaskFlow 任务 DAG：并行执行、失败重试、汇合与外部审批](images/dag.png)

并行分支汇合后发起外部审批。审批通过才执行发布；审批被拒绝或超时，发布不会执行。

## 主要功能

- [x] 支持 Windows、Linux 和 macOS
- [x] 动态调整工作池大小
- [x] 基于 DAG 编排和执行任务
- [x] 支持强制终止、暂停、恢复任务或步骤
- [x] 支持为任务或步骤设置超时
- [x] 按任务隔离工作目录，支持浏览、下载和删除文件
- [x] 支持通过 `--self_url` 配置自更新
- [x] 支持 WebShell
- [x] 支持外部审批步骤

## 命令行帮助

```text
用法：
  taskflow_linux_amd64_v1 [选项]
  taskflow_linux_amd64_v1 [命令]

可用命令：
  completion  生成命令补全脚本
  help        查看命令帮助
  version     查看版本信息

选项：
      --addr          服务监听地址（默认 tcp://127.0.0.1:2376）
      --token         共享 API Token（默认空，不启用认证）
      --audit_url     WebShell 外部审计判定地址（默认空，外部审计放行）
      --audit_timeout 单次审计请求超时（默认 1s）
      --exec_timeout  默认执行超时（默认 24h）
      --log_level     日志级别：debug、info、warn 或 error（默认 debug）
      --log_output    日志输出：file 或 stdout（默认 file）
      --pool_size     初始工作池大小（默认逻辑 CPU 核数的两倍）
      --root_dir      数据、日志及工作区的根目录
      --self_url      自更新发布地址
      --help          显示用法
  -v, --version       显示版本信息并退出

运行 taskflow_linux_amd64_v1 [命令] --help 查看指定命令的详细用法。
```

同一个数据目录只允许一个 TaskFlow 进程打开 SQLite 数据库。若启动时提示数据库已被占用，请先停止正在使用该目录的实例。TaskFlow 正常退出时会移除 `data/taskflow.db3.lock`；请勿在进程运行时手动删除该文件。用于协调锁清理的 `data/taskflow.db3.lock.guard` 会保留在磁盘上，无需删除。

## 安装为系统服务

### Windows

以管理员身份打开 PowerShell，注册并启动服务：

```powershell
New-Service -Name taskflow -BinaryPathName "C:\taskflow\bin\taskflow_windows_amd64_v1.exe" -DisplayName "TaskFlow" -StartupType Automatic
sc.exe failure taskflow reset= 0 actions= restart/0/restart/0/restart/0
sc.exe start taskflow
```

### Linux

以具有管理员权限的用户创建并启动 systemd 服务：

```shell
cat > /etc/systemd/system/taskflow.service <<'EOF'
[Unit]
Description=TaskFlow 任务编排与执行服务
Documentation=https://github.com/xmapst/taskflow.git
After=network.target nss-lookup.target

[Service]
NoNewPrivileges=true
ExecStart=/usr/local/taskflow/bin/taskflow_linux_amd64_v1
Restart=on-failure
RestartSec=10s
LimitNOFILE=infinity

[Install]
WantedBy=multi-user.target
EOF

systemctl daemon-reload
systemctl enable --now taskflow.service
```

## 本地编译（Linux）

需要 Docker、Make 和支持 Vite 8 的 Node.js（20.19+ 或 22.12+）。

```shell
git clone git@github.com:xmapst/taskflow.git
cd taskflow
make
```

## 可选 API 认证

省略 `--token` 或传入空值时沿用原有访问方式。启用时，通过启动参数传入随机生成的 Token。更换 Token 后重启服务。启动参数可能被能查看服务命令行的用户读取。

```shell
taskflow_token=$(openssl rand -hex 32)
taskflow --token="$taskflow_token"
```

REST API、JSON-RPC WebSocket、WebShell、断点续传和外部审批回调都需要认证。脚本或 SDK 发送 `Authorization: Bearer <token>`，Go SDK 使用 `client.WithBearerToken(token)`。缺少或提供无效凭据时返回 HTTP 401。调试端点 `/debug/pprof/` 也要求 Bearer Token。`/healthyz`、`/heartbeat`、`/version` 及 Web UI 静态资源仍可直接访问。

```shell
curl -fsS -H "Authorization: Bearer $taskflow_token" http://127.0.0.1:2376/api/v1/task
```

浏览器打开 Web UI 后输入同一枚 Token。登录会创建有效期为 12 小时的 HttpOnly Cookie 会话，退出或服务重启后需重新登录。退出和会话过期会断开由该会话建立的实时连接。Cookie 会话的写请求和 WebSocket 握手还需携带登录后取得的会话凭据，Web UI 会自动发送。TaskFlow 不校验 `Origin`。由反向代理终止 TLS 时，将代理地址加入现有的 `--trusted_proxies`，由代理覆盖写入 `X-Forwarded-Proto: https` 并转发 WebSocket 升级请求。

## API 请求示例

连接 `ws://localhost:2376/api/v1/ws`，每条 WebSocket 文本消息发送一个 JSON-RPC 2.0 请求、通知或批次。下面的 JSON 对象分别发送。返回的 `id` 与对应请求一致。

```json
{"jsonrpc":"2.0","id":1,"method":"task.list","params":{"page":1,"size":15}}
{"jsonrpc":"2.0","id":2,"method":"task.get","params":{"task":"example"}}
{"jsonrpc":"2.0","id":3,"method":"workspace.get","params":{"task":"example","path":""}}
{"jsonrpc":"2.0","id":4,"method":"system.get"}
{"jsonrpc":"2.0","id":5,"method":"system.update","params":{"size":8}}
{"jsonrpc":"2.0","id":6,"method":"step.log","params":{"task":"example","step":"prepare"}}
{"jsonrpc":"2.0","id":7,"method":"task.manage","params":{"task":"example","action":"pause","duration":"5m"}}
{"jsonrpc":"2.0","id":8,"method":"step.manage","params":{"task":"example","step":"prepare","action":"resume"}}
```

服务端只对 `event.watch` 和 `system.watch` 提供订阅；任务、步骤、日志和工作区都是普通调用，客户端按需轮询。订阅方法返回 `{"subscription":"sub-1"}`。客户端反复调用 `rpc.next`，每次传入 `{"subscription":"sub-1"}`，收到 `{"data":…}` 后处理数据再发起下一次读取。约 20 秒无更新时返回 `{"idle":true}`，可继续读取。流结束时返回 `{"done":true}`，读取失败时返回 JSON-RPC 错误。使用 `rpc.unsubscribe` 取消订阅。同一订阅只允许一个读取请求在途。

| 功能 | 方法 |
| --- | --- |
| 服务信息 | `version.get`、`health.get`、`rpc.ping` |
| 系统 | `system.get`、`system.update`、`system.watch` |
| 任务 | `task.list`、`task.get`、`task.create`、`task.manage`、`task.delete`、`task.dump` |
| 步骤 | `step.list`、`step.get`、`step.manage`、`step.log` |
| 事件 | `event.watch`，可用 `since` 恢复事件序号 |
| 工作区 | `workspace.get`、`workspace.delete` |

终端不在统一 WebSocket 内，见下文「WebShell 工作台」。文件上传使用 tusd 断点续传端点 `/api/v1/files/`，元数据 `task_name` 指定目标任务工作区。

`step.log` 省略 `offset` 时返回完整快照。增量读取从 `offset: -1` 开始，每页最多 500 行，下一次请求将 `offset` 设为响应中的 `nextOffset`。当 `done` 为 `true` 时，步骤已结束且所有日志都已读完。步骤暂停或等待重试时，已保存的输出仍可读取。终止请求发出后，执行器完成日志收尾才写入步骤终态。读取失败时保留原游标重试。

`workspace.get` 返回目录列表或最多 256 KiB 的文件数据。文件结果以 Base64 传输；客户端将返回的 `offset` 用于下一次请求，直到 `eof`。

`task.get`、`step.list`、`step.get`、`step.log` 和 `system.watch` 的结果沿用 HTTP 接口的 `{code, message, timestamp, data}` 信封：`code` 是对象的执行状态（成功、运行中、失败、已暂停等），`message` 只在有错误或附加说明时非空。

`task.get`、`step.get` 和 `step.list` 在记录不存在时返回 `code: 1003`。读取失败时返回 `code: 1002` 且 `data: null`，客户端可重试。

`event.watch` 的每一帧是一个结构化事件：

```json
{"seq": 42, "epoch": "0194194f-3d00-7000-8000-000000000001", "kind": "failed", "task": "t1", "step": "s1", "reason": "step has been canceled", "at": 1735000000000000000}
```

- `kind`：事件类型，任务和步骤共用同一组取值：
  - `queued`：任务已被工作池接收，等待执行。
  - `pre_execution` / `execute` / `post_execution`：步骤的准备、开始、收尾阶段；任务开始运行时发 `execute`。
  - `succeeded` / `failed`：成功或失败结束。
  - `killed` / `timeout`：被终止或超时，与普通失败区分开。
  - `retry`：本次失败，等待重试。
  - `paused` / `resumed`：暂停与恢复。
  - `skipped`：依赖触发条件不满足，被跳过。
  - `waiting_approval` / `approved` / `rejected`：审批步骤已发出请求并等待、审批通过、审批拒绝。
  - `error`：内部错误，例如状态写入失败。
- `task` / `step`：事件对象，任务级事件的 `step` 为空。
- `reason`：原因，如错误或步骤结果消息；`kind` 足以说明时省略。
- `at`：事件发生时间，Unix 纳秒。
- `seq`：当前服务进程内的事件序号。首次订阅时省略 `since` 或传 0，只接收新事件。
- `epoch`：服务启动时生成的标识。重连时将最后一帧的 `seq` 和 `epoch` 分别作为 `since` 和 `epoch` 传回，服务端会补发后续事件。
- `gap`：服务重启或游标落后于内存保留的最近 4096 条事件时，补发的首帧带有 `gap: true`。此时可用 `task.get` 和 `step.list` 重新获取当前状态。

`system.watch` 每 3 秒采样一次系统指标，在下一次读取时返回变化后的快照。`system.update` 接受 1 至 150 之间的整数，缩容会等待即将退出的工作进程完成手头任务。调整仅在内存中生效，重启后重新使用 `pool_size` 配置。

### HTTP 回调

外部服务通过 `POST` 或 `PUT /api/v1/callback` 发送 JSON。`kind` 标识已注册的回调类型，`payload` 的格式由该类型决定。

审批平台向步骤配置的 `callback.url` 发送 `kind: "approval"`，并在 `payload` 中带回发起请求时收到的 `id`、`task_name` 和 `step_name`。`status` 使用配置中的 `approved` 或 `rejected` 对应值。

```json
{
  "kind": "approval",
  "payload": {
    "id": "0123456789abcdef0123456789abcdef",
    "task_name": "example",
    "step_name": "release",
    "status": "approved"
  }
}
```

`204` 表示回调已转交。审批步骤会核对本次审批 ID 和状态。格式错误或未知 `kind` 返回 `400`，处理服务不可用时返回 `503`。

### 创建任务

通过 `task.create` 提交任务定义。`params.content` 携带原文，`params.format` 使用 `json` 或 `yaml`。工作池有空闲执行器时接收任务，满载时返回 RPC 错误 `-32001`，客户端可稍后重试。任务、步骤及其环境变量在同一事务内保存，工作池拒绝接收时会清理本次提交。任务名由服务端生成；可选的 `workdir` 指定工作区内的相对目录，省略时默认使用任务名。可选的 `cleanup` 设为 `true` 时，任务结束后会删除该工作目录；默认 `false`，保留目录以便查看、下载产物或被后续任务复用。多个任务可以指定同一个 `workdir`，同时运行时需自行避免互相覆盖文件。

`task.delete` 仅允许删除已结束的任务。等待、运行或暂停中的任务需先终止。服务重启时会将中断的任务及未完成的步骤标记为失败，并保留已完成步骤的结果和日志。

每个步骤需要指定 `kind` 和 `content`。没有入边的步骤可以并行执行；要按顺序执行，请在每个后续步骤中显式声明前置步骤。

`kind` 选择执行器：`xexec`、`mkdir`、`touch`、`container` 和 `approval`。`xexec` 在 `options.shell` 中指定工作节点已安装的解释器，默认使用 `sh`（Windows 下为 `cmd`）。`container` 在 `options.image` 中指定镜像，可在 `options.shell` 中指定容器内的解释器。

```yaml
# workdir: "example"  # 可选，相对于服务端工作区
# cleanup: true       # 可选，任务结束后删除工作目录，默认 false（保留）
timeout: 10m
step:
  - name: prepare
    kind: xexec
    options:
      shell: sh
    content: printf 'ready\n'
  - name: check
    kind: xexec
    options:
      shell: sh
    routing:
      edges:
        - step: prepare
    retryPolicy:
      maxAttempts: 2
      interval: 2s
    content: printf 'check complete\n'
  - name: finish
    kind: xexec
    options:
      shell: sh
    routing:
      edges:
        - step: check
    content: printf 'done\n'
```

#### 带标签的依赖、失败分支与汇合

所有前置依赖都通过 `routing.edges` 声明。以下是带标签的分支、失败处理和汇合示例：

```yaml
step:
  - name: prepare
    kind: xexec
    options:
      shell: sh
    content: printf 'ready\n'
    routing:
      emit:
        - success
        - publish
  - name: publish
    kind: xexec
    options:
      shell: sh
    content: printf 'published\n'
    routing:
      edges:
        - step: prepare
          trigger: publish
  - name: recover
    kind: xexec
    options:
      shell: sh
    content: printf 'recovered\n'
    routing:
      edges:
        - step: publish
          trigger: failure
  - name: report
    kind: xexec
    options:
      shell: sh
    content: printf 'reported\n'
    routing:
      join: any
      edges:
        - step: publish
        - step: recover
```

- `routing.edges` 的 `trigger` 缺省为 `success`；`failure` 只在上游最终失败时触发（不包括重试中的失败、跳过或取消）。失败处理器成功不会把整个任务的失败改为成功。
- `routing.join` 默认 `all`；`any` 表示所有上游结束后，只要有一条入边匹配就可执行。取消会沿入边传播，不会被 `any` 忽略。
- 成功步骤默认只发出 `success`；若配置 `routing.emit`，只发出所列标签。希望默认成功边仍能放行时，应把 `success` 也列出。标签区分大小写，`failure` 不能通过 `emit` 发出。
- Web UI 中，双击步骤打开「依赖与分支」，可设置入边的触发标签、汇合策略及成功标签；双击画布连线可直接打开下游步骤的该页签。画布与 YAML / JSON 双向同步。新建任务默认在画布右侧展开配置编辑器，可通过「折叠配置」把空间让给画布；再次展开会保留当前配置和格式。任务详情流程图也会展示带标签的依赖。

任务定义的 JSON 和 YAML 字段名区分大小写，未知字段会被拒绝。触发标签是字符串，不执行表达式。

#### 步骤重试

`retryPolicy.maxAttempts` 包含首次尝试。不配置 `retryPolicy` 时不会重试。设为 `-1` 可在任务超时或取消前持续重试；不可重试错误仍会立即结束。`retryPolicy.jitter` 可设为 `0` 到 `1`，用于随机缩短重试等待时间，减少同时重试。尝试次数用完后仍失败的步骤会使任务失败，阻止依赖它的步骤执行，但独立分支仍可继续运行。

审批步骤只在发起审批失败时重试（例如请求异常或收到非 2xx 响应）；审批被拒绝、等待审批结果超时或任务取消，都不会重新发起。每次重试使用新的审批 ID，已失败尝试的迟到回调会被忽略。

脚本可通过 `XEXEC_SAVE_ENV_FILE` 回传环境变量。回传值会记录在当前步骤；脚本成功后，也会写入任务级环境。随后启动的步骤从数据库读取这些值，不限于直接下游；步骤自己配置的同名变量优先。若多个步骤写入同名任务变量，以最后写入的值为准；需要保证读取顺序时，请声明依赖。

### 业务状态码

任务、步骤和日志查询的数据包含以下业务状态。JSON-RPC 错误由响应的 `error` 字段单独传递。

| `code` | 含义 |
| --- | --- |
| `1000` | 成功 |
| `1001` | 执行中 |
| `1002` | 失败 |
| `1003` | 未找到 |
| `1004` | 待执行 |
| `1005` | 已暂停 |
| `1006` | 已跳过 |

## Go 客户端

`client` 包覆盖服务端的全部接口，用 `client.New(baseURL, opts...)` 创建。`WithBearerToken(token)` 会为 HTTP 请求和 WebSocket 握手发送凭据。省略该选项或传入空字符串时，以无凭据方式连接。

```go
c, err := client.New("http://localhost:2376", client.WithBearerToken(token))
if err != nil {
	return err
}
res, err := c.ListTasks(ctx, client.ListTasksOptions{})
```

| 功能 | 方法 |
| --- | --- |
| 任务 | `ListTasks`、`CreateTask`、`CreateTaskYAML`、`GetTask`、`ManageTask`、`DeleteTask`、`DumpTask` |
| 步骤 | `ListSteps`、`GetStep`、`ManageStep`、`StepLog`、`StepLogPage` |
| 工作区 | `ListWorkspace`、`DownloadWorkspaceFile`、`DeleteWorkspace`；上传为 `UploadFile`、`CreateUpload`、`ResumeUpload`（tusd 断点续传） |
| 服务 | `System`、`Version`、`Healthz`、`Heartbeat` |
| 回调 | `Callback`（`/api/v1/callback`）、`ApprovalCallback`（`/api/v1/approval/callback`，上报审批结果） |
| 终端 | `OpenShell`、`DialShell`，以及 `ListSessions`、`DisconnectSession`、`ListReplays`、`OpenReplay`、`WatchSession` |
| 任意 RPC | `Call(ctx, method, params, &out)` |

`Client` 的任务、步骤、工作区（上传除外）和服务方法是 JSON-RPC 调用，每次各建一条 WebSocket，调用结束即关闭；上传、回调和终端管理走 HTTP。需要在同一连接上连续调用时，用 `DialStream` 得到 `Stream`。`Stream` 有同名的任务、步骤、工作区和服务方法（`Heartbeat` 对应 `Stream.Ping`），另有：

- `WatchEvents(ctx, since)`：订阅事件，`since` 为 0 表示从当前开始；自动重连时 SDK 携带最后收到的序号和服务启动标识续传。收到 `Event.Gap` 时可重新查询任务状态。事件类型是 `api/iproto` 中的 `iproto.EventKind` 常量，如 `iproto.EventFailed`。
- `WatchSystem(ctx)`：订阅工作池大小和主机指标。
- `ResizePool(ctx, size)`：调整工作池大小，只在 `Stream` 上提供。

`StepLog` 支持完整快照和按行号增量读取。`StepLogPage(ctx, task, step, offset)` 同时返回分页信息。从 `-1` 开始，将 `*page.NextOffset` 传给下一次调用，直到 `page.Done != nil && *page.Done`。旧版服务端缺少这两个字段时，使用最后一行行号续读，步骤到达终态且读到空页后停止。

```go
stream, err := c.DialStream(ctx)
if err != nil {
	return err
}
defer stream.Close()

feed, err := stream.WatchEvents(ctx, 0)
if err != nil {
	return err
}
for update, err := range feed.All(ctx) {
	if err != nil {
		return err
	}
	if update.Data.Kind == iproto.EventFailed {
		// 刷新 update.Data.Task 的状态
	}
}
```

需要在 Go 客户端转发 WebShell 消息或协商子协议时，使用 `DialShell(ctx, size, opts)`。返回的 `*websocket.Conn` 可以直接读写文本和二进制消息，第一条消息是服务端的 ZMODEM 能力声明。协商会话命令策略时，在 `ShellDialOptions.Subprotocols` 中提供 `taskflow.terminal.command-policy.v1`，并通过 `ShellDialOptions.Header` 发送 `X-TaskFlow-Terminal-Policy`。该请求头的值是策略 JSON 的无填充 Base64URL 编码，例如编码 `{"deny":["^pwd$"]}`。发送终端输入前，用 `conn.Subprotocol()` 确认服务端选中了该子协议。

代理也可以提供 `taskflow.terminal.audit-policy.v1`，并用 `X-TaskFlow-Terminal-Audit-Challenge` 发送一个 32 字节随机值的无填充 Base64URL 编码。TaskFlow 会向当前 `audit_url` 发送 `session_policy_check`，其中 `event_id` 是该编码值。回调返回 HTTP 200 和 `{"allow":true}` 时才选中审计子协议，该会话的命令由外部审计实时判定。否则，TaskFlow 会选择同时提供的会话命令策略，或按普通终端会话建立连接。代理应核对选中的子协议，并确认自己的回调服务收到了相同的挑战值。

## WebShell 工作台

终端使用独立的 WebSocket `GET /api/v1/terminal?cols=&rows=`，不经过 `/api/v1/ws`。二进制帧是 PTY 数据，首字节 `0x00` 表示 ZMODEM 流量；文本帧是 JSON 控制消息：客户端发送 `{"cols":…,"rows":…}` 调整尺寸，服务端回复 `{"zmodemCancelDone":…}` 确认取消传输。

连接建立后，服务端先发送 `{"zmodem":true}` 声明 ZMODEM 能力，随后发送 `{"banner":"本次会话正在录像，输入的命令会逐条记入审计"}`（未启用录像时为「本次会话未录像，输入的命令仍会逐条记入审计」），前端只在本地终端以暗色显示，不写入 PTY 和录像。

会话管理与录像使用 HTTP 接口：

| 接口 | 说明 |
| --- | --- |
| `GET /api/v1/terminal/sessions` | 在线会话列表 |
| `DELETE /api/v1/terminal/sessions/{id}` | 强制断开，成功 204，不存在 404 |
| `GET /api/v1/terminal/sessions/{id}/watch` | 只读观看，NDJSON 流（asciinema v2 事件，空行为保活） |
| `GET /api/v1/terminal/replays?limit=&offset=` | 录像列表 `{items,total,hasMore}` |
| `GET /api/v1/terminal/replays/{id}` | 录像内容，NDJSON |

WebShell 使用单个工作区，最多支持 4 个独立终端分屏。点击分屏右上角的「×」只关闭该终端；其余分屏会自动补位并保持连接。每个分屏可单独复制、粘贴和传输文件。

在终端内右键可复制、粘贴、拆分、清屏、上传和下载；上传和下载作用于右键点击的终端。顶部只保留帮助和最大化按钮。请在空白 Shell 提示符下启动文件传输：上传到当前目录，下载可逐行输入文件路径。`sz` 下载自动交给浏览器，不需要站点授权保存目录。保存位置遵循浏览器设置；若开启「下载前询问保存位置」，浏览器仍会弹出自己的提示。HTTPS 或 localhost 上支持 Service Worker 的浏览器可流式下载。右键菜单为 `sz` 启用发送窗口，手动下载大文件也可用 `sz -w 262144 -- 文件名`。流式下载不可用时，会在接收完成后自动触发普通下载（每批最多暂存 64 MiB）。

`rz`（上传）和 `sz 文件名`（下载）由 Shell 中安装的 `lrzsz` 执行，协议经当前 WebShell 的 PTY 原样传输。请在 WebShell 的第一层 Shell 运行这两个命令。普通 `tmux` pane 不会把 ZMODEM 字节原样透传；从 Windows WebShell 进入 `wsl.exe` 也多了一层 ConPTY 转换。需要操作 WSL 内的文件时，建议在 WSL 内运行 Linux 版 TaskFlow，直接使用 Linux PTY。

### WebShell 实时审计

通过启动参数指定外部平台的判定地址。省略 `--audit_url` 或设为空时，外部审计默认放行，服务仍记录本地日志。配置地址时，服务启动会校验 HTTP(S) 地址和正数超时。

```shell
taskflow --audit_url=https://audit.example.com/decision --audit_timeout=1s
```

TaskFlow 在提交经回显校验的命令前、按 Tab 补全已输入的命令前，以及转发每个 ZMODEM 文件提议前，向同一地址发送一次 HTTP POST，使用 `Content-Type: application/json`。例如执行 `sz report.txt` 时，先判定命令，随后判定文件提议。

```json
{
  "event_id": "0194a100-1234-7000-8000-000000000001",
  "session_id": "0194a100-1234-7000-8000-000000000002",
  "remote_addr": "192.0.2.1:51234",
  "occurred_at": "2026-01-01T00:00:00Z",
  "event_type": "command",
  "command": "sz report.txt"
}
```

```json
{
  "event_id": "0194a100-1234-7000-8000-000000000003",
  "session_id": "0194a100-1234-7000-8000-000000000002",
  "remote_addr": "192.0.2.1:51234",
  "occurred_at": "2026-01-01T00:00:01Z",
  "event_type": "file_offered",
  "file": {
    "transfer_id": 1,
    "direction": "download",
    "filename": "report.txt",
    "declared_size_bytes": 128
  }
}
```

每次判定有独立的 `event_id`。启用录像时还会携带 `replay_id`。`remote_addr` 来自连接的 `r.RemoteAddr`，经过代理时可能是代理地址。文件方向 `upload` 表示浏览器向终端上传，`download` 表示终端向浏览器下载。后续传输结果只记录在本地日志中。

平台返回 HTTP 200 和 JSON 对象 `{"allow":true}` 时放行，返回 `{"allow":false}` 时拒绝。请求超时、连接失败、非 200 响应、响应超过 8 KiB 或 JSON 无效（包括缺少布尔字段 `allow`）均按拒绝处理。TaskFlow 禁止重定向。如果会话还设置了命令策略，补全和提交都必须通过该策略。Tab 判定使用当前已输入的内容，回车时会重新判定补全后的命令。空提示符上的 Tab 不触发补全。命令被拒绝时，终端保留已显示的输入，显示 `Command blocked by policy.` 并返回提示符。

上传和下载均在转发 `ZFILE` 文件头和元数据之前调用 `FileOffered` 审计回调。回调拒绝或报错时，该文件的提议不会到达接收方，当前终端会话会结束。未配置外部审计地址时，内置回调允许通过校验的文件提议。文件名和大小由发送方声明，不能代替文件系统权限检查。

服务在 `info` 级别输出 `WebShell ZMODEM file audit` 结构化日志，记录会话、方向、协议声明的文件名和大小，以及逐文件结果。`acknowledged` 表示观察到接收方在发送方 `ZEOF` 后回复确认，不表示已核验磁盘路径或文件落盘，也不代表文件授权。审计不记录文件内容。
