# AGENTS.md — Sub2API Account Quality Plugin 研发规范

本文件定义了本仓库（`sub2api-plugin`）的**强制性开发规范、架构红线与标准验收流程**。所有在本仓库中工作的 AI Agent 与开发者均须严格遵守。

---

## 1. 核心强制规则：每轮修改本地 `git commit` 规范

1. **每轮必提交（Local Commit Per Round）**：
   - 每轮代码或文档修改完成，并执行完对应的构建、单测、语法检查或 Docker 验收后，**必须在本地执行一次独立的 `git commit`**，确保变更历史清晰可回溯、可随时回滚。
   - 若处于多 Agent 并行实现流程中，由协调者（Coordinator）在统一集成与全量验收通过后完成该轮 `git commit`（子 Agent 不单独提交）。
2. **Conventional Commits 格式**：
   - Commit message 必须使用规范的 Conventional Commits 前缀，清晰概括改动内容与验证范围：
     - `feat(scoring): ...` / `feat(ui): ...` / `feat(plugin-host): ...`
     - `fix(scoring): ...` / `fix(telemetry): ...` / `fix(plugin-host): ...`
     - `refactor(scoring): ...` / `test(scoring): ...` / `docs: ...` / `chore: ...`
   - 建议在 commit body 中简述关键变更点与已通过的验证项（如 `go test ./...`、`node --check`、Docker 健康与接口验收）。
3. **严禁未经授权 `git push`**：
   - **绝对禁止在未经用户明确允许的情况下执行 `git push`**（以及 `git push --force`、修改远端 tag/branch 等操作）。所有提交仅保留在本地仓库。
4. **提交前安全核查（防敏感数据泄露）**：
   - 每次 `git add` / `git commit` 前**必须**先执行 `git status`（及 `git diff --cached --stat`）逐项核对暂存文件。
   - **绝不提交** `.env`、`dist/`、本地运行数据目录（`data/`）或任何明文密码、JWT、Admin API Key、`PLUGIN_CTL_TOKEN` 及敏感日志。

---

## 2. 本仓库架构红线

### 2.1 零源码侵入承诺
- **镜像零修改**：100% 使用官方原版 Sub2API 镜像（`weishaw/sub2api:0.2.25`），绝不修改、Fork 或重编 Sub2API 源码。
- **主库零写入**：`plugin-host` 连接 Sub2API PostgreSQL 时必须强制 `default_transaction_read_only=on` 与 `statement_timeout=3000ms`；**严禁**执行任何 `INSERT` / `UPDATE` / `DELETE` / `DDL`，不向 Sub2API 数据库写入任何表或字段。
- **官方 API 唯一写通道**：如需同步账号调度状态，**仅允许**通过 Sub2API 官方 Admin HTTP API 的两条受保护通道执行：
  1. `PUT /api/v1/admin/accounts/{id}`（最小载荷 `{"priority": N}`）：执行账号优先级同步；
  2. `POST /api/v1/admin/accounts/{id}/schedulable`（最小载荷 `{"schedulable": bool}`）：执行持续严重 TTFT 熔断与渐进恢复（按先调整优先级、后切换 `schedulable` 的幂等顺序下发）。
  两条写通道均严格受 `dry_run` 默认安全模式、双闸门（手动/自动应用均需显式非 `dry_run` 且校验管理员凭据）、`pinned_account_ids` 锁定保护、同组最后可调度账号保护（`GroupHasOtherSchedulablePeer`）与分组熔断爆炸半径上限（`ttft_circuit_break_max_group_disable_pct`，默认 `50%`）约束。
- **隔离持久化**：插件自身配置、EMA 状态、审计日志、手动延迟样本与每日快照仅写入 `PLUGIN_DATA_DIR`，所有 JSON 覆写必须采用 **Mutex + Tempfile + Rename** 原子写入协议。

### 2.2 Sub2API 优先级映射区间约定（`1 ~ 1000`）
- Sub2API 账号调度优先级遵循**数值越小优先级越高**语义，完整有效区间为 **`1 ~ 1000`**（`priority_min = 1` 最高，`priority_max = 1000` 最低）。
- **禁止硬编码 `100` 作为优先级上限**；所有默认非线性曲线、平顶头部档位、滞回死区/步长限幅、防饥饿尾部阈值/探针带、5 档分布区间及前后端边界校验均须以 `1 ~ 1000` 为基准（默认均衡曲线：`head_score_threshold=80`, `head_priority_ceil=20`, `head_exponent=1.6`, `tail_steepness=2.4`, `head_tiers=[>=92→1, >=85→6, >=80→15]`, `min_priority_delta=5`, `max_step_up=150`, `demoted_priority_threshold=500`, `probe_priority=180`）。

