**中文** | [English](./deployment.en.md)

# 部署：Runtime 与渠道适配器

Baize 是单个静态 Go 二进制。**消息渠道**通过旁路适配器进程对接；本仓库**正式适配器**是个人微信（iLink）渠道 **`weixin-adapter`**（`cmd/weixin-adapter`）。飞书 / 钉钉可参考 `examples/im-adapter-feishu`、`examples/im-adapter-dingtalk`（同一 webhook inbound/outbound 协议，非生产捆绑进程）。白泽与适配器通过 HMAC 签名的 JSON over HTTP 交互：

| 方向 | 路径 |
|------|------|
| 适配器 → baize | `POST /v0/channels/{name}/inbound` |
| baize → 适配器 | `/outbound`（发消息）、`/admin/*`（登录 / 状态 / start / stop / shutdown）、`GET /healthz` |

Inbound 验签通过后立即返回 **202 Accepted**：原始消息先落库，附件下载/解析与建 Run 由后台 worker 重试；适配器无需等待附件。同一 `idempotency_key` 已接收时返回 **200 `duplicate`**。验签仍返回 401。

处理失败（重试耗尽）的入站消息可在 **设置 → 收件通道 → 失败的入站消息** 查看并一键重试（管理员）；列表不展示原始消息体。

每个主机只选一种模式：**Autostart** 或 **Standalone**。

## Docker 镜像

仓库 `Dockerfile` 为多阶段构建：Alpine 运行镜像、非 root 用户 `baize`、`/app/data` 数据卷、`HEALTHCHECK` 指向 `/healthz`。镜像同时包含 `baize` 与 `weixin-adapter`。

```bash
docker build -t baize:0.34.0 .
docker run -d --name baize -p 8080:8080 \
  -e BAIZE_API_KEY=sk-... \
  -e BAIZE_ADMIN_TOKEN='<admin-token>' \
  -v baize-data:/app/data \
  baize:0.34.0
```

或使用 compose（`BAIZE_API_KEY` 必填）：

```bash
export BAIZE_API_KEY=sk-...
export BAIZE_ADMIN_TOKEN='<admin-token>'       # 必填：控制台登录
export BAIZE_SETTINGS_KEY='<32-byte-secret>'   # 需要持久化加密设置时必填
docker compose up -d --build
docker compose ps                              # STATUS 应为 healthy
```

说明：

- 容器内用户为 `baize`（非 root）；`/app/data` 是唯一需要持久化的目录。
- 健康检查每 30s 请求 `http://127.0.0.1:8080/healthz`，启动宽限 15s。
- 镜像健康检查仍是进程存活语义；多副本放在负载均衡后面时，用 `/readyz` 做就绪探针，存储故障会返回 503。
- 未设置 `BAIZE_SETTINGS_KEY` 时，API key / 渠道 secret 等加密设置无法落库。
- 容器内 `configs/docker-minimal.yaml` 默认 SQLite + `/app/data/baize.db`。

多架构与供应链：

```bash
docker buildx build --platform linux/amd64,linux/arm64 \
  -t baize:0.34.0-multi \
  --output type=oci,dest=baize-oci.tar \
  --sbom=true --provenance=mode=min .
```

- OCI 归档包含 `linux/amd64` 与 `linux/arm64` manifest，以及 SPDX SBOM 与 SLSA provenance。
- 发布前至少用 Trivy 或 Docker Scout 扫描一次；存在 CRITICAL 时不要发布。
- `apk upgrade` 已包含在镜像构建中；基础镜像与 Go 工具链仍需随安全公告更新。

### 发布产物签名（可选）

发布方可用 cosign 对 `SHA256SUMS.txt` 与 OCI 归档做离线密钥签名；私钥不入库，只发布 `cosign.pub` 与 `*.sigstore.json`：

```bash
cosign verify-blob --key cosign.pub \
  --bundle SHA256SUMS.txt.sigstore.json \
  --offline SHA256SUMS.txt
```

仓库脚本：`scripts/sign-release.ps1 -Key <cosign.key> -ArtifactsDir <release-dir> -OciArchive <oci.tar>`。签名默认写入 Rekor 透明日志；校验需要对应 bundle。

## Autostart（桌面 / 演示 / 单机，含 Windows）

baize 拉起并托管适配器子进程：崩溃指数退避重启；关机时优雅结束子进程。`secret` 留空则自动生成并持久化共享 HMAC。`creds.json` 默认在 `adapter_creds_dir`（如 `./data/channels/weixin`）。

先构建适配器（baize 从 `PATH` 或 `./bin/` 查找）：

```bash
go build -o bin/weixin-adapter ./cmd/weixin-adapter   # Windows: bin/weixin-adapter.exe
# 然后启动 baize（Windows：.\serve.cmd；macOS / Linux：./scripts/serve.sh）
```

渠道块示例（与样板 `configs/config.yaml` 一致：**默认动态端口**，`adapter_args` 勿写固定 `-addr`；`outbound_url` / `admin_url` 为占位，启动后由 `credsDir/listen.port` 覆盖）：

