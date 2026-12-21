# Sub2API Account Quality Monitor Plugin（零源码侵入监控插件）

基于最新版官方 **Sub2API (`v0.2.25`)** 打造的**完全独立、零源码侵入**账号质量监控与智能调度插件。在「账号管理」(`/admin/accounts`) 页面动态扩展 **5 大高密度监控列（TTFT 首字延迟、输出速度 TPS、错误率/成功率与 MECE 错误分布、缓存命中率、质量状态与动态评分/优先级投影）**，配备右侧 **560px 账号质量诊断抽屉**（KPI 卡片、动态评分与优先级拆解、双轨与缓存 SVG 时序图、MECE 归因、按模型下钻与 Failover 切流明细）及 **860px 智能调度与周期质量评估面板**（日/周/月/自定义周期稳定性分析、充值决策与 Engine v2 安全优先级调度/TTFT 熔断），并在「系统设置」(`/admin/settings`) 提供独立可视化配置页签。

> **核心承诺**：100% 使用官方原版镜像 `weishaw/sub2api:0.2.25`，不修改、不 Fork、不重编 Sub2API 任何一行代码，不向 Sub2API 数据库写入任何表或字段（强制只读连接）；可选的优先级同步与严重 TTFT 熔断仅经由官方 Admin HTTP API 执行，默认处于 `dry_run` 安全模式；插件支持独立安装、启用、停用与卸载。

---

## 1. 架构与设计文档索引

| 文档 | 说明 | 负责角色 |
| :--- | :--- | :--- |
| [AGENTS.md](./AGENTS.md) | 仓库强制研发规范、架构红线（Engine v2 / 双写通道安全护栏 / 5 维组合）与标准验收门禁（**当前权威基线**） | 架构治理与工程规范 |
| [docs/architecture-research.md](./docs/architecture-research.md) | `v0.2.25` 源码级调研、原生 `.s2plugin` 边界评估、零侵入 Sidecar 架构与基础遥测 SQL/接口契约 | 系统架构与插件调研专家 |
| [docs/metrics-product-spec.md](./docs/metrics-product-spec.md) | 账号质量指标体系、MECE 6 桶分类、5 级健康度与 UI/UX 规格（含 v1.4 基线及后续演进说明） | 网关运维产品经理 × 架构师 |
| [docs/scoring-algorithm-design.md](./docs/scoring-algorithm-design.md) | 动态评分、非线性优先级映射（`1~1000`）、5 维组合（含 Opt-In 缓存命中率）与日级充值决策算法设计 | 算法 × 数据 × 网关运维 |
| [docs/scoring-architecture-contract.md](./docs/scoring-architecture-contract.md) | `internal/scoring` 增量集成拓扑、只读查询、存储布局与 REST API 契约（v1.4 基线 + Engine v2 演进摘要） | 数据与存储架构工程师 |
| [docs/scoring-backtest-report.md](./docs/scoring-backtest-report.md) | 动态评分与日评场景回测、热更新与全链路 E2E 验收报告 | QA 测试与代码审计专家 |
| [docs/qa-acceptance-report.md](./docs/qa-acceptance-report.md) | 初版监控插件零源码修改审计证明、真实流量回放核验与生命周期/性能基准快照 | QA 测试与代码审计专家 |
| [plugins/account-quality/README.md](./plugins/account-quality/README.md) | 独立前端插件包说明（5 列扩展、560px 诊断抽屉、860px 智能调度/周期面板、校准默认值与零残留卸载） | 前端插件开发工程师 |

---

## 2. 目录结构

