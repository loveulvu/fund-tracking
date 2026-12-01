# Fund Tracking

[![Go](https://img.shields.io/badge/Go-1.26.2-00ADD8?logo=go&logoColor=white)](backend-go/go.mod)
[![Gin](https://img.shields.io/badge/Gin-1.12-008ECF)](backend-go/go.mod)
[![Next.js](https://img.shields.io/badge/Next.js-16.2.1-000000?logo=nextdotjs)](client/package.json)
[![MongoDB](https://img.shields.io/badge/MongoDB-47A248?logo=mongodb&logoColor=white)](backend-go/README.md)
[![Redis](https://img.shields.io/badge/Redis-DC382D?logo=redis&logoColor=white)](backend-go/README.md)
[![RabbitMQ](https://img.shields.io/badge/RabbitMQ-FF6600?logo=rabbitmq&logoColor=white)](backend-go/README.md)
[![Scheduled update](https://github.com/loveulvu/fund-tracking/actions/workflows/trading_update.yml/badge.svg)](https://github.com/loveulvu/fund-tracking/actions/workflows/trading_update.yml)

**基于 Go / Gin 和 Next.js 的基金信息追踪系统。**

提供基金查询、净值历史、个人关注列表、购买净值与持有收益率计算，以及邮件提醒。后端由历史 Python 实现逐步迁移到 Go，保留前端 API 兼容性，并引入 Redis 缓存、分布式更新锁、RabbitMQ 异步任务和定时更新工作流。

[网站入口](https://www.fundtracking.online) · [API 版本](https://api-fund.fundtracking.online/api/version) · [定时任务状态](https://github.com/loveulvu/fund-tracking/actions/workflows/trading_update.yml) · [后端技术文档](backend-go/README.md)

> 部署地址仅供访问和诊断，不代表当前服务可用性承诺。项目不提供投资建议、交易或支付功能。

## 功能

| 模块 | 已实现的能力 |
| --- | --- |
| 基金信息 | 基金列表、名称/代码搜索、详情、基金导入 |
| 净值历史 | 历史快照、7 天 / 30 天趋势展示 |
| 个人关注 | Watchlist、提醒阈值、购买日期与购买净值、持有收益率 |
| 用户认证 | 邮箱验证码注册、bcrypt 密码哈希、JWT 登录 |
| 数据更新 | 同步更新、异步任务提交、任务状态查询、缓存失效 |
| 邮件提醒 | 阈值检查、提醒日志、Resend 邮件发送 |

完整的资产、持仓金额及资产配置功能尚未接入，相关界面保留占位，不展示虚构资产数据。

## 系统架构

```mermaid
flowchart TD
    U[Browser] --> FE[Next.js / Vercel]
    U --> N[Nginx / HTTPS]
    GH[GitHub Actions] --> N
    N --> API[Go / Gin REST API]
    API --> DB[(MongoDB)]
    API --> R[(Redis)]
    API --> MQ[RabbitMQ]
    MQ --> W[In-process Update Worker]
    W --> DB
    W --> R
    W --> DS[External Fund Data Sources]
    API --> E[Resend Email API]
```

MongoDB 是持久化数据源；Redis 保存短生命周期缓存、更新锁与任务状态。RabbitMQ 消费者目前与 HTTP API 在同一 Go 进程运行，并非独立部署的微服务。

### 后端工程实现

| 机制 | 实现方式 |
| --- | --- |
| Cache Aside | 基金详情 Redis 缓存，TTL 60 秒；更新后删除对应缓存，搜索及关注列表也使用缓存 |
| 并发控制 | Redis SETNX + TTL，随机 token 与 Lua 校验释放锁，避免同步和异步更新同时执行 |
| 异步任务 | Redis 写入 pending，发布 persistent message 至 durable queue，worker 消费并更新任务状态 |
| 任务查询 | `pending / running / success / failed`，状态保留 1 小时；业务部分成功需查看响应明细 |
| 数据持久化 | MongoDB upsert 与按日期保存基金净值快照 |
| 访问控制 | JWT 保护用户接口；维护接口使用服务端 `X-Update-Key` |

```mermaid
sequenceDiagram
    participant C as Client / Caller
    participant A as Go API
    participant R as Redis
    participant Q as RabbitMQ
    participant W as Worker
    participant M as MongoDB
    C->>A: POST /api/update/async
    A->>R: Save pending task
    A->>Q: Publish task
    A-->>C: 202 Accepted + task_id
    Q->>W: Deliver task
    W->>R: Set running and acquire lock
    W->>M: Update funds and snapshots
    W->>R: Invalidate cache and save result
    W->>Q: ACK on handled task
    C->>A: GET /api/update/tasks/:id
    A->>R: Read task status
    A-->>C: Return status and result
```

上图为正常处理路径。发布失败、锁竞争、依赖不可用等情况会进入相应错误路径。当前尚未实现完整的 publisher confirm、DLQ 和有界重试体系，不提供严格的消息不丢失或 exactly-once 保证。

## 快速开始

### 环境要求

- Go **1.26.2**（见 [`go.mod`](backend-go/go.mod)）
- Node.js 20.9+（推荐 Node.js 22 LTS）和 npm
- Docker（用于本地依赖），或可访问的 MongoDB、Redis、RabbitMQ
- 如需注册验证码和提醒邮件，准备 Resend API Key 与已验证发件地址

以下命令使用 Bash / Git Bash；Windows PowerShell 可使用 `Copy-Item` 代替 `cp`。

### 1. 获取代码并启动依赖

```bash
git clone https://github.com/loveulvu/fund-tracking.git
cd fund-tracking

docker run -d --name fundtracking-mongo -p 127.0.0.1:27017:27017 mongo:7
docker run -d --name fundtracking-redis -p 127.0.0.1:6379:6379 redis:7-alpine
docker run -d --name fundtracking-rabbitmq \
  -p 127.0.0.1:5672:5672 -p 127.0.0.1:15672:15672 \
  rabbitmq:4-management
```

已有同名容器时使用 `docker start`，无需重复创建。上述无认证 MongoDB / Redis 配置仅用于本机开发，禁止对公网开放。

### 2. 配置并运行后端

```bash
cd backend-go
cp .env.example .env
```

修改 `backend-go/.env`（只使用本地测试配置）：

```dotenv
MONGO_URI=mongodb://127.0.0.1:27017
JWT_SECRET=replace-with-a-random-local-secret
UPDATE_API_KEY=replace-with-a-random-local-update-key
REDIS_ADDR=127.0.0.1:6379
RABBITMQ_URL=amqp://guest:guest@127.0.0.1:5672/
RABBITMQ_UPDATE_QUEUE=fund.update.tasks
```

```bash
go mod download
go run .
```

未设置 `PORT` 时监听 `127.0.0.1:8081`；设置后监听 `0.0.0.0:<PORT>`。MongoDB 连接及索引初始化必须成功才能启动；Redis、RabbitMQ 初始化失败可能仅记录警告，因此 HTTP 服务启动不等于异步任务可用。

新建 MongoDB 实例不会自动填充完整真实基金数据。可在测试库中按需导入示例数据（需要本机安装 MongoDB Database Tools；从 `backend-go/` 执行）：

```bash
mongoimport --uri 'mongodb://127.0.0.1:27017/fund_tracking' \
  --collection fund_data --jsonArray --file data/funds.json
```

示例数据仅用于开发验证，不是实时行情。请勿重复导入或对生产数据库执行此命令。

### 3. 配置并运行前端

另开终端，从仓库根目录执行：

```bash
cd client
cp .env.local.example .env.local
npm ci
npm run dev
```

`.env.local` 应包含：

```dotenv
NEXT_PUBLIC_GO_API_URL=http://127.0.0.1:8081
```

访问 <http://localhost:3000>。本地 CORS 允许 `localhost:3000` 和 `127.0.0.1:3000`。

**本地异步更新限制：** 当前前端请求 `/api/update/async-client` 和 `/api/update/tasks-client/:id`，这两个路径依赖生产 Nginx 的代理规则，Go 本身只注册真实维护接口。本地直接连接 Gin 时，普通查询和认证可按依赖配置验证，但页面异步更新按钮需额外配置等效的受控代理。不要把 `UPDATE_API_KEY` 放进 `NEXT_PUBLIC_*` 变量；也可使用下方 curl 命令单独验证后端任务链路。

## 验证与测试

从仓库根目录分别执行：

```bash
cd backend-go
go test ./...
go vet ./...
go build ./...
```

```bash
cd client
npm ci
npm run lint
npm run build
```

这些是本地验证命令，定时更新 workflow 并不替代构建和测试 CI。

### 最近一次验证（2026-12-01）

基线：`7fff57505f2e74db3d62adf5721beb7e88766d5e`。Windows amd64，Go 1.26.10，Node.js 24.15.0。

| 检查项 | 实测结果 |
| --- | --- |
| Go test / vet / build | 通过 |
| npm ci / lint / build | 通过 |
| 本地 Go API + 独立 MongoDB | 启动成功；版本、数据库健康、基金列表 HTTP 200 |
| 本地 Next.js 生产启动 | 六个页面路由 HTTP 200（不等同于浏览器端完整功能测试） |
| 鉴权反例 | 无凭据访问 watchlist、维护任务接口返回 HTTP 401 |
| 本地异步代理 | `tasks-client` 路径返回 HTTP 404 |
| Redis / RabbitMQ / 邮件端到端验证 | 未执行；本地依赖未就绪 |
| 线上只读接口 | 首页、版本、MongoDB 健康、基金列表及抽样详情均可响应 |
| 数据新鲜度 | 线上返回 13 只基金，最新净值日期仅为 2026-07-16；抽样 7 天历史为空 |

因此，代码构建和基础启动已验证通过，但基金更新、异步任务、邮件及完整浏览器交互尚不能认定为正常。上述为指定日期的验证快照，非持续健康承诺。


### Smoke test（本地）

```bash
curl -fsS http://127.0.0.1:8081/api/version
curl -fsS http://127.0.0.1:8081/api/health/mongo
curl -fsS http://127.0.0.1:8081/api/funds
```

验证异步链路（只对本地测试数据库执行）：

```bash
curl -i -X POST http://127.0.0.1:8081/api/update/async \
  -H 'X-Update-Key: replace-with-a-random-local-update-key'

curl -fsS 'http://127.0.0.1:8081/api/update/tasks/<task_id>' \
  -H 'X-Update-Key: replace-with-a-random-local-update-key'
```

将 `<task_id>` 替换为首次请求返回的实际 ID。预期创建接口返回 HTTP 202，随后查询到终态；同时检查 worker 日志和实际更新数量，不能只凭 HTTP 200 判定基金更新成功。

## API 概览

| Method | Endpoint | 功能 / 认证 |
| --- | --- | --- |
| GET | `/api/version` | 服务版本 |
| GET | `/api/health/mongo` | MongoDB 健康检查 |
| GET | `/api/funds` | 基金列表 |
| GET | `/api/fund/:code` | 基金详情 |
| GET | `/api/funds/search?query=...` | 基金搜索（兼容 `/api/search_proxy`） |
| GET | `/api/funds/:code/history?range=7d` | 历史净值 |
| POST | `/api/funds/import` | 导入基金，JWT |
| POST | `/api/auth/register` | 注册与验证码发送 |
| POST | `/api/auth/verify-email-code` | 验证邮箱 |
| POST | `/api/auth/resend-email-code` | 重发验证码 |
| POST | `/api/auth/login` | 登录 |
| GET | `/api/auth/me` | 当前用户，JWT |
| GET / POST | `/api/watchlist` | 查询 / 添加关注，JWT |
| PUT / DELETE | `/api/watchlist/:fundCode` | 更新 / 删除关注，JWT |
| POST | `/api/update` | 同步更新，维护密钥 |
| POST | `/api/update/async` | 创建异步任务，维护密钥 |
| GET | `/api/update/tasks/:id` | 查询任务，维护密钥 |
| POST | `/api/funds/enrich` | 补充基金元数据，维护密钥 |
| POST | `/api/funds/performance` | 补充阶段表现，维护密钥 |
| GET | `/api/alerts/check` | 检查提醒，维护密钥 |
| POST | `/api/alerts/send` | 发送提醒，维护密钥 |

JWT 通过 `Authorization: Bearer <token>` 传递；维护接口使用 `X-Update-Key`。

## 环境变量

| 变量 | 用途 |
| --- | --- |
| `MONGO_URI` | MongoDB 连接地址，默认本地 27017；数据库名 `fund_tracking` |
| `REDIS_URL` / `REDIS_ADDR` | Redis URL 优先，否则使用地址，默认本地 6379 |
| `RABBITMQ_URL` | AMQP 连接地址 |
| `RABBITMQ_UPDATE_QUEUE` | 更新队列，默认 `fund.update.tasks` |
| `JWT_SECRET` | JWT 签名及验证码相关安全配置 |
| `UPDATE_API_KEY` | 维护接口密钥（仅服务端） |
| `RESEND_API_KEY` | 邮件服务密钥 |
| `ALERT_EMAIL_FROM` / `ALERT_EMAIL_FROM_NAME` | 发件地址及名称 |
| `PORT` | HTTP 端口，默认 8081 |
| `APP_VERSION` / `APP_BUILT_AT` / `GIT_COMMIT` / `SOURCE_VERSION` | 版本元数据 |
| `NEXT_PUBLIC_GO_API_URL` | 浏览器访问的 Go API 地址 |
| `NEXT_PUBLIC_APP_VERSION` / `NEXT_PUBLIC_SHOW_VERSION_BADGE` | 前端版本展示配置 |

参考 [`backend-go/.env.example`](backend-go/.env.example) 与 [`client/.env.local.example`](client/.env.local.example)。真实凭据不应提交至 Git；任何 `NEXT_PUBLIC_*` 都应视为公开信息。

## 仓库结构

```text
fund-tracking/
├── backend-go/             # Go API、业务逻辑、测试、Dockerfile
│   ├── internal/update/    # 更新 handler、service、worker、锁与任务状态
│   ├── data/               # 示例基金数据
│   ├── main.go             # 依赖初始化、HTTP 路由
│   ├── watchlist_*.go      # 关注列表 service / repository
│   └── *_test.go           # 后端测试
├── client/                 # Next.js 前端
│   └── src/                # 页面、组件、API client
├── .github/workflows/      # 定时更新与提醒 workflow
├── docs/                   # 项目补充资料
├── archive/                # 历史实现归档
└── python/                 # 历史参考数据
```

## 部署与运维

既有部署方案：Vercel 前端 + Ubuntu ECS Go 后端 + Nginx HTTPS 反向代理 + systemd，MongoDB Atlas 作为数据源，Redis / RabbitMQ / Resend 提供配套服务。该描述为既有部署设计，不等同于当前线上健康检查通过。

- Vercel：Root Directory 使用 `client`，配置 `NEXT_PUBLIC_GO_API_URL`。
- Linux 后端：从 `backend-go` 编译二进制，或使用现有 [Dockerfile](backend-go/Dockerfile)。systemd 管理服务，Nginx 反向代理到 8081。
- Windows 交叉编译（PowerShell）：

```powershell
cd backend-go
$env:GOOS = 'linux'
$env:GOARCH = 'amd64'
go build -o fund-tracking-server .
```

现有部署约定的服务名为 `fund-tracking.service`，二进制路径为 `/opt/fund-tracking/backend-go/fund-tracking-server`。服务器上的日常诊断：

```bash
sudo systemctl status fund-tracking.service --no-pager
sudo journalctl -u fund-tracking.service -n 100 --no-pager
sudo nginx -t
curl -fsS http://127.0.0.1:8081/api/version
curl -fsS http://127.0.0.1:8081/api/health/mongo
```

### 定时更新

[`trading_update.yml`](.github/workflows/trading_update.yml) 按 `17 11 * * 1-5`（UTC）触发，即北京时间工作日 19:17 / 日本时间 20:17；实际启动可能延迟。支持手动触发。

工作流使用 `BACKEND_BASE_URL` 与 `UPDATE_API_KEY` 两个 GitHub Secrets，顺序调用基金更新、提醒检查、邮件发送。前一步失败时后续业务步骤会跳过。此工作流可能修改数据并发送邮件，不应用作无副作用的健康检查。

### 维护接口安全

既有 Nginx 方案通过服务端代理注入维护密钥。隐藏密钥不等于访问授权：必须另外检查代理的认证、权限和限流策略，避免公开浏览器入口被滥用。生产环境不要使用 RabbitMQ 默认账号或开放未经认证的数据库端口。

## 已知限制与改进方向

- 本地前端异步更新路径仍依赖生产代理，尚未提供完整的开箱即用本地代理配置。
- 定时更新 workflow 的最近可查历史运行存在失败；截至 2026-12-01 实测线上基金数据长期未更新，需优先恢复更新链路。
- Worker 与 API 同进程运行；后续可按需要独立部署，补齐消息确认、死信队列、重试及恢复策略。
- 增加 Go / Next.js PR 构建测试 CI、集成测试与只读健康监控。
- 完整资产配置与真实持仓数据仍属未接入范围。

## 使用边界

本项目用于基金信息追踪与软件工程实践。数据可能延迟、不完整或不可用，不提供投资建议、交易、下单或支付能力。
