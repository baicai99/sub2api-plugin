# Sub2API 账号质量监控插件：动态评分、非线性优先级映射与日级充值决策算法设计说明书

> **文档状态**：已定稿（资深算法工程师 × 网关运维产品经理 × 数据工程视角联合 Sign-Off；v1.3 同步 `1~1000` 优先级重校准与实时评分维度自由组合机制；v1.4 同步新增第 5 维「缓存命中率（Cache Hit Rate）」只读特征、评分核与 Opt-In 5 维自由组合机制）  
> **技术基线**：基于现有 `account-quality` 插件仓库增量演进，100% 复用现有只读遥测底座（`usage_logs` + `ops_error_logs` + `accounts` + `settings`）并增量融合 Sub2API 内置定时测速表（`scheduled_test_plans` JOIN `scheduled_test_results`）  
> **核心语义红线**：Sub2API 优先级 **`priority` 整数越小，调度优先级越高**（高质量分 $S \uparrow \implies$ 低优先级数值 $P \downarrow$，标准有效区间 **$[1, 1000]$**，默认 `priority_min=1, priority_max=1000`，严禁硬编码 `100` 上限）  
> **适用对象**：后端研发、算法/数据研发、前端研发、QA 测试与中转站网关运维

---

## 1. 跨角色讨论组共识纪要（Algorithm × Data × Gateway Ops）

在面向真实多平台订阅中转号池（Claude / OpenAI / Gemini / Grok / Antigravity）迭代「自动质量打分 → 优先级映射 → 日级加仓/停充决策」闭环时，算法、数据与网关运维三方围绕 6 个核心冲突进行了系统性推演并达成以下定稿共识：

| 议题 | 冲突与真实痛点 | 三方定稿解决方案 |
| :--- | :--- | :--- |
| **1. 为什么纯线性优先级映射在 Sub2API 会失败？** | 线性映射 $P = 1001 - 10S$ 有双重缺陷：① Sub2API 调度器按整数 `priority` 严格分层（同值才负载均衡），若把 85~99 分的 20 个优质号线性散落在 `P=10..150`，所有并发会集中打爆最前 1~2 个号直至 429 跌分，再依次打爆下一档，形成**锯齿状高频轮流打爆**；② 65 分降级号仍处在 `P=350`，与头部拉不开足够代差，病号持续分流拖累全局 TTFT。 | **两段式非线性投影（`1 ~ 1000` 全区间重校准）+ 头部平顶分档**：底层采用「头部压缩（$[80,100] \to [1,20]$，平缓斜率 `0.95`）+ 尾部陡峭拉开（$[0,80) \to (20,1000]$，$\gamma=2.4$，刚跌破 80 斜率瞬间跃升至 `29.40`）」；同时在头部默认开启 `tiered` 平顶分档（`[92,100]→P1`、`[85,92)→P6`、`[80,85)→P15`），让一线优质号池均匀分摊并发；支持将 `head_bucket_mode="continuous"` 切回连续整数。 |
| **2. 为什么缺失/陈旧的 `LatencyMS` 绝不能扣分？** | Sub2API 定时测速表（`scheduled_test_plans` JOIN `scheduled_test_results`）会真实发起 LLM API 请求并消耗 Token 费用。大量中转站仅按 6h~24h 低频测速，或仅对部分账号开启定时测速。若缺失测速即给低分，会误杀健康主力号或倒逼站长烧钱跑高频 Cron。 | **连续新鲜度衰减 + 受限权重重分配 + 非对称安全规则**：`LatencyMS` 权重按半衰期 `6h`（超 `48h` 归零）平滑衰减，释放的 `unusedLatW` 仅在已启用且有可用信号的接收者（`duration_ms` / `TTFT` / 可靠性）间受限重分配——**无测速或陈旧测速且在线健康时零扣分**；相反，近期失败测速（`≤2h`）立即触发隔离保护，而陈旧好测速绝不掩盖实时在线劣化。 |
| **3. 如何消除单次偶发抖动导致的优先级震荡（Flapping）？** | 小样本噪声（如 2 次请求 1 次 429 → 50% 错率）或上游瞬时抖动若直接驱动优先级跳变，会破坏会话粘性并引发频繁写库/告警风暴。 | **四重防抖防线**：① `15m/1h/6h` 三时间尺度样本感知融合；② 维度对齐经验贝叶斯（Empirical-Bayes）向中性先验 $S_{\text{prior}}=72$ 收缩（`status=error` 与 `401/403` 鉴权错绕过收缩；纯探针模式采用新鲜度耦合常数 `probe_bayes_k = 0.25`）；③ 非对称 EMA（下降快攻 $\alpha_{\text{down}}=0.55$，上升缓恢复 $\alpha_{\text{up}}=0.25$）；④ 优先级死区 $|\Delta P|<5$ + 最小保持冷却 `5m` + 恢复单步限幅 `-150`（降权不限幅）。 |
| **4. 被降入尾部的账号如何避免「永久饿死」？** | 账号因临时上游抖动被打到尾部（$P > 500$）后，Sub2API 几乎不再分配自然流量；没有新成功请求就无法刷新健康分，陷入「无流量 → 永远停在尾部」的死亡螺旋，被迫人工介入。 | **有界防饥饿恢复（Anti-Starvation）**：尾部停留满 `30m` 且无实时锁（`status=active`、无限流/过载/暂不可调、近 `2h` 无 `auth` 错）时，逐步将优先级回调至探针带 `P_probe=180` 承接高峰溢出探活；低峰期仍 0 流量则标记 `待复检` 并按小时预算触发单次低成本按需探活。 |
| **5. 日级充值决策如何防止「凌晨好、晚高峰崩」与「误杀备用号」？** | 仅看全天均值，一个凌晨 3 点 100% 成功、晚高峰 18~24 点狂报 429/5xx 的渠道全天仍可能拿到 78 分，误导老板继续充钱；反之，周末流量极低的备用号若混入黄色预警甚至停充，会造成严重误杀。 | **24 小时桶 + 4 时段稳定性 + 强制含切流口径 + 独立中性态 + 全维解耦**：显式量化高峰跌落 $\Delta_{\text{peak}}$ 与跨时段变异系数 $\text{CV}$，引入「晚高峰崩盘一票降档」与「Failover 隐性失血披露」；将 `insufficient_data` 独立为灰色非操作态；且 `daily.go` 固定以 `scoring_scope: "full_daily_baseline"` 运行，**严格解耦于实时调度维度开关**。 |
| **6. 如何支持运维自由组合实时评分维度而不引发误判或安全漏洞？** | 不同中转站诉求差异极大（如部分站长只想按 `LatencyMS` 测速快慢排优先级，或关闭 `stability` 抖动只看 `reliability + ttft`）；但直接关闭维度容易导致：① 旧配置反序列化 `bool` 零值全关；② `unusedLatW` 泄漏到已关闭维度；③ 缺某维数据的账号被拉回中性分乱改优先级；④ 切维度瞬间分值跳变误触发紧急降权；⑤ 关掉 `reliability` 后误把 401/error 死号放回主力池。 | **安全维度组合引擎**：① 三态 `*bool` `scoring.dimensions`（前 4 维 `nil` 默认 `true`，第 5 维 `cache_rate` 默认 `false` Opt-In，至少启用 1 维）；② 启用集内动态权重重归一化 + `unusedLatW` 受限分流 + `allow_duration_fallback`；③ 维度对齐样本量与纯探针 `probe_bayes_k=0.25`；④ `missing_active_data_policy="hold_priority"` 缺信号保原优先级；⑤ 物理安全硬护栏常驻；⑥ `scoring_profile_hash` 变化自动重置 EMA 基线防误触紧急旁路。 |
| **7. 如何在多平台号池中公平度量「缓存命中率」并避免误杀短 Prompt 账号？** | 部分上游渠道或“偷缓存”转发号在大上下文请求中完全不命中 Prompt Cache，导致账单成本倍增与响应变慢；但跨平台（`openai`/`anthropic`/`grok`/`gemini`）Token 字段口径易混淆，且 `< 1024` Token 的短 Prompt 协议本身不支持缓存，若直接按总命中率扣分会严重误杀短请求账号；同时既有 4 维配置升级后绝不能发生评分漂移或无故重置 EMA。 | **跨平台可加口径 + 协议资格谓词 + 锚定对数成本核（v2）+ Opt-In 第 5 维**：① 统一总输入 $T_i = \text{input}_i + \text{cache\_creation}_i + \text{cache\_read}_i$，区分展示/账单命中率 `cache_hit_rate_pct` 与协议资格评分命中率 `cache_eligible_hit_rate_pct`（资格谓词 $E_i: T_i \ge 1024 \lor \text{cache\_read}_i > 0 \lor \text{cache\_creation}_i > 0$）；② 评分核 `engCacheRateScore(r; g, w)` 采用锚定对数成本坐标 $u(r) = -\ln(1-0.9r)/\ln 10$（默认 `good=90%→88分 / warn=80%→60分`、`min_requests=8`、`min_input_tokens=16384`）并引入多窗首轮冷启阻尼 `cacheDampK = max(dampK, 6.0)`；③ `scoring.dimensions.cache_rate` 默认 `false`（Opt-In），未开启时旧 4 维配置的分值、优先级与 `ScoringProfileHash` 保持 100% 一致，开启时通过 `|cache_v=2` 平滑重置 EMA。 |

---

## 2. Module 0：特征工程与稀疏 `LatencyMS` 融合

### 2.1 数据源边界与单次扫描采集策略（Data Engineering 约束）

所有特征均基于 Sub2API 只读 PostgreSQL 视图计算（沿用 `default_transaction_read_only=on` 与 `statement_timeout=3000ms` 红线）：