```text
sub2api-plugin/
├── AGENTS.md                          # 研发规范、架构红线（Engine v2 / 安全护栏）与验收流程
├── docker-compose.yml                 # 官方原版 Sub2API + PostgreSQL 18 + Redis 8 + 独立 plugin-host
├── .env.example                       # 环境变量配置模板（复制为 .env 使用）
├── Makefile                           # 一键启停、插件打包与 s2pctl 生命周期管理快捷命令
├── deploy/
│   └── nginx-subfilter.conf.example   # 模式二：已有 Nginx 通过 sub_filter 集成参考配置
├── docs/
│   ├── architecture-research.md       # 架构调研与基础遥测接口契约
│   ├── metrics-product-spec.md        # 指标体系与 UI/UX 产品规格说明书（v1.4 历史基线）
│   ├── qa-acceptance-report.md        # 初版零源码修改审计与全链路验收快照
│   ├── scoring-algorithm-design.md    # 动态评分、优先级映射与日级充值决策算法设计
│   ├── scoring-architecture-contract.md # 动态评分增量架构与 API 契约（v1.4 历史基线）
│   └── scoring-backtest-report.md     # 场景回测、热更新与 E2E 验收报告
├── plugin-host/                       # 独立 Go 插件宿主（反代注入 + 生命周期管理 + 只读 PG 聚合 + 智能评分 + s2pctl）
│   ├── Dockerfile
│   ├── cmd/plugin-host/
│   ├── cmd/s2pctl/
│   └── internal/
│       ├── auth/                      # Sub2API 管理员 JWT / API Key / Ctl Token 鉴权
│       ├── config/                    # 宿主运行配置加载
│       ├── httpx/                     # 统一 JSON 响应与错误封装
│       ├── plugin/                    # 插件安装、启停、卸载与资产分发
│       ├── proxy/                     # 边缘反向代理与 CSP nonce 兼容 HTML 注入
│       ├── scoring/                   # Engine v2 评分/分档、TTFT 熔断、日/周/月周期评估与安全同步
│       └── telemetry/                 # 只读 PG 遥测聚合、配置持久化与健康度分级
└── plugins/
    ├── README.md
    ├── account-quality/               # 独立前端插件包（零外部依赖，可打包为 .tar.gz 分发）
    │   ├── plugin.json
    │   ├── README.md
    │   └── assets/{loader.js,loader.css}
    └── tests/
        └── account-quality-loader.test.mjs  # 前端契约、DOM 注入、配置预设与卸载回归单测
```

---

## 3. 快速启动（本地 Docker Compose）

### 模式一：一体化 Sidecar 网关模式（默认推荐）

1. **准备环境变量**（首次部署如尚无 `.env`）：
   ```bash
   cp .env.example .env
   # 按需修改 .env 中的数据库密码、JWT_SECRET、TOTP_ENCRYPTION_KEY 与 PLUGIN_CTL_TOKEN
   ```

2. **一键拉取官方原版 Sub2API 并启动服务栈**：
   ```bash
   make up
   # 等价于：docker compose up -d --build
   ```

3. **检查健康状态**：
   ```bash
   make status
   make health
   ```

4. **访问地址**：
   - **插件增强入口（含账号质量列）**：`http://127.0.0.1:8088/admin/accounts`
   - **官方原版 Sub2API 入口（零注入对照）**：`http://127.0.0.1:8080/admin/accounts`

### 模式二：已有 Nginx / Caddy 反向代理集成（LLM 流量零额外跳数）

若生产环境已在 Sub2API 前置 Nginx，可参考 [deploy/nginx-subfilter.conf.example](./deploy/nginx-subfilter.conf.example)：
- 将 `/api/plugins/` 与 `/plugins/` 转发至 `plugin-host:8088`；
- 在 HTML 路由开启 `sub_filter '</body>' '<script defer src="/plugins/bootstrap.js"></script></body>'`；
- `/v1/*` 等高吞吐推理流量直连 `sub2api:8080`，完全不经过插件容器。

---

## 4. 插件独立安装、启用、停用与卸载

所有生命周期操作均**即时生效且无需重启 Sub2API**，可通过 `Makefile` 或容器内 `s2pctl`（亦支持管理员 Bearer JWT / `x-api-key` 调用 `/api/plugins/*` HTTP 接口）：

