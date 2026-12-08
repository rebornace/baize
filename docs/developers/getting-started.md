**中文** | [English](./getting-started.en.md)

# 入门：构建、测试与贡献

## 环境

| 组件 | 版本 | 说明 |
|------|------|------|
| Go | **1.27.3** | 与 [`.github/workflows/ci.yml`](../../.github/workflows/ci.yml) 一致 |
| Node.js | 22 | 仅 `web/chat` 前端 CI / 本地校验需要 |

## Go

在仓库根目录：

```bash
go vet ./...
test -z "$(gofmt -l .)"   # Windows PowerShell 可用 gofmt -l . 检查是否有输出
go build ./...
go test -count=1 ./...
```

### Lint（Go）

本地须与 CI 一致跑全量：

```bash
go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0
golangci-lint run ./... --timeout=5m
```

集成测试若依赖 Postgres / MySQL，可设置 `BAIZE_TEST_PG_DSN` / `BAIZE_TEST_MYSQL_DSN`（CI 已注入对应 service）。

## 前端（`web/chat`）

```bash
cd web/chat
npm ci
npm run lint
npm test
npx tsc --noEmit
```

## 本地启动

仓库根目录复制 `.env.example` 为 `.env`。模型密钥可选：未配置时进程仍可启动，在操作台「设置 → 模型」添加；加密设置建议填写 `BAIZE_SETTINGS_KEY`。

- Windows：`.\serve.cmd`
- Unix：`./scripts/serve.sh`

启动脚本在 `web/chat` 源码新于 `internal/ui/dist` 时会先跑 `npm run build`（Chat UI 经 `go:embed` 打进二进制），再 `go build`。跳过前端：`-SkipUI` / `BAIZE_SKIP_UI=1`；强制重建：`-ForceUI` / `BAIZE_FORCE_UI=1`。Windows 上脚本走 `npm.cmd`，避免 Node 自带 `npm.ps1` 把 `& npm run build` 误解析成 `pm`。

`go.mod` 要求 Go 1.27.3；启动脚本会读取其中的 `go` / `toolchain` 指令，本地 SDK 较旧时自动把 `GOTOOLCHAIN` 切到声明版本。若手动 `go build` 报 `go.mod requires go >= … (running go …; GOTOOLCHAIN=local)`，把 `GOTOOLCHAIN` 设为 `auto` 或删除该变量。

默认使用 `configs/config.yaml`；要覆盖则复制为 `configs/config.local.yaml`（gitignore）并用 `-config` 指定。更多部署见 [部署](./deployment.md)（[English](./deployment.en.md)）。

## 目录地图（贡献者）

| 路径 | 说明 |
|------|------|
| `internal/api/` | HTTP 控制面；`server.go` 路由注册，handlers 按域分文件（含 `server_runs.go` / `server_runs_exec.go`） |
| `web/chat/src/api/` | 浏览器客户端；`api.ts` 为 barrel；settings 见 `api/settings/*` |
| `web/chat/src/pages/chat/` | Chat 页 hooks/子组件；入口 `pages/ChatPage.tsx` |
| `web/chat/src/pages/` | Settings 入口页；Tools/Models/MCP Export 等已拆子目录（如 `pages/tools/`） |
| `internal/run/` | Run 引擎；`engine.go` 入口/循环，步进/流式等见 `engine_*.go` |
| `internal/store/` | 持久化；默认 SQLite，另有 `postgres` / `mysql` / `memory`；实体 SQL 按方言拆分 |

## 贡献

1. 从 `main` 开分支，提 PR 合入 `main`。
2. 保持 `gofmt` / `go vet` / `go test` 与前端 lint、test、`tsc` 与 CI 一致。
3. 设计讨论通过 Issue / PR；不要在公开文档里堆未落地的路线图。