| 数据源 | 关键字段 | 复用/增量说明 |
| :--- | :--- | :--- |
| `usage_logs` | `account_id`, `first_token_ms`, `duration_ms`, `input_tokens`, `cache_creation_tokens`, `cache_read_tokens`, `created_at` | **复用** `idx_usage_logs_account_created_at`；单次扫描 `[t-6h, t)` 并用 `FILTER (WHERE created_at >= ...)` 一次产出 `15m / 1h / 6h` 三窗聚合（含缓存 Token 与资格统计，**零额外索引扫描**），避免 DB 查询放大。 |
| `ops_error_logs` | `account_id`, `upstream_errors`, `status_code`, `upstream_status_code`, `error_type`, `error_phase`, `is_count_tokens`, `is_business_limited`, `error_owner`, `created_at` | **复用** [repo.go](../plugin-host/internal/telemetry/repo.go#L279-L361) 中的 `classifiedEventsCTE`（多跳 Failover 展开 + 6 桶 MECE 分类 + 噪音剔除），同样在 `[t-6h, t)` 内单次扫描分窗聚合。 |
| `accounts` | `id`, `platform`, `status`, `schedulable`, `priority`, `rate_limit_reset_at`, `overload_until`, `temp_unschedulable_until`, `updated_at` | **增量读取** `priority`（用于计算 `priority_delta` 建议差值）与 `updated_at`（辅助判断持续 `error` 时长）。 |
| `scheduled_test_plans` JOIN `scheduled_test_results` | `account_id`, `status`, `latency_ms`, `error_message`, `created_at` | **增量只读查询**：实时模块按 `account_id` 取 `[t-48h, t)` 内最近 $M \le 3$ 条测试结果；日级模块取目标自然日 `[day_start, day_end)` 全量测试结果。 |
| `settings` | `key = 'ops_monitoring_enabled'` | **复用**：若为 `false`，可靠性维度平滑退化并透传 `data_completeness` 告警。 |

---

### 2.2 多时间尺度在线特征融合（Multi-Timescale Rolling Windows）

在评估时刻 $t$，对每个账号采集 3 个嵌套时间窗 $j \in \{1, 2, 3\}$：
- $w_1 = \text{15m}$（突发敏感窗，名义权重 $\omega_1 = 0.50$）
- $w_2 = \text{1h}$（主力运行窗，名义权重 $\omega_2 = 0.30$）
- $w_3 = \text{6h}$（基线稳定窗，可选配置为 `24h`，名义权重 $\omega_3 = 0.20$）

记窗口 $w_j$ 内的总上游尝试数（`success_count + error_count`）为 $n_j$（由于嵌套关系，恒有 $0 \le n_1 \le n_2 \le n_3$）。

#### 样本感知动态权重重归一化
若直接对有样本的窗口按固定 $\omega_j$ 归一化，当 `15m` 仅发生 1 次请求且碰巧失败时，该单次事件就会占据 50% 权重。为此引入窗口级阻尼常数 $k_w = 2$（可配置）：

$$\tilde{\omega}_j = \omega_j \cdot \frac{n_j}{n_j + k_w}, \qquad j \in \{1, 2, 3\}$$

$$\hat{\omega}_j = \begin{cases} \dfrac{\tilde{\omega}_j}{\sum_{m=1}^{3} \tilde{\omega}_m}, & \text{if } \sum_{m=1}^{3} \tilde{\omega}_m > 0 \\ 0, & \text{otherwise} \end{cases}$$

- **零样本窗口自动退出**：当 $n_1 = 0$ 时 $\tilde{\omega}_1 = 0$，剩余权重平滑重分配给 `1h` 与 `6h`（如 `1h=20, 6h=100` 时 $\hat{\omega} \approx (0,\, 0.582,\, 0.418)$）。
- **大样本收敛至名义权重**：当 $n_1=30, n_2=120, n_3=600$ 时，$\hat{\omega} = (0.487,\, 0.306,\, 0.207) \approx (0.50,\, 0.30,\, 0.20)$。
- **TTFT 专属窗口权重** $\hat{\omega}_j^{\text{ttft}}$：采用完全相同的公式，仅将 $n_j$ 替换为各窗的 `ttft_sample_count` $n_j^{\text{ttft}}$，确保纯非流式时段不污染流式延迟融合。
- **缓存命中率专属窗口权重** $\hat{\omega}_j^{\text{cache}}$：将 $n_j$ 替换为各窗的可缓存资格请求数 $n_j^{\text{elig}}$，且阻尼常数采用 **`cacheDampK = max(dampK, 6.0)`**（首轮对话 Turn-1 冷启动保护，避免短窗内刚发起 1~2 次新会话写入缓存尚未复用时拉低整窗命中率）。

#### 时间衰减有效样本量 $n_{\text{eff}}$
用于全局经验贝叶斯置信度平滑（保留嵌套窗口不重复计数特性，同时令陈旧样本自然软化）：

$$n_{\text{eff}} = n_{15\text{m}} + 0.60 \cdot (n_{1\text{h}} - n_{15\text{m}}) + 0.30 \cdot (n_{6\text{h}} - n_{1\text{h}})$$

恒满足 $n_{15\text{m}} \le n_{\text{eff}} \le n_{6\text{h}}$ 且每一增量项均非负。若账号仅在 4 小时前有 10 次请求、近 1 小时 0 流量，则 $n_{\text{eff}} = 3.0$，置信度自然向中性先验回落。同理，对可缓存资格请求数按相同嵌套系数计算缓存有效样本量 $n_{\text{eff}}^{\text{cache}} = n_{15\text{m}}^{\text{elig}} + 0.60 \cdot (n_{1\text{h}}^{\text{elig}} - n_{15\text{m}}^{\text{elig}}) + 0.30 \cdot (n_{6\text{h}}^{\text{elig}} - n_{1\text{h}}^{\text{elig}})$。

---

### 2.3 错误严重度加权罚分率（Error Severity Weighted Penalty Rate）

严格对齐 [grading.go](../plugin-host/internal/telemetry/grading.go#L42-L84) 中的 6 桶 MECE 错误分类，按运维破坏力赋予不同严重度权重 $v_c$ 与影响面系数 $m$：

| MECE 错误桶 `err_category` | 典型错误 | 严重度权重 $v_c$ | 设定依据（Algorithm × Ops 共识） |
| :--- | :--- | :---: | :--- |
| `auth` | `401/403`、`account_auth`、`credential_failover` | **3.0** | **致命硬伤**：凭证失效/封号不会自愈，且同时触发硬封顶机制 |
| `timeout` | `408/504`、`first_output_timeout`、代理 EOF/断连 | **2.0** | **高危硬错**：长耗时阻塞用户并引发重度卡顿 |
| `5xx` | `500/502/503`、`529 Overloaded` | **1.5** | **上游硬错**：服务端异常或过载 |
| `other` | 未归类 `status=0` 等兜底错误 | **1.0** | 中性基准权重 |
| `429` | `429` / `rate_limit_error` | **0.75** | **容量软错**：中转号池中常反映“好渠道打满额度”，实时应平滑让流，但日评不可过度误杀 |
| `4xx` | `400/404/413/422` 等其他客户端/入参错 | **0.50** | **轻度软错**：多与请求体或单模型映射有关 |

**影响面乘子（Client-Visible vs Recovered Failover）**：
- **客户端可见错误**（`is_recovered = false`）：$m_{\text{vis}} = 1.0$
- **已恢复 Failover 错误**（`is_recovered = true`）：$m_{\text{rec}} = 0.70$（实时视图受 `include_recovered_failovers` 开关控制，关闭时 $m_{\text{rec}} = 0$；**日级评估强制开启 $m_{\text{rec}} = 0.70$**，确保抓出躲在切流背后隐性失血的病号）。
  > 例如：一次被 Failover 切流掩盖的 `429`，等效严重度贡献为 $0.75 \times 0.70 = 0.525$；一次让客户端直接报错的 `timeout`，等效贡献为 $2.0 \times 1.0 = 2.0$。

窗口 $w_j$ 内的加权错误分子与严重度罚分率：

$$E_j^{\text{sev}} = \sum_{e \in \text{errors}(w_j)} v_{\text{cat}(e)} \cdot m_{\text{rec/vis}}(e), \qquad r_j^{\text{sev}} = \frac{E_j^{\text{sev}}}{\max(n_j,\, 1)}$$

多时间尺度融合后的综合严重度罚分率：

$$r_{\text{sev}} = \sum_{j=1}^{3} \hat{\omega}_j \cdot r_j^{\text{sev}}$$

同时额外统计**硬错误率**（用于日级加仓/停充护栏）：

$$r_{\text{hard}} = \frac{\text{error\_auth\_count} + \text{error\_timeout\_count} + \text{error\_5xx\_count}}{\max(\text{total\_requests},\, 1)}$$

---

### 2.4 尾延迟稳定度 / 抖动特征（Tail Stability / Jitter Ratio）

中位数（P50）低但长尾（P95）飙升的「抽风型」上游极度破坏编程/对话体感。定义防除零、防极速放大的抖动比 $J$：

- **流式主力口径**（当流式有效样本 $n_{\text{ttft}} \ge 3$ 时）：
  $$J = \frac{\text{TTFT\_P95}_{\text{blend}}}{\max(\text{TTFT\_P50}_{\text{blend}},\, 100\text{ms})}$$
  > 分母设定 `100ms` 下限保护：避免极快节点（如 `P50=25ms, P95=150ms`）被误算为 6 倍剧烈抖动。
- **纯非流式兜底口径**（当 $n_{\text{ttft}} < 3$ 且 `duration_p50_ms`, `duration_p95_ms` 可用时）：
  $$J = \frac{\text{Duration\_P95}_{\text{blend}}}{\max(\text{Duration\_P50}_{\text{blend}},\, 500\text{ms})}$$

其中融合分位值为各有效窗口的样本感知加权和：$\text{TTFT\_P95}_{\text{blend}} = \sum_j \hat{\omega}_j^{\text{ttft}} \cdot \text{TTFT\_P95}_j$（`P50` 与 `Duration_P50` 同理）。

---

### 2.5 稀疏 `LatencyMS` 融合与成本感知非对称安全规则

`scheduled_test_plans` JOIN `scheduled_test_results` 提供的 `latency_ms` 具备**高经济成本、高稀疏性、可能老化**三大特征。

#### 1) 新鲜度指数衰减函数
记账号最近一次定时测速距当前时刻的年龄为 $\Delta t = \max(0,\, t - t_{\text{last\_test}})$（单位：小时）。设半衰期 $H_{\text{lat}} = 6\text{h}$（对应时间常数 $\tau_{\text{lat}} = H_{\text{lat}} / \ln 2 \approx 8.656\text{h}$），硬过期阈值 $T_{\text{max}} = 48\text{h}$（均可配置）：

$$f_{\text{fresh}}(\Delta t) = \begin{cases} \exp\!\left(-\dfrac{\Delta t}{\tau_{\text{lat}}}\right), & 0 \le \Delta t \le T_{\text{max}} \text{ 且存在测速记录} \\ 0, & \Delta t > T_{\text{max}} \text{ 或无测速记录} \end{cases}$$

**新鲜度衰减与有效权重对照表**（名义权重 $w_{\text{lat},0} = 0.15$）：

| 测速距今时长 $\Delta t$ | 新鲜度 $f_{\text{fresh}}(\Delta t)$ | 有效测速权重 $w_{\text{lat}}^{\text{eff}}$ | 释放并重分配给在线信号的权重 $\Delta w_{\text{lat}}$ |
| :---: | :---: | :---: | :---: |
| `0h`（刚测完） | `1.0000` | `0.1500` | `0.0000` |
| `1h` | `0.8909` | `0.1336` | `0.0164` |
| `2h` | `0.7937` | `0.1191` | `0.0309` |
| `6h`（半衰期） | `0.5000` | `0.0750` | `0.0750` |
| `12h` | `0.2500` | `0.0375` | `0.1125` |
| `24h` | `0.0625` | `0.0094` | `0.1406` |
| `36h` | `0.0156` | `0.0023` | `0.1477` |
| `> 48h` / 缺失 | `0.0000` | `0.0000` | `0.1500`（100% 平滑转移，零惩罚） |

#### 2) 近期多次测速聚合与在线 `duration_ms` 兜底
- 取 `[t - 48h, t)` 内最近 $M \le 3$ 条有效测速记录：
  - 若**最新一条**测速成功（`status == 'success'` 且 `latency_ms > 0`），按各条成功测速的新鲜度加权求均值 $\text{LatencyMS}_{\text{blend}}$（避免单次轻微波动），代入统一延迟核计算 $S_{\text{probe}}$。
  - 若**最新一条**测速失败（`status != 'success'`），置 $S_{\text{probe}} = 0$，并触发下方非对称安全规则。
- 释放权重 $\Delta w_{\text{lat}} = w_{\text{lat},0} - w_{\text{lat}}^{\text{eff}}$ 按比例平滑重分配给在线信号：
  - `40%` 分配给在线端到端耗时子分 $S_{\text{dur}}$（基于 `duration_p50_ms`，天然规避长输出尾值干扰）
  - `35%` 分配给在线首字速度子分 $S_{\text{ttft}}$
  - `25%` 分配给在线可靠性子分 $S_{\text{rel}}$

#### 3) 四大非对称安全规则（Asymmetric Safety Rules）

| 场景 | 触发条件 | 数学处理与行为保障 |
| :--- | :--- | :--- |
| **场景 A：缺失/陈旧 `LatencyMS` + 健康在线流量** | 无测速或 $\Delta t > 48\text{h}$，$n_{\text{eff}} > 0$ | $w_{\text{lat}}^{\text{eff}} = 0$，全额 `0.15` 权重平滑转移至在线 `duration_ms` + `TTFT` + 可靠性 → **绝对零扣分**，绝不误杀好账号。 |
| **场景 B：近期失败测速（$\Delta t \le 2\text{h}$）+ 在线流量稀疏** | 最新测速 `status != 'success'` 且 $\Delta t \le 2\text{h}$ 且测速**之后**在线成功数 `< 2` | **分两档精准处置**：① 若 `error_message` 命中鉴权特征（`401/403/unauthorized/forbidden/invalid_api_key/permission`）→ 视同致命鉴权错，硬封顶 **$S_{\text{raw}} \le 15$** 且 EMA $\alpha = 1.0$；② 若为非鉴权错（单次 `timeout/529/429/5xx`）→ $S_{\text{probe}} = 0$ 且**温和封顶 $S_{\text{raw}} \le 55$**（移出头部但防凌晨偶发抖动直接打死）。**一旦测速之后真实在线成功 $\ge 2$ 次，自动解除测速失败封顶！** |
| **场景 C：陈旧好测速 + 在线劣化** | 例如 `12h` 前测速 `800ms` 成功，但近 `15m/1h` 在线报错 18%、TTFT 飙升至 6s | $f_{\text{fresh}}(12\text{h}) = 0.25 \implies$ 旧测速仅占 `3.75%` 权重，在线可靠性+TTFT+抖动占 `96.25%` 权重 → 在线劣化瞬时主导评分（直降 `~44` 分），绝不被旧测速蒙蔽。 |
| **场景 D：在线流量与有效 `LatencyMS` 双缺失（冷启动/长期静默）** | $n_{6\text{h}} = 0$ 且 $f_{\text{fresh}} = 0$，且账号无实时 `error` 状态 | 赋予中性冷启动先验分 **$S_{\text{raw}} = S_{\text{prior}} = 72.0$**。在默认 `missing_active_data_policy = "hold_priority"` 策略下，**保持当前 `current_priority` 不变**（防误改人工预设或温备号）；若设为 `"prior_score"` 则映射至温备优先级 **`P = 239`**。同时输出 `needs_low_cost_probe = true`（受单账号冷却 `6h` 与全局每小时探活预算上限约束）。 |

---

### 2.6 跨平台缓存命中率特征与协议资格谓词（Cache Hit Rate Telemetry）

在 Sub2API 只读表 `usage_logs` 中，`input_tokens`、`cache_creation_tokens`、`cache_read_tokens` 三列均为 `INTEGER NOT NULL DEFAULT 0`；经源码实证，在全平台（`openai` / `anthropic` / `grok` / `gemini`）中 `input_tokens` 均表示**未命中缓存的输入 Token 数**（与缓存写入/缓存读取严格互斥），因此采用跨平台统一可加总输入口径（复用现有 `usage_logs` 单次索引扫描，**零额外 DB 扫描**）：

1. **单次请求总 Prompt 输入 Token**：
   $$T_i = \text{input}_i + \text{cache\_creation}_i + \text{cache\_read}_i$$
2. **展示 / 账单口径总缓存命中率（`cache_hit_rate_pct`）**：
   $$r_{\text{bill}} = \begin{cases} 100 \times \dfrac{\sum_i \text{cache\_read}_i}{\sum_i T_i}, & \sum_i T_i > 0 \\ \texttt{null}, & \sum_i T_i = 0 \end{cases}$$
   用于账单成本直观观测与表格/抽屉主展示。
3. **协议级可缓存资格谓词（Scoring Eligibility Predicate $E_i$）**：
   $$E_i \iff \big(T_i \ge 1024\big) \lor \big(\text{cache\_read}_i > 0\big) \lor \big(\text{cache\_creation}_i > 0\big)$$
   - 依据主流大模型 Prompt Caching 协议最低生效门槛（`1024` tokens），排除短 Prompt（如标题生成、短问答、轻量分类）对评分的噪音干扰，**保护短 Prompt 账号不被误罚**；
   - 同时精准捕获「大上下文但 `cache_read = 0` 且 `cache_creation = 0`」的**偷缓存 / 禁用缓存上游渠道**（此类请求满足 $T_i \ge 1024$，必纳入 $E_i$ 分母并拉低得分）。
4. **评分口径可缓存命中率（`cache_eligible_hit_rate_pct`）**：
   $$r_{\text{elig}} = \begin{cases} 100 \times \dfrac{\sum_{i \in E} \text{cache\_read}_i}{\sum_{i \in E} T_i}, & \sum_{i \in E} T_i > 0 \\ \texttt{null}, & \text{otherwise} \end{cases}$$
5. **最小有效门槛与多窗首轮冷启阻尼**：
   - 单窗/融合信号可用门槛：可缓存资格请求数 `eligible_requests >= min_requests`（默认 `8`）**且**可缓存资格总输入 `eligible_input_tokens >= min_input_tokens`（默认 `16384`）。未达门槛时该维标记为不可用，绝不扣分；
   - 多时间尺度融合使用阻尼常数 **`cacheDampK = max(dampK, 6.0)`** 计算 $\hat{\omega}_j^{\text{cache}}$，有效平滑多轮对话 Turn-1 仅写入缓存尚未命中的冷启动波动：
     $$r_{\text{cache,blend}} = \sum_{j=1}^{3} \hat{\omega}_j^{\text{cache}} \cdot r_{j,\text{elig}}$$

---

## 3. Module 1：动态账号质量评分模型（$S_{\text{dyn}} \in [0, 100]$）

动态评分具备完全闭式、可拆解、无奇点、与运维现有阈值联动的特性。

### 3.1 统一延迟评分核 $\Phi(x; g, w)$

为保证 TTFT、`LatencyMS`、`duration_ms` 三类耗时指标具有一致的曲线形态、单调性与数值稳定性，定义通用分片平滑核（在 $g$ 和 $w$ 处严格连续，超阈值后指数平滑趋近于 $0^+$ 永不出现负数或过早截断）：

$$\Phi(x;\; g, w) = \begin{cases} 100 - 15 \cdot \dfrac{x}{g}, & 0 \le x \le g \\[8pt] 85 - 40 \cdot \dfrac{x - g}{w - g}, & g < x \le w \\[8pt] 45 \cdot \exp\!\left(-1.0 \cdot \dfrac{x - w}{\max(w - g,\, 1000)}\right), & x > w \end{cases}$$

其中 $g > 0$ 为健康阈值，$w > g$ 为告警阈值（`x < 0` 时钳位至 `0`）。

| 输入耗时 $x$ | TTFT P95 核 $\Phi(x;\, 2000, 5000)$ | 定时测速核 $\Phi(x;\, 2500, 6000)$ |
| :---: | :---: | :---: |
| `300ms` | `97.8` | `98.2` |
| `500ms` | `96.2` | `97.0` |
| `1000ms` | `92.5` | `94.0` |
| `2000ms` | `85.0`（健康界） | `88.0` |
| `3500ms` | `65.0` | `73.6` |
| `5000ms` | `45.0`（告警界） | `56.4` |
| `8000ms` | `16.6` | `25.4` |
| `12000ms` | `4.4` | `8.1` |

---

### 3.2 五大可解释子分计算公式（4 维默认 + 第 5 维 Opt-In 缓存命中率）

#### 1) 可靠性 / 错误严重度子分 $S_{\text{rel}} \in [0, 100]$（名义权重 $w_{\text{rel},0} = 0.45$）
复用配置项 $r_{\text{good}} = \text{error\_rate\_good\_pct}/100$（默认 `0.02`）、$r_{\text{warn}} = \text{error\_rate\_warn\_pct}/100$（默认 `0.10`）：

$$S_{\text{rel}}(r_{\text{sev}}) = \begin{cases} 100, & r_{\text{sev}} \le 0 \\[6pt] 100 - 12 \cdot \dfrac{r_{\text{sev}}}{r_{\text{good}}}, & 0 < r_{\text{sev}} \le r_{\text{good}} \;\; (\text{当 } r_{\text{good}} > 0) \\[8pt] 88 - 43 \cdot \dfrac{r_{\text{sev}} - r_{\text{good}}}{\max(r_{\text{warn}} - r_{\text{good}},\, 10^{-6})}, & r_{\text{good}} < r_{\text{sev}} \le r_{\text{warn}} \\[8pt] 45 \cdot \exp\!\left(-1.2 \cdot \dfrac{r_{\text{sev}} - r_{\text{warn}}}{\max(r_{\text{warn}},\, 0.05)}\right), & r_{\text{sev}} > r_{\text{warn}} \end{cases}$$

> 数值验证：`0%→100.0`，`1%→94.0`，`2%→88.0`，`5%→71.9`，`8%→55.8`，`10%→45.0`，`15%→24.7`，`20%→13.6`，`30%→4.1`，`50%→0.4`。  
> 当 `ops_monitoring_enabled == false` 或 $n_{6\text{h}} = 0$ 时，$S_{\text{rel}}$ 标记为不可用，权重参与重归一化。

#### 2) TTFT 首字速度子分 $S_{\text{ttft}} \in [0, 100]$（名义权重 $w_{\text{ttft},0} = 0.25$）
兼顾中位数常规体感（30%）与 P95 长尾 SLO（70%），直接联动 `thresholds.ttft_p95_good_ms`（$g_{\text{ttft}}=2000\text{ms}$）与 `thresholds.ttft_p95_warn_ms`（$w_{\text{ttft}}=5000\text{ms}$）：

$$S_{\text{ttft}} = 0.30 \cdot \Phi(\text{TTFT\_P50}_{\text{blend}};\; 0.55 g_{\text{ttft}},\, 0.55 w_{\text{ttft}}) + 0.70 \cdot \Phi(\text{TTFT\_P95}_{\text{blend}};\; g_{\text{ttft}},\, w_{\text{ttft}})$$

> **纯非流式 / 图片账号保护**：当所有窗口 `ttft_sample_count == 0` 时，$S_{\text{ttft}}$ 标记为不可用，其 `0.25` 权重平滑重分配至可靠性与端到端 `duration_ms`，**绝不因无流式样本扣分**。

#### 3) 端到端延迟子分 $S_{\text{lat}}$（融合 $S_{\text{probe}}$ 与 $S_{\text{dur}}$，总名义权重 $w_{\text{lat},0} = 0.15$）
- 定时测速子分：$S_{\text{probe}} = \Phi(\text{LatencyMS}_{\text{blend}};\; g_{\text{lat}}=2500,\, w_{\text{lat}}=6000)$（测速失败为 `0`，无有效测速则不可用）。
- 在线耗时兜底子分：$S_{\text{dur}} = \Phi(\text{Duration\_P50}_{\text{blend}};\; g_{\text{dur}}=8000,\, w_{\text{dur}}=25000)$（无 `duration_ms` 样本则不可用）。

#### 4) 稳定度 / 抖动子分 $S_{\text{stab}} \in [0, 100]$（名义权重 $w_{\text{stab},0} = 0.15$）

$$S_{\text{stab}}(J) = \begin{cases} 100, & J \le 1.5 \\ 100 - 20 \cdot \dfrac{J - 1.5}{1.5}, & 1.5 < J \le 3.0 \\ 80 - 40 \cdot \dfrac{J - 3.0}{3.0}, & 3.0 < J \le 6.0 \\ 40 \cdot \exp\!\big(-0.35 \cdot (J - 6.0)\big), & J > 6.0 \end{cases}$$

> 例如：`P50=500ms, P95=1200ms` ($J=2.4$) → `88.0`；`P50=500ms, P95=1800ms` ($J=3.6$) → `72.0`（提前捕捉长尾毛刺）；`P50=400ms, P95=3600ms` ($J=9.0$) → `14.0`。

#### 5) 缓存命中率子分 $S_{\text{cache}} \in [0, 100]$（第 5 维 Opt-In，默认关闭；名义权重 $w_{\text{cache},0} = 0.15$）
采用**锚定对数成本核（Anchored Log-Cost Kernel, v2）** **`engCacheRateScore(r; g, w)`**。鉴于 Prompt Cache 读价约为原价 `0.1x`，高命中区每提升几个百分点都会带来显著的边际成本下降，先将命中率 $r = \text{clamp}(r_{\text{cache,blend}}, 0, 100)/100$ 映射至归一化对数成本节省坐标：

$$u(r) = -\dfrac{\ln(1 - 0.9 r)}{\ln 10} \in [0, 1]$$

再在锚点 **`good = 88.0`**（默认 $g = 90.0\%$）与 **`warn = 60.0`**（默认 $w = 80.0\%$）处分片连续映射：

$$S_{\text{cache}}(r;\; g, w) = \begin{cases} 88 + 12 \cdot \dfrac{u(r) - u(g)}{1 - u(g)}, & r \ge g \\[8pt] 60 + 28 \cdot \dfrac{u(r) - u(w)}{u(g) - u(w)}, & w \le r < g \\[8pt] 60 \cdot \left(\dfrac{u(r)}{u(w)}\right)^{1.35}, & 0 \le r < w \end{cases}$$

| 融合资格缓存命中率 $r$ | `engCacheRateScore(r; 90, 80)` | 业务语义分区（默认编码 Agent 基准） |
| :---: | :---: | :--- |
| **`100%`** | **`100.0`** | 满分上界（极高复用） |
| `98%` | `96.9` | 顶级编码 Agent 稳定复用 |
| `95%` | `93.1` | 优秀缓存命中（一线主力） |
| **`90%`（`good_pct`）** | **`88.0`** | 健康锚点（`S_good = 88.0`） |
| `85%` | `72.7` | 轻度偏低过渡区 |
| **`80%`（`warn_pct`）** | **`60.0`** | 告警锚点（`S_warn = 60.0`） |
| `70%` | `43.0` | 低命中陡降惩罚区（凸指数 `1.35` 加速分离） |
| `50%` | `21.6` | 重度低缓存预警 |
| **`0%`** | **`0.0`** | 零命中 / 偷缓存渠道（封底 `0` 分） |

> **低量保护与无损退出**：仅当 `cache_eligible_requests >= min_requests`（默认 `8`）且 `cache_eligible_input_tokens >= min_input_tokens`（默认 `16384`）时，$S_{\text{cache}}$ 才标记为可用并参与加权；未达门槛的短 Prompt 或稀疏流量账号直接标记该维不可用，权重在其余可用启用维度间平滑重归一化，**绝不误罚**。混合对话池运维可自由调低至如 `(50%, 20%)`，锚定核自动平滑适配。

---

### 3.3 五维自由组合、动态权重重归一化、贝叶斯收缩、实时惩罚与非对称 EMA

#### Step 0：三态 `*bool` `scoring.dimensions` 配置模型与 Opt-In 向后兼容规则
实时动态评分支持运维通过 `scoring.dimensions` 自由启用 5 大核心维度（`reliability`、`ttft`、`latency`、`stability`、`cache_rate`）的任意非空组合，同时严格保障旧配置 100% 向后兼容：
- **三态 `*bool` 语义（4 维默认开 + 第 5 维 Opt-In 默认关）**：
  - 既有 4 维（`reliability`、`ttft`、`latency`、`stability`）及 `allow_duration_fallback` 为 `*bool`，JSON 省略或 `null`（`nil`）时默认 **`true`**；
  - 新增第 5 维 **`cache_rate`** 同样为 `*bool`，但省略或 `null`（`nil`）时默认 **`false`（Opt-In）**。旧版 4 维配置无缝升级后，分值、优先级与 `ScoringProfileHash` 保持 **100% 完全一致（零误触发 EMA 重置）**。
- **一键启用与自动权重归一化**：`scoring.weights.cache_rate` 默认预设为 **`0.15`**；后端对所有已启用维度的相对权重自动重归一化（要求 **`enabledCount >= 1`** 且启用维度权重之和 **`enabledSum >= 0.01`**），运维只需一键打开 `cache_rate` 开关即可立即生效，无需手动凑齐 `sum = 1.0`。
- **在线耗时兜底开关 `allow_duration_fallback`**（默认 `true`）：仅在 `latency` 维度启用时生效；当开启时允许缺失/陈旧测速的剩余权重分流至在线 `duration_ms`；当关闭时（如**纯定时测速单维模式**）严禁使用在线 `duration_ms` 替代探针延迟。
- **缺信号策略 `missing_active_data_policy`**（默认 `"hold_priority"`，可选 `"fallback_prior"` / `"prior_score"`）：当账号在**所有已启用维度**上均无可用数据时，决定是保持原优先级不变还是回退先验分映射。

#### Step 1：启用集内动态权重重归一化与 `unusedLatW` 受限分流
记 5 维启用掩码 $e_{\text{rel}}, e_{\text{ttft}}, e_{\text{lat}}, e_{\text{stab}}, e_{\text{cache}} \in \{0, 1\}$（$\sum e_m \ge 1$），并记 $e_{\text{dur}} = e_{\text{lat}} \land \text{allow\_duration\_fallback}$。

1. **启用集内名义权重重归一化**：
   $$W_{\text{en}} = \sum_{m \in \{\text{rel, ttft, lat, stab, cache}\}} e_m \cdot w_{m,0}, \qquad \tilde{w}_m = \frac{e_m \cdot w_{m,0}}{W_{\text{en}}}$$
   未启用维度恒有 $\tilde{w}_m = 0$，绝不参与观测分加权（当 `cache_rate = false` 时，$W_{\text{en}}$ 与 $\tilde{w}_m$ 严格退化为经典 4 维结果）。
2. **测速新鲜度衰减与 `unusedLatW` 受限分流（严禁溢入 `cache_rate`）**：
   - 若 `latency` 已启用：$w_{\text{probe}} = \tilde{w}_{\text{lat}} \cdot f_{\text{fresh}}(\Delta t) \cdot \mathbb{I}[\text{probe 可用}]$，未用测速权重 $\text{unusedLatW} = \max(0,\, \tilde{w}_{\text{lat}} - w_{\text{probe}})$；
   - 若 `latency` 已关闭：$w_{\text{probe}} = 0$ 且 $\text{unusedLatW} = 0$。
   - **受限分流接收者集合**（仅向「已启用且本账号当前有可用数据」的在线延迟/可靠性接收者按相对比例分流，**`unusedLatW` 绝不溢入 `cache_rate` 或任何已关闭维度**）：
     $$g_{\text{dur}} = 0.40 \cdot \mathbb{I}[e_{\text{dur}} \land \text{dur 可用}], \quad g_{\text{ttft}} = 0.35 \cdot \mathbb{I}[e_{\text{ttft}} \land \text{ttft 可用}], \quad g_{\text{rel}} = 0.25 \cdot \mathbb{I}[e_{\text{rel}} \land \text{rel 可用}]$$
     令 $G = g_{\text{dur}} + g_{\text{ttft}} + g_{\text{rel}}$（当 $G = 0$ 时 $\text{unusedLatW}$ 分配量为 `0`，不向 `cache_rate` 或关闭维度泄露）：
     - $w_{\text{rel}} = \big(\tilde{w}_{\text{rel}} + \text{unusedLatW} \cdot \tfrac{g_{\text{rel}}}{G}\big) \cdot \mathbb{I}[e_{\text{rel}} \land \text{rel 可用}]$
     - $w_{\text{ttft}} = \big(\tilde{w}_{\text{ttft}} + \text{unusedLatW} \cdot \tfrac{g_{\text{ttft}}}{G}\big) \cdot \mathbb{I}[e_{\text{ttft}} \land \text{ttft 可用}]$
     - $w_{\text{dur}} = \text{unusedLatW} \cdot \tfrac{g_{\text{dur}}}{G}$
     - $w_{\text{stab}} = \tilde{w}_{\text{stab}} \cdot \mathbb{I}[e_{\text{stab}} \land \text{stab 可用}]$
     - $w_{\text{cache}} = \tilde{w}_{\text{cache}} \cdot \mathbb{I}[e_{\text{cache}} \land \text{cache 可用}]$
3. **最终观测分 $S_{\text{obs}}$**：
   令 $W_{\text{avail}} = w_{\text{rel}} + w_{\text{ttft}} + w_{\text{dur}} + w_{\text{probe}} + w_{\text{stab}} + w_{\text{cache}}$：
   $$S_{\text{obs}} = \begin{cases} \dfrac{\sum_{m} w_m \cdot S_m}{W_{\text{avail}}}, & W_{\text{avail}} > 0 \\ S_{\text{prior}}, & W_{\text{avail}} = 0 \;\; (\text{标记 } \texttt{active\_dimensions\_have\_data = false}) \end{cases}$$

#### Step 2：维度对齐样本量与纯探针新鲜度耦合置信度（`probe_bayes_k = 0.25`）
为避免未启用维度的样本虚抬置信度，或纯定时测速单维模式下被常规 $k=8$ 过度压向先验分 $72.0$，按实际参与评分的启用维度对齐样本与收缩常数：
- **含在线维度参与评分时**（`reliability` / `ttft` / `stability` / **`cache_rate`** 或 `duration` 兜底有有效贡献）：
  - 维度对齐样本量 $n_{\text{aligned}}$：仅统计参与评分维度的有效样本（如纯 `ttft` 模式使用流式时间衰减样本 $n_{\text{eff,ttft}}$；含 `reliability` 时使用全量请求衰减样本 $n_{\text{eff,req}}$；**当 `cache_rate` 启用且可用时，`nOnline` 纳入嵌套衰减的缓存资格有效样本量 $n_{\text{eff}}^{\text{cache}}$**；若叠加探针则加上伪样本 $n_{\text{probe}} = 2 \cdot f_{\text{fresh}}(\Delta t)$）。
  - 常规经验贝叶斯收缩（$k = 8$，$S_{\text{prior}} = 72.0$）：
    $$c = \frac{n_{\text{aligned}}}{n_{\text{aligned}} + k}, \qquad S_{\text{bayes}} = c \cdot S_{\text{obs}} + (1 - c) \cdot S_{\text{prior}}$$
- **纯探针单维模式时**（`pureProbeMode` 要求仅 `latency` 启用且 `!dims.Reliability && !dims.TTFT && !dims.Stability && !dims.CacheRate`，无在线维度参与）：
  - 采用**纯探针新鲜度耦合置信度**，阻尼常数 **`probe_bayes_k = 0.25`**：
    $$c_{\text{probe}} = \frac{f_{\text{fresh}}(\Delta t)}{f_{\text{fresh}}(\Delta t) + 0.25}, \qquad S_{\text{bayes}} = c_{\text{probe}} \cdot S_{\text{obs}} + (1 - c_{\text{probe}}) \cdot S_{\text{prior}}$$
    > 数值特性：刚测完（$f_{\text{fresh}}=1.0$）时 $c_{\text{probe}} = \mathbf{0.80}$，95 分快节点收缩后达 `90.4` 分可顺利进入优质头部；半衰期 6h（$f_{\text{fresh}}=0.5$）时 $c_{\text{probe}} = \mathbf{0.667}$；陈旧 24h（$f_{\text{fresh}}=0.0625$）时 $c_{\text{probe}} = \mathbf{0.20}$ 平滑回归先验；彻底解决单次测速在 $k=8$ 下被压死在 75 分的痛点。

#### Step 3：常驻物理安全硬护栏与实时运行态扣分（绕过维度开关与贝叶斯稀释！）
> **不可绕过红线**：无论 5 维中开启或关闭哪些维度（例如仅开 `cache_rate` 或仅开 `latency`），**平台物理安全硬护栏始终常驻生效**，绝不允许将故障/鉴权失效/限流账号误放回高优主力池！

实时受限加性惩罚（组合封顶 `35` 分防叠加过惩）：
$$\Delta_{\text{rt}} = \min\!\Big(35,\; 18 \cdot \mathbb{I}[\text{is\_rate\_limited\_now}] + 22 \cdot \mathbb{I}[\text{is\_overloaded\_now}] + 25 \cdot \mathbb{I}[\text{is\_temp\_unsched\_now}]\Big)$$

常驻硬安全封顶 $\text{cap}_{\text{hard}}$（取所有命中规则的最小值，默认 `100.0`）：
1. `account_runtime_status ∈ {"error", "disabled"}` $\implies \text{cap}_{\text{hard}} = 0$（致命标识 `is_fatal = true`）
2. `auth_error_immediate_unhealthy && error_auth_count_1h >= 1` $\implies \text{cap}_{\text{hard}} = 15$（`is_fatal = true`）
3. 近期鉴权测速失败（$\Delta t \le 2\text{h}$ 且测速后在线成功 `< 2`） $\implies \text{cap}_{\text{hard}} = 15$（`is_fatal = true`）
4. 近期非鉴权测速失败（$\Delta t \le 2\text{h}$ 且测速后在线成功 `< 2`，在 `latency` 启用时生效） $\implies \text{cap}_{\text{hard}} = 55$（`is_fatal = false`，温和移出头部）

瞬时原始得分：
$$S_{\text{raw}}^{(t)} = \min\!\Big(\text{cap}_{\text{hard}},\; \max\!\big(0,\; S_{\text{bayes}} - \Delta_{\text{rt}}\big)\Big)$$

#### Step 4：非对称 EMA 时序平滑与切维度 `scoring_profile_hash` 自动重置
系统对当前生效的维度开关（`dimensions`、`allow_duration_fallback`、`missing_active_data_policy`）与归一化权重组合计算确定性指纹 **`scoring_profile_hash`**，并持久化于 `scoring/state.json`：
- **旧 4 维零漂移兼容**：当 `dimensions.cache_rate == false`（默认关闭）时，`ScoringProfileHash()` **保持既有 4 维规范串完全不变**，确保升级版本后不发生任何无故 EMA 重置；
- **启用 `cache_rate` 时完整纳入指纹**：当 `dimensions.cache_rate == true` 时，`ScoringProfileHash()` 额外将归一化权重 `w_cache` 与 `scoring.cache_rate` 阈值参数（`good_pct`、`warn_pct`、`min_input_tokens`、`min_requests`）编入指纹，确保开关切换或阈值调优时平滑重置 EMA 基线并防止误触 `emergency_bypass` 紧急熔断。

- **EMA 基线重置条件**（命中任意一条即直接置 $S_{\text{dyn}}^{(t)} = S_{\text{raw}}^{(t)}$）：
  1. **冷启动首次评估**（`!prev.HasEMA`，`ema_reset_reason = "cold_start"`）；
  2. **评估间隔超限**（$> 30\text{m}$，`ema_reset_reason = "stale_gap"`）；
  3. **维度/权重口径变更**（`prev.ScoringProfileHash != "" && prev.ScoringProfileHash != currentProfileHash`，`ema_reset_reason = "profile_changed"`）：**同时强制 `score_drop_from_prev = 0` 并重置 `LastHeadTierIndex = -1`**，防止切换维度引起的分值量纲变化误触发 `emergency_bypass` 紧急熔断降权！
- **常规连续周期非对称平滑（Fast Attack, Cautious Recovery）**：
  $$\alpha = \begin{cases} 1.00, & \text{if } \text{is\_fatal} = \text{true} \text{（致命故障零延迟隔离）} \\ \alpha_{\text{down}} = 0.55, & \text{if } S_{\text{raw}}^{(t)} < S_{\text{dyn}}^{(t-1)} \text{（快速下降）} \\ \alpha_{\text{up}} = 0.25, & \text{if } S_{\text{raw}}^{(t)} \ge S_{\text{dyn}}^{(t-1)} \text{（稳健回升）} \end{cases}$$
  $$S_{\text{dyn}}^{(t)} = \text{clamp}\!\Big(\alpha \cdot S_{\text{raw}}^{(t)} + (1 - \alpha) \cdot S_{\text{dyn}}^{(t-1)},\; 0,\; 100\Big)$$

> **收敛轨迹示意**：若账号从 `92` 骤降至 `40`，第 1 周期即跌至 `63.4`（瞬间移出头部 `[80,100]`），第 2 周期 `50.5`；反之从 `40` 恢复至 `92`，需经历 `53.0 → 62.8 → 70.1 → 75.6 → 79.7 → 82.8` 约 6 个稳定周期才重返头部，彻底杜绝抖动回弹。

#### Step 5：缺启用维信号保持策略（`missing_active_data_policy = "hold_priority"`）
若 `active_dimensions_have_data == false`（账号在所有已启用的维度上均无观测数据）且**未命中物理安全硬护栏**（`!is_fatal && Δ_rt == 0`）：
- 当 `missing_active_data_policy == "hold_priority"`（默认）：在滞回输出阶段直接锁定 `projected_priority = current_priority`（`priority_delta = 0`, `priority_action = "keep"`, `hysteresis_status = "hold_no_active_data"`, `missing_data_hold = true`），避免因缺少某单维数据把正常账号错误拉回先验中性分。
- 当 `missing_active_data_policy == "prior_score"`：使用 $S_{\text{prior}} = 72.0$ 按非线性曲线映射到温备优先级（`P = 239`）。
- 一旦触发物理安全硬护栏（如 `status=error` 或 401/403 鉴权失效），**硬护栏无条件覆盖 `hold_priority`**，立刻执行致命降权隔离。

---

### 3.4 端到端典型场景数值验证（10 类真实账号，全维模式 `1 ~ 1000` 区间）

| 场景 | $n_{\text{eff}}$ | $r_{\text{sev}}$ | TTFT P50/P95 | `LatencyMS` (年龄) | $S_{\text{obs}}$ | 置信度 $c$ | $S_{\text{bayes}}$ | $S_{\text{raw}}$ | 默认建议 $P_{\text{tiered}}$ ($P_{\text{cont}}$) |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: |
| **1. 顶级健康 + 新鲜测速** | 80 | 0.5% | 520 / 1200ms | 900ms (1h) | 94.1 | 0.91 | 92.1 | **92.1** | **P1** (P5) |
| **2. 顶级健康 + 无测速（稀疏）** | 80 | 0.5% | 520 / 1200ms | 无 | 93.9 | 0.91 | 91.9 | **91.9** | **P6** (P5) *(与场景1仅差0.2分，零扣分)* |
| **3. 顶级健康 + 陈旧测速** | 80 | 0.5% | 520 / 1200ms | 900ms (36h) | 93.9 | 0.91 | 91.9 | **91.9** | **P6** (P5) |
| **4. 陈旧好测速 + 在线劣化** | 40 | 18.0% | 2400 / 6200ms | 800ms (12h) | 38.2 | 0.84 | 43.7 | **43.7** | **P771** (P771) *(在线劣化主导)* |
| **5. 新鲜非鉴权测速失败（0在线）** | 0 | — | — | FAIL (0.5h) | 0.0 | 0.19 | 58.3 | **55.0** | **P602** (P602) *(温和移出头部，在线成功2次即解封)* |
| **6. 新鲜鉴权测速失败（0在线）** | 0 | — | — | 401 FAIL (0.5h) | 0.0 | 0.19 | 58.3 | **15.0** | **P982** (P982) *(硬伤秒级隔离)* |
| **7. 全新冷启动（双缺失）** | 0 | — | — | 无 | 72.0 | 0.00 | 72.0 | **72.0** | **保持原优先级** *(hold_priority；prior_score模式为 P239)* |
| **8. 健康但当前限流中** | 60 | 3.0% | 650 / 1500ms | 无 | 86.2 | 0.88 | 84.5 | **66.5** | **P371** (P371) *(平滑让流)* |
| **9. 小样本 1 次 401 鉴权错** | 2 | 150% | 600 / 600ms | 无 | 49.2 | 0.20 | 67.4 | **15.0** | **P982** (P982) *(绕过贝叶斯稀释)* |
| **10. 纯非流式健康账号** | 50 | 1.0% | 非流式 (Dur 4.5s) | 无 | 93.7 | 0.86 | 90.7 | **90.7** | **P6** (P7) *(TTFT 权重无损重分配)* |

---

## 4. Module 2：非线性优先级映射（`1 ~ 1000` 全区间：头部聚集 + 尾部陡峭拉开）

### 4.1 闭式两段非线性映射公式

Sub2API 有效优先级范围为 **`1 ~ 1000`**（`1` 最高、`1000` 最低，严禁硬编码 `100` 上限）。设定默认均衡参数：
- `priority_min` $P_{\min} = 1$，`priority_max` $P_{\max} = 1000$
- `head_score_threshold` $S_{\text{head}} = 80$，`head_priority_ceil` $P_{\text{head}} = 20$
- `head_exponent` $p_{\text{head}} = 1.6$，`tail_steepness` $\gamma = 2.4$

给定动态分 $S \in [0, 100]$，连续非线性映射 $P_{\text{raw}}(S) \in [P_{\min}, P_{\max}]$ 定义为：

$$P_{\text{raw}}(S) = \begin{cases} P_{\min} + (P_{\text{head}} - P_{\min}) \cdot \left(\dfrac{100 - S}{100 - S_{\text{head}}}\right)^{p_{\text{head}}}, & S \ge S_{\text{head}} \quad \text{（头部压缩区 } [1, 20]\text{）} \\[12pt] P_{\text{head}} + (P_{\max} - P_{\text{head}}) \cdot \left(1 - \left(\dfrac{S}{S_{\text{head}}}\right)^{\gamma}\right), & S < S_{\text{head}} \quad \text{（尾部陡峭分离区 } (20, 1000]\text{）} \end{cases}$$

#### 为什么尾部必须选用 $1 - (S/S_{\text{head}})^{\gamma}$ 而非 $((S_{\text{head}}-S)/S_{\text{head}})^{\gamma}$？
对比导数即可一目了然：
- 若误用 $((S_{\text{head}}-S)/S_{\text{head}})^{2.4}$，在 $S = 80^-$ 处导数为 $0$，导致账号跌到 $S=70$ 时 $P$ 仅为 `27`、跌到 $S=50$（已异常！）时 $P$ 仍停在 `113`，**完全无法隔离降级账号**！
- 采用 $1 - (S/S_{\text{head}})^{\gamma}$（$\gamma = 2.4$）：
  - 在头部 $[80, 100]$ 内，平均斜率仅 $|dP/dS| = (20-1)/20 = \mathbf{0.95}$，且在 $S=100$ 处导数为 $0$，所有优质账号高度聚集在 $[1, 20]$（仅占总空间 2%）；
  - 一旦跌破 $S_{\text{head}} = 80$，左导数瞬间跃升至：
    $$\left|\frac{dP}{dS}\right|_{S=80^-} = (P_{\max} - P_{\text{head}}) \cdot \frac{\gamma}{S_{\text{head}}} = 980 \times \frac{2.4}{80} = \mathbf{29.40}$$
    **斜率较头部均值瞬间放大约 31 倍！** 仅下跌 10 分（`80→70`）优先级即拉出 `+269` 档（`20→289`），立刻脱离主力流量池；同时在重度劣化区（`50→30→15→0`）仍保有清晰单调排序（`683→907→982→1000`），充分利用 `1~1000` 的分层分辨率且不提前饱和。

---

### 4.2 头部平顶分档量化与 5 档分布区间

由于 Sub2API 调度器严格按整数 `priority` 分层（仅同 `priority` 内负载均衡），算法支持两种头部输出模式（默认 **`tiered`**）：

1. **默认模式 `head_bucket_mode = "tiered"`（头部平顶分档）**：
   $$P_{\text{target}}(S) = \begin{cases} P_{\min}\;(1), & S \ge 92 \quad \text{（一线主力池：顶级号均匀分摊并发）} \\ 6, & 85 \le S < 92 \quad \text{（二线优质池：主力满载无缝承接）} \\ 15, & 80 \le S < 85 \quad \text{（准优质池：留在头部 [1..20] 内）} \\ \text{round}\big(P_{\text{raw}}(S)\big), & S < 80 \quad \text{（尾部连续陡峭拉开）} \end{cases}$$
   *(档位配置 `head_tiers = [>=92→1, >=85→6, >=80→15]` 均支持自定义；且在 `92 / 85 / 80` 档位边界附加 $\pm 1.5$ 分滞回带，避免 `91.8 ↔ 92.2` 在 `P1` 与 `P6` 间来回跳变。)*
2. **连续细分模式 `head_bucket_mode = "continuous"`**：
   $$P_{\text{target}}(S) = \text{clamp}\big(\text{round}(P_{\text{raw}}(S)),\; P_{\min},\; P_{\max}\big)$$

#### 精确数值映射对照表（`1 ~ 1000` 均衡推荐预设）

| 动态质量分 $S$ | 连续曲线 $P_{\text{raw}}(S)$ | 连续整数 $P_{\text{cont}}$ | **默认平顶分档 $P_{\text{tiered}}$** | 局部斜率 $\left|dP/dS\right|$ | 业务语义分区 |
| :---: | :---: | :---: | :---: | :---: | :--- |
| **100** | `1.00` | `1` | **`1`** | `0.00` | 一线主力池（头部聚集 `1-20`） |
| **95** | `3.07` | `3` | **`1`** | `0.66` | 一线主力池（头部聚集 `1-20`） |
| **92** | `5.39` | `5` | **`1`** | `0.88` | 一线主力池下界 |
| **90** | `7.27` | `7` | **`6`** | `1.00` | 二线优质池（头部聚集 `1-20`） |
| **85** | `12.99` | `13` | **`6`** | `1.28` | 二线优质池下界 |
| **80** | `20.00` | `20` | **`15`** | `29.40` | 头部切分点（准优质池） |
| **75** | `160.62` | `161` | **`161`** | `26.86` | 轻度降级（迅速脱离头部，`21-200`） |
| **72** | `238.96` | `239` | **`239`** | `25.37` | 冷启动先验分对应位置（`prior_score` 模式） |
| **70** | `288.71` | `289` | **`289`** | `24.39` | 降级缓冲带（`201-500`） |
| **65** | `404.61` | `405` | **`405`** | `21.98` | 中度降级（`201-500`） |
| **60** | `508.67` | `509` | **`509`** | `19.65` | 尾部隔离起点（$P > 500$，`501-800`） |
| **50** | `682.80` | `683` | **`683`** | `15.23` | 异常边界（重度降权，`501-800`） |
| **40** | `814.32` | `814` | **`814`** | `11.14` | 严重异常（`801-1000`） |
| **30** | `906.91` | `907` | **`907`** | `7.45` | 濒临瘫痪（`801-1000`） |
| **15** | `982.36` | `982` | **`982`** | `2.82` | 鉴权故障隔离带（`801-1000`） |
| **0** | `1000.00` | `1000` | **`1000`** | `0.00` | 完全不可用（`status=error`） |

#### 标准 5 档优先级分布区间（用于曲线预览与全池分布直方图）

| 档位区间 | 语义定位 | 典型对应分值区间 |
| :---: | :--- | :---: |
| **`1-20`** | 头部优质主力池（含 `P1 / P6 / P15` 三档） | $S \in [80, 100]$ |
| **`21-200`** | 次优备选与探针复活带（含 `P_probe = 180`） | $S \in [74, 80)$ |
| **`201-500`** | 轻中度降级缓冲带（含先验参考 `P239`） | $S \in [61, 74)$ |
| **`501-800`** | 尾部异常降权隔离区（触发防饥饿监控起点 $P \ge 500$） | $S \in [41, 61)$ |
| **`801-1000`** | 严重故障与鉴权失效封底隔离区 | $S \in [0, 41)$ |

```mermaid
xychart-beta
    title "Nonlinear Priority Projection (1-1000): Score S -> Priority P (Lower P = Higher Priority)"
    x-axis [100, 95, 90, 85, 80, 75, 70, 60, 50, 40, 30, 0]
    y-axis "Sub2API Priority P (1=Highest, 1000=Lowest)" 0 --> 1000
    line [1, 3, 7, 13, 20, 161, 289, 509, 683, 814, 907, 1000]
    line [1, 1, 6, 6, 15, 161, 289, 509, 683, 814, 907, 1000]
```
*(注：上曲线为连续映射 $P_{\text{cont}}$，下阶梯线为默认平顶分档 $P_{\text{tiered}}$。)*

---

### 4.3 防抖滞回状态机与防饥饿恢复（Anti-Flap & Anti-Starvation）

记账号当前生效（或上次建议）优先级为 $P_{\text{curr}}$，本周期目标优先级为 $P_{\text{target}}$，上次发生变更的时间为 $t_{\text{last\_change}}$：

#### 1) 四级防抖与缺信号护栏（Anti-Flap Hysteresis）
0. **缺启用维信号保持（Missing Active Data Hold）**：当 `active_dimensions_have_data == false`、`missing_active_data_policy == "hold_priority"` 且未触发物理安全硬护栏时，直接保持 $P_{\text{next}} = P_{\text{curr}}$（`hysteresis_status = "hold_no_active_data"`）。
1. **死区抑制（Deadband）**：若 $|P_{\text{target}} - P_{\text{curr}}| < \delta_P$（默认 `min_priority_delta = 5`），维持 $P_{\text{curr}}$ 不变（不产生建议变更动作）。
2. **最小保持冷却（Minimum Hold Cooldown）**：若距上次变更不足 $T_{\text{hold}} = 5\text{m}$，默认抑制本次变更；**但若命中紧急快速降权条件**（`is_fatal == true` 或 同一 `scoring_profile_hash` 下单周期分值骤降 $S_{\text{dyn}}^{(t)} - S_{\text{dyn}}^{(t-1)} \le -20$），**立即穿透冷却执行降权！**（注：切维度触发 `profile_changed` EMA 重置时，`score_drop_from_prev` 归零，绝不误触发紧急旁路。）
3. **非对称步长限幅（Asymmetric Step Clamp）**：
   - **降权（$P_{\text{target}} > P_{\text{curr}}$）**：**不限幅**，故障账号一步到位隔离至尾部！
   - **升权恢复（$P_{\text{target}} < P_{\text{curr}}$）**：单周期最多提升 `max_step_up = 150`（即 $P_{\text{next}} = \max(P_{\text{target}},\, P_{\text{curr}} - 150)$），防止刚恢复的账号瞬间冲回 `P1` 承受洪峰。

#### 2) 有界防饥饿恢复（Anti-Starvation Recovery）
当账号满足以下全部 4 项条件时，自动进入**复活探活流程**：
- 停留在尾部隔离区（$P_{\text{curr}} \ge \text{demoted\_priority\_threshold} = 500$）已满 $T_{\text{cool}} = 30\text{m}$；
- 当前运行态干净（`status == "active"`，`schedulable == true`，无限流/过载/暂不可调锁）；
- 近 $T_{\text{auth\_lock}} = 2\text{h}$ 内无 `auth`（401/403）鉴权错误；
- 近 `15m` 流量 $n_{15\text{m}} = 0$（确认已被调度器实质“饿死”）。

**双阶段低成本复活机制**：
1. **自然溢出探活**：若当前 $S_{\text{dyn}}$ 因历史陈旧窗口仍偏低，将其向中性探针分回归，逐步把建议优先级回调至探针带 **`probe_priority = 180`**（位于头部 `[1..20]` 之后、降级与故障池 `[500..1000]` 之前），借助高峰期自然溢出流量以**零测速成本**验证恢复情况；若接入探活流量后表现健康则自动爬升回头部，若再次报错则在下一周期瞬间打回尾部。
2. **低峰按需单次探活提示**：若回调至 `P_probe = 180` 满 `30m` 后依然 0 流量（如凌晨低谷），置 `needs_low_cost_probe = true`（UI 标记 `待复检`），受**单账号冷却 `6h` + 全局每小时探活预算上限**硬约束，绝不产生失控 API 费用。

#### 3) 执行模式安全护栏
- **默认模式：只读建议模式（`dry_run` / `advisory_only`）** — 插件只读数据库并输出 `recommended_priority`、`current_priority`、`priority_delta`、`priority_action`（`keep | promote | demote | probe_recover | pinned`），绝不写 Sub2API 主库。
- **可控应用模式**：支持站长手动一键应用或按双闸门自动通过 Sub2API 官方 Admin API（`PUT /api/v1/admin/accounts/{id}`）下发；同时支持账号级 `pinned_account_ids` 锁定（保护 VIP 独享号、包月固定线路不被自动改权）。

---

## 5. Module 3：日级账号质量评估与充值决策引擎

### 5.1 自然日口径、全维解耦承诺与核心聚合指标

- **实时调度严格解耦（`scoring_scope: "full_daily_baseline"`）**：`daily.go` 每日质量总结与充值决策引擎**完全独立于实时动态评分的 `scoring.dimensions` 维度开关**。即便运维在实时调度中仅启用单一维度（如纯 `latency` 测速调度），每日总结仍恒定采用全 5 维基线（可靠性 + TTFT + 端到端延迟 + 抖动稳定 + 4 时段稳定）进行评估，并在 `DailyReport` 顶层显式返回 `scoring_scope: "full_daily_baseline"`，确保财务加仓/停充口径稳定可比。
- **时间口径**：自然日 `YYYY-MM-DD`，默认时区 `Asia/Shanghai`（可配置任意 IANA 时区如 `UTC`），查询区间 `[00:00:00, 24:00:00)`；查询「当日进行中」数据时自动截断至 `[00:00:00, now)` 并标记 `is_partial_day = true`。
- **强制真实上游口径**：日级评估**恒定启用 `include_recovered_failovers = true`**，严禁因切流掩盖导致高故障渠道拿到虚高日分！
- **单账号日级汇总指标**：
  - **吞吐与可用性**：`total_requests`、`success_count`、`error_count`、`client_visible_error_count`、`recovered_failover_count`、`availability_pct`（成功率）、`error_rate_pct`（总错率）、`hard_error_rate_pct`（`auth+timeout+5xx` 占比）、`failover_bleed_rate_pct`（`recovered_failover_count / total_requests * 100`）、6 桶错误明细。
  - **在线延迟**：`ttft_avg_ms`、`ttft_p50_ms`、`ttft_p95_ms`、`duration_p50_ms`、`duration_p95_ms`。
  - **只读缓存效率指标（不影响 `S_day` 与 C0–C5 充值决策树）**：在全池汇总（`pool_summary`）、4 时段汇总（`period_summary` / `periods`）、24 小时桶（`hourly`）及单账号日汇总（`totals`）中透传只读 `cache_hit_rate_pct`、`cache_eligible_hit_rate_pct` 与 Token 聚合量（`cache_input_tokens`、`cache_creation_tokens`、`cache_read_tokens`、`cache_total_input_tokens`、`cache_eligible_requests`、`cache_eligible_input_tokens`）。
  - **日级定时测速（`LatencyMS`）**：`test_total_count`、`test_pass_count`、`test_fail_count`、`test_pass_rate_pct`、`latency_ms_avg`、`latency_ms_p95`。
  - **日级 `LatencyMS` 覆盖权重**：以覆盖率 $f_{\text{cov}} = \min(1.0,\, \text{test\_total\_count} / 4.0)$ 替代实时新鲜度衰减，无测速时 $w_{\text{lat}}^{\text{eff}} = 0$，剩余权重无缝重分配给在线 `duration_ms` / `TTFT` / 可靠性，**全天零测速照常公正评估**。

---

### 5.2 24 小时分桶与 4 时段稳定性建模（捉出「凌晨好、晚高峰崩」）

1. **24 小时健康通过率 $R_{\text{hour}}$**：
   将自然日切分为 24 个 1 小时桶 $h \in \{0, \dots, 23\}$。对每个有效活跃小时（$n_h \ge 3$）用无 EMA 的单窗公式计算小时分 $S_h \in [0, 100]$：
   $$R_{\text{hour}} = \frac{\big|\{h : n_h \ge 3 \land S_h \ge 75\}\big|}{\max\big(\big|\{h : n_h \ge 3\}\big|,\, 1\big)}$$
2. **4 个运营时段聚合**：
   - `night`（凌晨 `00:00–06:00`）
   - `morning`（上午 `06:00–12:00`）
   - `afternoon_peak`（下午高峰 `12:00–18:00`）
   - `evening_peak`（晚间高峰 `18:00–24:00`）
   对样本数 $n_q \ge 5$ 的有效时段计算时段质量分 $S_q$、请求占比 `share_q` 与硬错误率 `hard_err_q`。
3. **高峰跌落 $\Delta_{\text{peak}}$ 与跨时段稳定分 $S_{\text{tod}}$**：
   - 令 $S_{\text{offpeak}}$ 为 `night` / `morning` 有效时段的请求加权均分，$S_{\text{peak}} = \min(S_{\text{afternoon\_peak}},\, S_{\text{evening\_peak}})$（在有样本的高峰时段中取最差者）。
   - **高峰跌落**：$\Delta_{\text{peak}} = \max(0,\, S_{\text{offpeak}} - S_{\text{peak}})$（若无非高峰样本则为 `0`）。
   - **高峰劣化标志**：`peak_hour_degradation = true` 当且仅当 $\Delta_{\text{peak}} \ge 15$ **或** 任一有效高峰时段 $S_q < 65$。
   - **跨时段变异系数**：$\text{CV}_{\text{period}} = \sigma(\{S_q\}) / \max(\mu(\{S_q\}),\, 1)$（仅 1 个有效时段时为 `0`）。
   - **时段稳定子分**：
     $$S_{\text{tod}} = \text{clamp}\!\Big(100 \cdot R_{\text{hour}} - 0.60 \cdot \Delta_{\text{peak}} - 50 \cdot \text{CV}_{\text{period}},\; 0,\; 100\Big)$$
   > **数值检验**：全天稳健渠道（$R_{\text{hour}}=0.96, \Delta_{\text{peak}}=3, \text{CV}=0.014$）→ $S_{\text{tod}} = \mathbf{93.5}$；凌晨 95 分但晚高峰崩到 52 分（$R_{\text{hour}}=0.58, \Delta_{\text{peak}}=42, \text{CV}=0.233$）→ $S_{\text{tod}} = \mathbf{21.2}$，无所遁形！

---

### 5.3 日级综合得分 $S_{\text{day}}$ 与双维度排名

- **5 维权重**：日可靠性 `0.40` + 日 TTFT `0.20` + 日端到端延迟(`LatencyMS`+`duration_ms`) `0.15` + 日抖动稳定 `0.10` + 4 时段稳定 $S_{\text{tod}}$ `0.15`（缺失维度按同套规则平滑重归一化）。
- **日级严重封顶护栏**：
  - `auth_error_count >= 2` $\implies S_{\text{day}} \le 35$；
  - 持续 `status == "error"`（处于 `error` 态满 `2h` 或当日错后零恢复） $\implies S_{\text{day}} \le 25$；
  - `test_total_count >= 2` 且 `test_pass_rate_pct < 50%` 且 `success_count < 20` $\implies S_{\text{day}} \le 45$。
- **双维度排名**（仅在参与评估的账号中排序）：
  - `rank_overall`：全号池综合排名
  - `rank_in_platform` & `platform_percentile`：同平台（如 Anthropic 内部、OpenAI 内部）排名与百分位，消除跨平台模型速度差异干扰。

---

### 5.4 样本置信度、吞吐贡献与「4 档 + 1 独立中性态」充值决策树

#### 1) 样本置信度 `confidence` 与吞吐分层 `volume_tier`

| `confidence` | 判定条件 | 业务解读 |
| :--- | :--- | :--- |
| **`high`** | `ops_monitoring_enabled == true` 且 `total_requests >= min_strong_topup_requests`（默认 **80**）且覆盖 $\ge 1$ 个高峰时段（该高峰有效请求 $\ge 15$） | 经过高峰实战检验，可放心作为加仓依据 |
| **`medium`** | `ops_monitoring_enabled == true` 且 `total_requests >= 30`（未达 `high` 条件） | 具备常规维持评估效力，加仓需谨慎 |
| **`low`** | `10 <= total_requests < 30`，或 `ops_monitoring_enabled == false`（且 `total_requests >= 10`） | 仅作观察参考，禁止触发 `strong_topup` |
| **`insufficient_data`** | `total_requests < 10` 且 `test_total_count < 2` | 数据严重不足（独立中性态，防误杀备用号） |

吞吐贡献标签 `volume_tier`（辅助老板区分主力加仓与试探加仓）：`core_high_volume`（$\ge 1000$）/ `regular`（$80 \sim 999$）/ `pilot`（$10 \sim 79$）/ `minimal`（$< 10$）。

#### 2) 确定性决策树（严格按 1 → 6 顺序判定）

```mermaid
flowchart TD
    Start["输入: 单账号日级聚合 + 4时段分布 + 实时状态"]
    Start --> C0{"account_runtime_status == 'disabled'?"}
    C0 -- "是" --> Disabled["excluded_disabled (已停用不参评)"]
    C0 -- "否" --> C1{"命中建议停充红线?\n1. 持续 status=error (>=2h 或当日零恢复)\n2. auth_error >= 3 OR (auth_error>=1 && availability<90%)\n3. 晚高峰(占比>=20%或>=15次) S_evening < 45 且硬错率 >= 15%\n4. confidence!='insufficient_data' 且 (S_day < 50 OR 总错率 >= 15% OR 可用率 < 85%)\n5. test_total >= 2 且通过率 < 50% 且在线成功 < 20"}
    C1 -- "是" --> Stop["stop_topup (红 · 建议停充)"]
    C1 -- "否" --> C2{"confidence == 'insufficient_data'?"}
    C2 -- "是" --> Insuff["insufficient_data (灰 · 样本不足暂不评估)"]
    C2 -- "否" --> C3{"命中强烈推荐加仓?\n1. confidence == 'high'\n2. S_day >= 85\n3. hard_error_rate <= 1.5% 且 total_error_rate <= 3.0%\n4. auth_error == 0\n5. ttft_p95 <= 2500ms (或纯非流式)\n6. !peak_hour_degradation 且 S_tod >= 80"}
    C3 -- "是" --> Strong["strong_topup (绿 · 强烈推荐加仓)"]
    C3 -- "否" --> C4{"命中正常维持?\n1. confidence in ('high','medium')\n2. S_day >= 70 且 total_error_rate <= 6.0%\n3. auth_error == 0 且 S_tod >= 65\n4. 无晚高峰崩盘一票降档 (晚高峰 S_evening >= 60)"}
    C4 -- "是" --> Maintain["maintain (青 · 正常维持)"]
    C4 -- "否" --> Observe["reduce_observe (黄 · 降额观察)"]
```

#### 3) 主要异常归因与可读决策理由（`reasons[]` & `attribution`）
每条日评估记录除输出结构化 `recharge_tier` / `recharge_label` / `confidence` / `volume_tier` 外，自动生成中文可读归因列表，强制包含：
- **切流隐性失血披露**：当 `failover_bleed_rate_pct >= 3.0%` 时，显式输出如 `真实上游错误率 18.4%，其中 15.2% 被 Failover 切流掩盖`；
- **高峰劣化归因**：输出最差时段名称与跌落幅度，如 `晚间高峰 (18-24) 得分 52，较非高峰暴跌 42 分（一票降档）`；
- **首要错误类型**：输出 Top-2 非零错误桶（如 `主要故障：timeout(14次)、5xx(9次)`）；
- **测速异常**：输出 `定时测速通过率 33% (1/3)`；
- **低缓存命中率两档只读归因（Informational Only，严格解耦，不改写 `DailyScore` 与 C0–C5 充值档位）**：当账号满足 `cache_eligible_requests >= 10` 且 `cache_eligible_input_tokens >= 50000` 时，按协议资格命中率 `cache_eligible_hit_rate_pct`（缺失时回退 `cache_hit_rate_pct`）输出固定两档只读提示：
  - `< 50.0%`：`当日可缓存长上下文请求命中率严重偏低（X.X% < 50%），疑似上游未透传 Prompt Cache 或异常破缓存`；
  - `[50.0%, 75.0%)`：`当日可缓存长上下文请求命中率偏低观察（X.X% < 75%），建议排查粘性会话与前缀稳定性`。

#### 4) 日级决策典型案例验证

| 账号画像 | 日请求数 | 总错率 / 硬错率 / 切流占比 | 4 时段得分 (`夜/早/午/晚`) | $S_{\text{tod}}$ | $S_{\text{day}}$ | 置信度 | 最终充值建议 | 核心归因 |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :--- | :--- |
| **A. 全天主力明星号** | 2,450 | 1.4% / 0.4% / 1.1% | 94 / 94 / 92 / 91 | 93.5 | **92.8** | `high` | **`strong_topup`（强烈推荐加仓）** | 高吞吐主力，全天及晚高峰极稳，TTFT P95 1.18s |
| **B. 凌晨好、晚高峰崩** | 420 | 5.8% / 3.2% / 4.5% | 95 / 93 / 68 / 52 | 21.2 | **71.4** | `high` | **`reduce_observe`（降额观察）** | 晚高峰(18-24)得分52触发一票降档，较非高峰跌落42分 |
| **C. 切流掩盖隐性病号** | 680 | 18.4% / 11.0% / 15.2% | 62 / 58 / 48 / 41 | 38.0 | **43.5** | `high` | **`stop_topup`（建议停充）** | 真实上游错误率18.4%（15.2%被切流掩盖），晚高峰崩盘 |
| **D. 周末静默备用号** | 4 | 0.0% / 0.0% / 0.0% | 仅凌晨4次 | — | `null` | `insufficient_data` | **`insufficient_data`（样本不足暂不评估）** | 当日仅4次请求且无定时测速，保持中性防误杀 |

---

## 6. 可调参数配置模型、三套运维预设与工程实现红线

### 6.1 增量配置 Schema（向后兼容 `AccountQualityConfig`）

在现有 [types.go](../plugin-host/internal/telemetry/types.go) 的 `AccountQualityConfig` 下扩展 `scoring` 配置块（未配置时自动填充默认值，三态 `*bool` `dimensions` 缺省即全开启，100% 向后兼容旧配置文件）：

```json
{
  "scoring": {
    "enabled": true,
    "preset": "balanced",
    "dimensions": {
      "reliability": true,
      "ttft": true,
      "latency": true,
      "stability": true,
      "cache_rate": false,
      "allow_duration_fallback": true,
      "missing_active_data_policy": "hold_priority"
    },
    "weights": { "reliability": 0.45, "ttft": 0.25, "latency": 0.15, "stability": 0.15, "cache_rate": 0.15 },
    "cache_rate": {
      "good_pct": 90.0,
      "warn_pct": 80.0,
      "min_input_tokens": 16384,
      "min_requests": 8
    },
    "windows": {
      "short_minutes": 15, "medium_minutes": 60, "long_minutes": 360,
      "short_weight": 0.50, "medium_weight": 0.30, "long_weight": 0.20, "window_damp_k": 2.0
    },
    "reliability": {
      "prior_score": 72.0, "bayes_k": 8.0, "probe_bayes_k": 0.25,
      "weight_auth": 3.0, "weight_timeout": 2.0, "weight_5xx": 1.5,
      "weight_429": 0.75, "weight_4xx": 0.50, "weight_other": 1.0,
      "recovered_failover_factor": 0.70
    },
    "latency": {
      "good_ms": 2500, "warn_ms": 8000,
      "half_life_hours": 6.0, "max_age_hours": 48.0,
      "fail_recent_hours": 2.0, "fail_cap_non_auth": 55.0, "fail_cap_auth": 15.0,
      "online_recovery_successes": 2,
      "duration_good_ms": 8000, "duration_warn_ms": 25000
    },
    "ema": { "alpha_down": 0.55, "alpha_up": 0.25, "reset_gap_minutes": 30 },
    "curve": {
      "type": "head_cluster_tail_spread",
      "priority_min": 1,
      "priority_max": 1000,
      "head_score_threshold": 80.0,
      "head_priority_ceil": 20,
      "head_exponent": 1.6,
      "tail_steepness": 2.4,
      "head_bucket_mode": "tiered",
      "head_tier_hysteresis": 1.5,
      "head_tiers": [
        { "min_score": 92.0, "priority": 1 },
        { "min_score": 85.0, "priority": 6 },
        { "min_score": 80.0, "priority": 15 }
      ]
    },
    "hysteresis": {
      "min_score_delta": 3.0,
      "min_priority_delta": 5,
      "cooldown_seconds": 300,
      "max_step_up": 150,
      "emergency_drop_delta": 20.0,
      "emergency_bypass": true
    },
    "anti_starvation": {
      "enabled": true,
      "demoted_priority_threshold": 500,
      "cooldown_minutes": 30,
      "probe_priority": 180,
      "probe_budget_per_hour": 4,
      "auth_lock_minutes": 120,
      "probe_cooldown_hours": 6
    },
    "scheduling": {
      "mode": "dry_run",
      "interval_seconds": 60,
      "max_changes_per_run": 50,
      "only_schedulable": true,
      "pinned_account_ids": []
    },
    "daily": {
      "default_timezone": "Asia/Shanghai",
      "retention_days": 90,
      "today_cache_ttl_seconds": 300,
      "min_requests_for_decision": 20,
      "strong_topup_min_requests": 80,
      "peak_min_requests": 15
    }
  }
}
```

### 6.2 三套一键运维预设（`1 ~ 1000` 区间，UI 设置页直接选用）

| 参数 | 均衡推荐 `balanced`（默认） | 激进隔离 `aggressive` | 保守平滑 `conservative` |
| :--- | :---: | :---: | :---: |
| EMA 下降/上升 $\alpha_{\text{down}} / \alpha_{\text{up}}$ | `0.55 / 0.25` | `0.70 / 0.20` | `0.40 / 0.30` |
| 贝叶斯收缩常数 $k$ / 纯探针 $k_{\text{probe}}$ | `8 / 0.25` | `5 / 0.25` | `12 / 0.25` |
| 优先级区间 $[P_{\min}, P_{\max}]$ | `[1, 1000]` | `[1, 1000]` | `[1, 1000]` |
| 头部切分点 $S_{\text{head}}$ / 头部上界 $P_{\text{head}}$ | `80 / 20` | `82 / 15` | `76 / 25` |
| 头部平顶分档 `head_tiers` | `[≥92→1, ≥85→6, ≥80→15]` | `[≥92→1, ≥86→5, ≥82→12]` | `[≥90→1, ≥83→8, ≥76→20]` |
| 尾部陡峭指数 $\gamma$ | `2.4` | `2.8` | `2.0` |
| 死区 $\delta_P$ / 保持冷却 $T_{\text{hold}}$ / 升权步长上限 | `5 / 5m / 150` | `3 / 3m / 120` | `10 / 10m / 100` |
| 防饥饿尾部阈值 / 探针带优先级 | `500 / 180` | `450 / 150` | `600 / 220` |
| 连续映射参考（$S=75 / 70 / 60 / 50$） | `161 / 289 / 509 / 683` | `233 / 368 / 589 / 753` | `50 / 173 / 392 / 578` |
| 适用场景 | 大多数中转站日常运营 | 高 SLA 商业站、零容忍慢号 | 轻量小号池、防切流波动 |

### 6.3 数值稳定性与工程验收不变量（供后端与 QA 单测强制覆盖）

1. **严格边界校验**：所有配置校验必须满足 $1 \le P_{\min} < P_{\text{head}} < P_{\max} \le 1000$、$0 < S_{\text{head}} < 100$、$p_{\text{head}} \in [0.5, 4.0]$、$\gamma \in [1.0, 5.0]$、$\alpha_{\text{down}}, \alpha_{\text{up}} \in (0, 1]$、$g < w$、`scoring.cache_rate` 满足 $0 < \text{warn\_pct} < \text{good\_pct} < 100$ 且 $\text{min\_input\_tokens} \ge 0, \text{min\_requests} \ge 1$、`scoring.dimensions` 至少启用 1 个核心维度且启用权重之和 $\ge 0.01$；拒绝 `NaN` / `Inf`。
2. **零除保护与数值闭集**：所有分母均带显式正下界（`max(n, 1)`、`max(p50, 100)`、`max(w-g, 1000)`）；所有子分与合成得分强制 `clamp(v, 0, 100)`；最终优先级强制 `clamp(round(P), P_min, P_max)`。
3. **关键单调性与安全不变量（必测 Unit Tests）**：
   - `TestSparseLatencyZeroPenalty`：缺失或 `>48h` 陈旧 `LatencyMS` 时，健康账号得分与有健康测速时偏差 `< 1.0` 分，绝不降级。
   - `TestStaleGoodLatencyDoesNotMaskOnlineDegradation`：`12h` 前 `800ms` 好测速 + 在线 `18%` 错率 → 动态分必 `< 50`。
   - `TestFreshProbeFailureTwoLevelCapAndOnlineRecovery`：Auth 测速失败封顶 `≤15`；非 Auth 测速失败封顶 `≤55`；测速后在线成功 `≥2` 次立即解除封顶。
   - `TestNonlinearPriorityMonotonicityAndHeadClustering`（`1 ~ 1000`）：$S \in [80, 100]$ 严格落入 `[1, 20]`（`100→1, 90→6(连续7), 80→15(连续20)`）；$S=70 \to 289, S=50 \to 683, S=30 \to 907, S=0 \to 1000$；全区间严格单调非增（$S_1 > S_2 \implies P(S_1) \le P(S_2)$）；5 档分布区间为 `1-20`、`21-200`、`201-500`、`501-800`、`801-1000`。
   - `TestDimensionFreeCombinationAndRestrictedRedistribution`：任意非空 5 维子集均正确重归一化；关闭维度权重严格为 `0`，`unusedLatW` 绝不泄漏给 `cache_rate` 或关闭维度；`allow_duration_fallback=false` 时禁用 `duration_ms` 兜底；全关闭或启用权重和 `< 0.01` 时配置校验报错。
   - `TestCacheRateKernelEligibilityAndOptInBackwardCompat`：`engCacheRateScore` 严格满足 `100%→100, 60%→85, 20%→45, 0%→0` 单调递增；短 Prompt（$T_i < 1024$ 且无缓存读写）不入资格分母、低量（`< min_requests` 或 `< min_input_tokens`）不扣分；`cache_rate=false`（默认）时旧 4 维配置的分值、优先级与 `ScoringProfileHash` 保持 100% 一致；启用 `cache_rate=true` 时 `ScoringProfileHash` 纳入 `w_cache` 与阈值、`pureProbeMode` 需 `!dims.CacheRate`、`nOnline` 纳入 `nEffCache`。
   - `TestPureProbeConfidenceAndHoldPriorityPolicy`：纯 `latency` 探针模式启用 `probe_bayes_k=0.25` 置信度；无有效数据时默认 `missing_active_data_policy="hold_priority"` 保持原优先级不变；命中物理安全硬护栏（`status=error` / `401-403` / 实时限流过载）时无视维度开关与 `hold_priority` 强制降权。
   - `TestProfileHashChangeResetsEMAWithoutEmergencyFalseTrigger`：切换 `scoring.dimensions`（含启停 `cache_rate` 或调整缓存率阈值）导致 `scoring_profile_hash` 变化时自动重置 EMA（`ema_reset_reason="profile_changed"`，`score_drop_from_prev=0`），不误触 `emergency_bypass`。
   - `TestAntiFlapAndEmergencyBypass`：死区（`min_priority_delta=5`）与冷却期内常规变更被抑制；同口径下遇到 `auth` 错误或单步跌分 $\ge 20$ 时立即穿透冷却降权；升权单步限幅 `max_step_up=150`。
   - `TestAntiStarvationBoundedRecovery`：尾部（$P \ge 500$）满 `30m` 且无锁账号逐步回调至 `P_probe=180`；存在 `auth` 错未满 `2h` 或实时限流锁时禁止复活。
   - `TestDailyDecoupledBaselineAndPeakVeto`：`daily.go` 恒定返回 `scoring_scope: "full_daily_baseline"` 且 C0–C5 充值决策树不受实时 `scoring.dimensions`（含 `cache_rate`）影响；晚高峰得分 `< 60` 一票否决 `maintain`；日请求 `< 10` 且无测速落入独立 `insufficient_data` 态；大流量低缓存（`eligible >= 10 && input >= 50k && rate < 20%`）仅附加提示性归因。