### 2.3 实时评分维度自由组合、Engine v2 与硬安全边界
- **实时调度维度可自由组合**：通过 `scoring.dimensions`（三态 `*bool`：新默认配置与预设启用全部 5 维且默认开启 `cache_rate`，默认权重聚焦四维核心 `reliability=0.30 / ttft=0.25 / latency=0.25 / cache_rate=0.20 / stability=0.05`；反序列化缺省 `cache_rate` 的旧版 4 维配置时仍保持 `nil -> false` 向后兼容；叠加 `allow_duration_fallback` 与 `missing_active_data_policy`）支持按需启用任意非空子集（至少启用 1 个核心维度），并在启用集内完成动态权重重归一化、维度对齐样本量计算与缺信号原优先级保持（默认 `"hold_priority"`）。
- **Engine v2 四维严选 T1、非补偿性聚合与探索/金丝雀机制**：实时调度默认运行 Engine v2（`algorithm_version: "v2"`，支持平滑回滚至 `"v1"` 非线性曲线），以 `75%` 加权算术均值 + `25%` 加权几何均值的非补偿性合成抑制单维偏科，配合同模型同行 `P75` 缓存标杆、`0–3%` 可靠性高敏斜率与 `0.5x` 起连续 TTFT 头部梯度；基于 `T1–T6` 离散优先级槽位（默认 `Primary=1` / `Secondary=10` / `Standby=50` / `Degraded=200` / `Quarantine=600` / `Dead=950`，T1 严选底线 `head_min_score=75`、聚簇 `head_gap_points=3.5`）结合四维全能短板闸门与活跃组 0 流量实战准入门控（`t1_unverified_online`，纯冷测速组仍允许最快探针引流）动态分档，并通过最小保持冷却、非对称停留确认、有界分组金丝雀恢复（`canary_enabled`、`max_canaries_per_group`）及冷启动探索（`cold_start_explore_enabled`）消除震荡并防止尾号与新号永久饿死。
- **与每日/周期质量总结严格解耦**：实时评分的维度开关**绝不影响** `daily.go` 与 `period.go` 的每日/周期质量总结与充值决策引擎；日评与周期报告始终固定以全维度基线（`scoring_scope: "full_daily_baseline"`）及强制含 Failover 切流口径运行。
- **平台物理安全硬护栏与强制速度/首字惩罚常驻生效**：无论启用哪些实时评分维度，以下物理安全护栏与绝对慢速惩罚默认生效、不可通过关闭维度绕过：
  - `account_runtime_status ∈ {"error", "disabled"}` 硬封顶 `0`（致命故障）；
  - 401/403 鉴权失效（含近期鉴权测速失败）硬封顶（`15` 分，致命故障）；
  - 限流（`is_rate_limited_now`）、过载（`is_overloaded_now`）、暂不可调度（`is_temp_unsched_now`）实时运行态扣分；
  - 绝对高 TTFT（`> 10s`，`scoring.ttft_penalty` 默认 `warn_ms=10000`、`max_penalty=35.0`、`min_samples=3`）与低输出速度（低 TPS，`scoring.tps` 默认 `good_tps=30.0`、`warn_tps=25.0`、`max_penalty=25.0`、`min_samples=3`）强制仅扣分护栏，防止极慢通道被高可靠性或高缓存分掩盖；持续多波段严重高 TTFT（默认 `15m` 均值 `>= 15000ms` 且连续确认）将触发 Engine v2 熔断隔离（`T5 Quarantine` 及受保护的 `schedulable=false`）。
- **切维度防误熔断**：变更 `scoring.dimensions`、权重组合、惩罚口径或算法版本时，依据 `scoring_profile_hash` 识别口径变化并重置账号 EMA 历史基线，避免新旧量纲跃变误触发 `emergency_bypass` 紧急降权。

### 2.4 代码分层与向后兼容
- 保持单向依赖 DAG：`internal/telemetry` 不得反向 import `internal/scoring`（通过 `ScoreEnricher` 接口解耦并坚持 Fail-Open）。
- 所有配置与 API 扩展必须 100% 向后兼容旧版 `configs/account-quality.json` 与既有 `/api/plugins/account-quality/*` 客户端。
- 前端插件包（`plugins/account-quality/`）必须零外部运行时依赖、兼容 Sub2API CSP `nonce`、支持停用/卸载时零残留清理 DOM 与定时器。

---

## 3. 标准构建、测试与本地部署验收流程

每次修改代码后，按变更范围执行以下标准验证步骤：

### 3.1 Go 后端静态检查与单元测试
```bash
cd plugin-host && go test ./...
# 推荐在完整验证时同时执行竞态检测与静态检查：
cd plugin-host && go vet ./... && go test -race ./...
```

### 3.2 前端插件脚本语法校验与契约测试
```bash
node --check plugins/account-quality/assets/loader.js
node --test plugins/tests/account-quality-loader.test.mjs
```

### 3.3 插件打包、容器重建与热更新验收
```bash
# 1. 重建并等待 plugin-host 健康就绪（不触碰官方 sub2api 镜像）
docker compose up -d --build --wait plugin-host

# 2. 打包独立前端插件包（输出至 dist/account-quality.tar.gz，不入库）
make plugin-pack

# 3. 容器内热安装并启用最新插件包
make plugin-install ARCHIVE=dist/account-quality.tar.gz

# 4. 健康与插件状态核查
make health
make plugin-list
```

### 3.4 本地提交前最终核查
```bash
git status
# 确认无 .env / dist/ / 敏感凭据后执行本地提交（严禁自动 git push）
git add <changed-files>
git commit -m "<type>(<scope>): <summary>"
```