```bash
# 1. 查看已安装插件与运行状态
make plugin-list

# 2. 停用插件（立即停止 HTML 注入，API 返回 404，前端已打开页面自动卸载 DOM）
make plugin-disable

# 3. 启用插件（立即恢复注入与质量指标查询）
make plugin-enable

# 4. 打包为独立分发归档（输出 dist/account-quality.tar.gz）
make plugin-pack

# 5. 彻底卸载插件（含清除配置）
make plugin-uninstall

# 6. 从目录或 .tar.gz 独立安装并启用插件（Makefile 内部传入 --enable；直接调用 s2pctl install 不加 --enable 时默认 disabled）
make plugin-install
# 或指定打包归档热安装：
make plugin-install ARCHIVE=dist/account-quality.tar.gz
```

---

## 5. 核心指标、智能调度与安全特性

- **真实指标采集（推理热路径 0 ms 侵入）**：通过强制只读连接（`default_transaction_read_only=on` + `statement_timeout=3000ms`）聚合 Sub2API 原生 `usage_logs`（`first_token_ms > 0`、`duration_ms`、输出 Token 与缓存 Token）、`ops_error_logs`（含 `upstream_errors` JSONB 多账号 Failover 展开）、`accounts` 实时运行态与 `scheduled_test_plans`/`scheduled_test_results` 定时测速记录，配合 `singleflight` 与分窗 TTL 缓存。
- **5 列全景监控 + 双抽屉深度诊断**：
  - `/admin/accounts` 扩展 **5 大监控列**：`TTFT 延迟`（P50/P95）、`输出速度`（TPS Tok/s）、`错误率 / 成功率`（支持含/不含 Failover 切流切换 + MECE 6 桶分布）、`缓存命中率`（读 / 总输入）、`质量状态`（5 级健康度、防误报护栏与实时动态分/优先级投影）；
  - **560px 单账号诊断抽屉**：展示 KPI 卡片、5 维动态评分拆解、双轨与缓存 SVG 时序图、MECE 错误归因、Top 10 模型下钻及最近 20 条错误日志；
  - **860px 智能调度与周期质量评估面板**：集成单日（`GET /daily`）与多日周期报告（`GET /period`，支持单日 / 近 7 天 / 本周 / 近 30 天 / 本月 / 自定义，独立全维风控基准不受实时维度开关影响），以及实时动态评分、预演同步与审计日志视图。
- **Engine v2 智能优先级同步与严重 TTFT 熔断（默认 `dry_run` 安全模式）**：
  - 支持 5 个实时评分维度自由组合（`reliability` / `ttft` / `latency` / `stability` + Opt-In `cache_rate`），叠加常驻物理安全护栏与强制 `>10s` TTFT / 低 TPS 扣分；
  - 默认采用 Engine v2（`T1–T6` 分组池经验分位分档，完整映射 Sub2API `1 ~ 1000` 优先级区间，配备有界金丝雀恢复与冷启动探索，并支持回滚 v1 非线性曲线）；
  - 仅在管理员显式确认或开启自动调度后，通过 Sub2API 官方 Admin HTTP API 执行优先级同步（`PUT /api/v1/admin/accounts/{id}`）与严重 TTFT 熔断/渐进恢复（`POST /api/v1/admin/accounts/{id}/schedulable`），严格受双闸门、`pinned_account_ids`、同组最后可调度账号保护与分组熔断上限约束。
- **免共享密钥鉴权与原生 CSP 兼容**：管理接口透传校验 Sub2API `/api/v1/auth/me` 管理员身份，原生遵循令牌吊销与 CSP 策略（自动提取并复用当次请求 CSP `nonce`），后台自动同步所需 Admin API Key 支持经由 `/admin/settings` 安全托管与校验。

---

## 6. 开源协议

本项目基于 [MIT + NO CLAUDE License (MITNC-1.0)](./LICENSE) 开源。