```yaml
channels:
  - name: weixin
    type: webhook
    enabled: true
    config:
      source: weixin
      outbound_url: http://127.0.0.1:8090/outbound
      admin_url: http://127.0.0.1:8090
      assignee: channel:weixin
      supports_vision: "true"
      adapter_autostart: "true"
      adapter_command: weixin-adapter
      adapter_args: "-creds=./data/channels/weixin"
      adapter_creds_dir: ./data/channels/weixin
```

需要固定端口时，在 `adapter_args` 写非 0 的 `-addr`（如 `-addr=127.0.0.1:8090`）。此模式**不要**再启用 `weixin-adapter.service`——子进程归 baize。

## Standalone（生产 Linux / 容器）

适配器独立服务；baize **不**拉起子进程。用 systemd `Restart=always` 或 compose `restart: unless-stopped` 做看门狗。共享密钥必须在两侧显式配置。

### baize 渠道配置

`adapter_autostart: "false"`；不要设 `adapter_command` / `adapter_args`：

```yaml
channels:
  - name: weixin
    type: webhook
    enabled: true
    config:
      source: weixin
      adapter_autostart: "false"
      admin_url: http://<adapter-host>:8090
      outbound_url: http://<adapter-host>:8090/outbound
      assignee: channel:weixin
      supports_vision: "true"
      secret: "<shared-secret>"
      outbound_secret: "<shared-secret>"   # 省略则回退 secret
```

### 适配器 flags

| Flag | 含义 | 默认 |
|------|------|------|
| `-baize` | baize 入站 URL（必填） | — |
| `-secret` | 共享 HMAC（必填） | — |
| `-addr` | 监听（admin / outbound / healthz） | `127.0.0.1:8090` |
| `-creds` | `creds.json` 目录 | `./data/channels/weixin` |
| `-ilink-base` | 覆盖 iLink API（测试） | — |
| `-port-file` | 动态端口写入文件（autostart 发现用） | — |

### Docker Compose

发布镜像含 `/app/baize` 与 `/app/weixin-adapter`。文件 [`docker-compose.weixin.yml`](../../docker-compose.weixin.yml) 起两个服务，并挂载 [`configs/docker-weixin-standalone.yaml`](../../configs/docker-weixin-standalone.yaml)：

```bash
export BAIZE_API_KEY=sk-...
export WEIXIN_ADAPTER_SECRET='<shared-secret>'   # 生产必改强随机；须与渠道 secret 一致
docker compose -f docker-compose.weixin.yml up --build
```

约定：

- 卷 `baize-data` → `/app/data`；`weixin-data` → `/data/channels/weixin`
- baize → `http://weixin-adapter:8090`；适配器入站 → `http://baize:8080/v0/channels/weixin/inbound`
- 样板默认共享密钥仅供试用；生产须同时改 env 与 YAML（或挂载自有配置）

### systemd

单元来自 [`deploy/systemd/`](../../deploy/systemd/)。也可从 [GitHub Releases](https://github.com/rebornace/baize/releases) 下载预编译 `linux` 包，解压到 `/opt/baize` 后跳过下面的 `go build`：

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /opt/baize/baize ./cmd/baize
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /opt/baize/weixin-adapter ./cmd/weixin-adapter
cp deploy/systemd/baize.service deploy/systemd/weixin-adapter.service /etc/systemd/system/
# 编辑 weixin-adapter.service：REPLACE_WITH_SHARED_SECRET 与渠道 secret 一致
systemctl daemon-reload
systemctl enable --now baize.service
systemctl enable --now weixin-adapter.service   # 仅 Standalone
```

- `baize.service`：`baize serve -config /opt/baize/config.yaml`，`Restart=always`
- Autostart 模式只启 `baize.service`

## 共性

- **共享密钥**：Autostart 可自动生成；Standalone 须两侧一致（渠道 `secret` / `outbound_secret` 与适配器 `-secret`）。
- **凭证目录**：持久化 `-creds`，扫码登录按部署一次即可；单账号对应单适配器实例，勿多进程共用同一凭据目录。
- **优雅退出**：baize 处理 SIGINT/SIGTERM；Autostart 下会经 `/admin/shutdown` → SIGTERM → 强杀结束子进程。Standalone 下适配器由各自编排器管理。

## 数据库与安全默认值

### MySQL / RDS

服务端存储支持 SQLite（默认）、PostgreSQL 与 MySQL 8.0.13+。使用 RDS MySQL：

```yaml
store:
  driver: mysql
  dsn: "user:pass@tcp(<内网地址>:3306)/<库名>?parseTime=true&loc=UTC"
```

- 首次启动自动建表；库和账号需提前创建，账号只授权该库。
- RDS 白名单只放应用服务器的私网 IP。
- 应用内备份/恢复仅支持 SQLite；MySQL 使用 RDS 备份。

### 控制台登录

- 默认监听 `127.0.0.1:8080`。监听非回环地址（或配置了公网 `runtime.public_base_url`）时必须配置控制面 token，否则拒绝启动。
- token 写在 `control_plane.admin_token` 等字段，或用 `env:BAIZE_ADMIN_TOKEN`；前端把它保存在浏览器 localStorage。
- 仅本机试用可设 `control_plane.allow_unauthenticated: true`。

### 模型

`llm` 段可留空：启动后在操作台「设置 → 模型」添加，密钥加密存库（需要 `BAIZE_SETTINGS_KEY`）。
