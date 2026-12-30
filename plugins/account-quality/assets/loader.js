(function () {
  'use strict';

  var PLUGIN_ID = 'account-quality';
  var PLUGIN_VERSION = '1.8.1';
  var API_BASE = '/api/plugins/' + PLUGIN_ID;
  var SETTINGS_HASH = '#plugin-account-quality';
  var DIAGNOSTICS_MIN_INTERVAL_MS = 15000;
  var disabledExitHandled = false;
  var disabledNoticeTimer = null;
  var disabledNoticeFadeTimer = null;

  function clearPluginDisabledNotice() {
    if (disabledNoticeTimer) {
      window.clearTimeout(disabledNoticeTimer);
      disabledNoticeTimer = null;
    }
    if (disabledNoticeFadeTimer) {
      window.clearTimeout(disabledNoticeFadeTimer);
      disabledNoticeFadeTimer = null;
    }
    if (typeof document !== 'undefined' && document.querySelector) {
      var existing = document.querySelector('#s2p-aq-disabled-notice');
      if (existing) existing.remove();
    }
  }

  function showPluginDisabledNotice(source) {
    clearPluginDisabledNotice();
    if (typeof document === 'undefined' || !document.body) return;
    var isDark = HOST_DOM.isDarkMode();
    var bgColor = isDark ? '#1e293b' : '#0f172a';
    var borderColor = isDark ? '#475569' : '#334155';
    var shadowVal = isDark ? '0 12px 32px rgba(0, 0, 0, 0.55)' : '0 12px 32px rgba(15, 23, 42, 0.24)';
    var msgText = source === 'manual'
      ? '账号质量插件已停用，页面组件已安全卸载'
      : '账号质量插件已被停用，当前面板已安全卸载';

    var notice = document.createElement('div');
    notice.id = 's2p-aq-disabled-notice';
    notice.setAttribute('data-s2p-plugin-notice', PLUGIN_ID);
    notice.setAttribute('role', 'status');
    notice.setAttribute('aria-live', 'polite');
    notice.style.position = 'fixed';
    notice.style.top = '16px';
    notice.style.left = '50%';
    notice.style.transform = 'translateX(-50%)';
    notice.style.zIndex = '10020';
    notice.style.display = 'flex';
    notice.style.alignItems = 'center';
    notice.style.gap = '10px';
    notice.style.maxWidth = 'calc(100vw - 24px)';
    notice.style.padding = '10px 14px';
    notice.style.borderRadius = '10px';
    notice.style.backgroundColor = bgColor;
    notice.style.color = '#f8fafc';
    notice.style.border = '1px solid ' + borderColor;
    notice.style.boxShadow = shadowVal;
    notice.style.fontFamily = 'system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "PingFang SC", sans-serif';
    notice.style.fontSize = '12.5px';
    notice.style.fontWeight = '500';
    notice.style.lineHeight = '1.45';
    notice.style.boxSizing = 'border-box';
    notice.style.transition = 'opacity 0.2s ease';
    notice.style.opacity = '1';

    var iconEl = document.createElement('span');
    iconEl.setAttribute('aria-hidden', 'true');
    iconEl.style.color = '#fbbf24';
    iconEl.style.fontSize = '14px';
    iconEl.style.lineHeight = '1';
    iconEl.style.flexShrink = '0';
    iconEl.textContent = '⚠';

    var textEl = document.createElement('span');
    textEl.style.color = '#f8fafc';
    textEl.textContent = msgText;

    var closeBtn = document.createElement('button');
    closeBtn.type = 'button';
    closeBtn.setAttribute('data-s2p-disabled-notice-close', '1');
    closeBtn.setAttribute('aria-label', '关闭提示');
    closeBtn.textContent = '×';
    closeBtn.style.width = '24px';
    closeBtn.style.height = '24px';
    closeBtn.style.padding = '0';
    closeBtn.style.borderRadius = '6px';
    closeBtn.style.border = '1px solid transparent';
    closeBtn.style.backgroundColor = 'transparent';
    closeBtn.style.color = '#cbd5e1';
    closeBtn.style.fontSize = '16px';
    closeBtn.style.lineHeight = '1';
    closeBtn.style.cursor = 'pointer';
    closeBtn.style.display = 'inline-flex';
    closeBtn.style.alignItems = 'center';
    closeBtn.style.justifyContent = 'center';
    closeBtn.style.flexShrink = '0';
    closeBtn.addEventListener('click', function () {
      clearPluginDisabledNotice();
    });
    closeBtn.addEventListener('focus', function () {
      closeBtn.style.outline = '2px solid #2dd4bf';
      closeBtn.style.outlineOffset = '1px';
      closeBtn.style.color = '#ffffff';
    });
    closeBtn.addEventListener('blur', function () {
      closeBtn.style.outline = 'none';
      closeBtn.style.color = '#cbd5e1';
    });
    closeBtn.addEventListener('mouseenter', function () {
      closeBtn.style.color = '#ffffff';
    });
    closeBtn.addEventListener('mouseleave', function () {
      closeBtn.style.color = '#cbd5e1';
    });

    notice.appendChild(iconEl);
    notice.appendChild(textEl);
    notice.appendChild(closeBtn);
    document.body.appendChild(notice);

    disabledNoticeTimer = window.setTimeout(function () {
      disabledNoticeTimer = null;
      if (notice && notice.style) {
        notice.style.opacity = '0';
      }
      disabledNoticeFadeTimer = window.setTimeout(function () {
        disabledNoticeFadeTimer = null;
        if (notice && notice.parentElement) {
          notice.remove();
        }
      }, 200);
      if (disabledNoticeFadeTimer && typeof disabledNoticeFadeTimer.unref === 'function') {
        disabledNoticeFadeTimer.unref();
      }
    }, 8000);
    if (disabledNoticeTimer && typeof disabledNoticeTimer.unref === 'function') {
      disabledNoticeTimer.unref();
    }
  }

  /* ========================================================================
     0. Sub2API v0.2.25 Host DOM & Auth Adapter (Single Coupling Surface)
     All upstream Vue DOM selectors, attribute contracts, classes, routes,
     theme hooks, proxy asset markers, and auth storage keys live here so
     upstream Sub2API upgrades have one documented blast-radius boundary.
     ======================================================================== */
  var HOST_DOM = {
    version: '0.2.25',
    routes: {
      accounts: '/admin/accounts',
      settings: '/admin/settings'
    },
    auth: {
      tokenStorageKey: 'auth_token'
    },
    theme: {
      darkClass: 'dark',
      darkSelector: 'html.dark'
    },
    selectors: {
      excludeHostAncestor: '[role="dialog"], [data-s2p-plugin]',
      tableScrollContainer: '.table-scroll-container',
      tableWrapper: '.table-wrapper',
      table: 'table',
      theadRow: 'thead tr',
      tbody: 'tbody',
      dataRow: 'tr[data-row-id]',
      virtualSpacerRow: 'tr[aria-hidden="true"]',
      colspanCell: 'td[colspan]',
      busyAncestor: '[aria-busy="true"]',
      skeletonPulse: '.animate-pulse',
      rowNameCandidates: 'a, span.font-medium',
      mobileIdField: '[data-field="id"]',
      mobileNameField: '[data-field="name"]',
      settingsTabs: '.settings-tabs',
      settingsTab: '.settings-tab',
      settingsForm: 'form'
    },
    attrs: {
      rowId: 'data-row-id',
      virtualSpacer: 'aria-hidden',
      virtualSpacerValue: 'true'
    },
    classes: {
      stickyHeaderCell: 'sticky-header-cell',
      mobileActionsDivider: 'border-t',
      settingsTabsShell: 'settings-tabs-shell',
      settingsTab: 'settings-tab',
      settingsTabIcon: 'settings-tab-icon',
      settingsTabLabel: 'settings-tab-label',
      settingsPanelStack: 'space-y-6'
    },
    navLinkSelector: function (path) {
      return 'a[href="' + path + '"]';
    },
    rowByIdSelector: function (accountId) {
      return 'tr[' + HOST_DOM.attrs.rowId + '="' + accountId + '"]';
    },
    isVirtualSpacerRow: function (tr) {
      return !!(tr && tr.getAttribute(HOST_DOM.attrs.virtualSpacer) === HOST_DOM.attrs.virtualSpacerValue);
    },
    getRowId: function (tr) {
      return tr ? tr.getAttribute(HOST_DOM.attrs.rowId) : null;
    },
    stylesheetSelector: function (pluginId) {
      return 'link[rel="stylesheet"][href*="' + pluginId + '/assets/loader.css"]';
    },
    proxyCssSelector: function (pluginId) {
      return 'link[data-s2p-plugin-css="' + pluginId + '"]';
    },
    isDarkMode: function () {
      var el = document && document.documentElement;
      return !!(el && el.classList && el.classList.contains(HOST_DOM.theme.darkClass));
    }
  };

  var MOUNT_ROUTES = [HOST_DOM.routes.accounts, HOST_DOM.routes.settings];
  var pendingAutoOpenSettingsTab = false;
  var pendingFinSettings = false;
  var pendingScrollToAlertCard = false;
  var pendingAutoOpenAlertsTab = false;
  var navigateHashTimer = null;
  var navigationEpoch = 0;

  function clearPendingNavigation() {
    navigationEpoch += 1;
    pendingAutoOpenSettingsTab = false;
    pendingFinSettings = false;
    pendingScrollToAlertCard = false;
    pendingAutoOpenAlertsTab = false;
    if (navigateHashTimer) {
      window.clearTimeout(navigateHashTimer);
      navigateHashTimer = null;
    }
  }

  var ALERT_MAX_UI_CHANNELS = 5;
  var ALERT_COOLDOWN_PRESETS = [5, 15, 30, 60];
  var ALERT_CHANNEL_TYPES = ['feishu', 'dingtalk', 'telegram', 'webhook'];
  var ALERT_CHANNEL_META = {
    feishu: { label: '飞书', fullLabel: '飞书机器人', cls: 's2p-aq-alert-ch-feishu' },
    dingtalk: { label: '钉钉', fullLabel: '钉钉机器人', cls: 's2p-aq-alert-ch-dingtalk' },
    telegram: { label: 'Telegram', fullLabel: 'Telegram', cls: 's2p-aq-alert-ch-telegram' },
    webhook: { label: 'Webhook', fullLabel: '通用 Webhook', cls: 's2p-aq-alert-ch-webhook' }
  };
  var ALERT_RULE_DEFS = [
    { key: 'account_auth_dead', badge: 'P0', badgeCls: 's2p-aq-alert-sev-p0', label: '账号鉴权彻底失效', desc: '连续 401/403 凭证失效或进入鉴权死锁，无法继续承接流量' },
    { key: 'account_balance_exhausted', badge: 'P0', badgeCls: 's2p-aq-alert-sev-p0', label: '账号余额 / 额度耗尽', desc: '上游返回余额或配额不足错误，需及时充值或切换主力账号' },
    { key: 'ttft_circuit_break', badge: 'P0', badgeCls: 's2p-aq-alert-sev-p0', label: 'TTFT 慢响应自动熔断', desc: '首字延迟持续超阈触发 V2 熔断隔离，避免拖慢用户响应' },
    { key: 'group_capacity_risk', badge: 'P0', badgeCls: 's2p-aq-alert-sev-p0', label: '分组可用容量告急', desc: '调度分组内健康可用账号占比跌破安全阈值，存在雪崩风险' },
    { key: 'burst_hard_error', badge: 'P1', badgeCls: 's2p-aq-alert-sev-p1', label: '短窗硬错误突发', desc: '短时间窗口内 5xx 或上游超时错误率异常飙升' },
    { key: 'auto_apply_failure', badge: 'P1', badgeCls: 's2p-aq-alert-sev-p1', label: '后台自动回填失败', desc: 'auto 模式下同步优先级或调度开关至 Sub2API 失败' },
    { key: 'recovery_notify', badge: '恢复', badgeCls: 's2p-aq-alert-sev-resolved', label: '故障恢复通知', desc: '此前触发告警的账号或分组恢复健康后推送恢复确认消息', isPolicyFlag: true }
  ];
  var ALERT_EVENT_LABELS = {
    account_auth_dead: '账号鉴权彻底失效',
    account_balance_exhausted: '账号余额 / 额度耗尽',
    ttft_circuit_break: 'TTFT 慢响应自动熔断',
    group_capacity_risk: '分组可用容量告急',
    burst_hard_error: '短窗硬错误突发',
    auto_apply_failure: '后台自动回填失败',
    test_alert: '通道连通性测试'
  };
  var ALERT_SUPPRESS_META = {
    suppressed_cooldown: { label: '已抑制 · 冷却', desc: '同类告警处于冷却保护窗内，已跳过重复发送。' },
    suppressed_rate_limit: { label: '已抑制 · 限流', desc: '该通道已达每小时推送上限，事件已限流留痕。' },
    suppressed_silenced: { label: '已抑制 · 静默', desc: '处于手动维护静默窗口内，未对外推送。' },
    suppressed_queue_full: { label: '已抑制 · 队满', desc: '异步投递队列已满，为保护主服务已丢弃本次外发。' }
  };
  var DEFAULT_ALERT_POLICY = {
    schema_version: 1,
    enabled: false,
    cooldown_minutes: 30,
    max_alerts_per_hour: 30,
    send_recovery: true,
    batch_aggregate: true,
    silenced_until: null,
    rules: {
      account_auth_dead: { enabled: true, severity: 'critical' },
      account_balance_exhausted: { enabled: true, severity: 'critical' },
      ttft_circuit_break: { enabled: true, severity: 'critical' },
      group_capacity_risk: { enabled: true, severity: 'critical', min_available_accounts: 1, min_available_ratio: 0.30 },
      burst_hard_error: { enabled: true, severity: 'high', min_burst_errors: 3, min_burst_rate: 0.20 },
      auto_apply_failure: { enabled: true, severity: 'high' }
    }
  };
  var finBounds = {
    min_cost_usd: ['最低成本门槛', 0.01, 10000, 0.1, '低于此额不触发降档或倒挂'],
    deep_inversion_loss_usd: ['深度倒挂亏损额', 0.1, 100000, 0.5, '结合毛利率判定停充与 P0'],
    deep_inversion_margin_pct: ['深度倒挂毛利率', -100, 0, 1, '低于此线判定深度倒挂'],
    thin_margin_pct: ['低毛利封顶线', 0, 80, 0.5, '低于此线封顶「正常维持」'],
    high_roi_margin_pct: ['高 ROI 优先线', 1, 95, 0.5, '达标且高分标为「高 ROI 优先」'],
    interval_minutes: ['巡检周期', 5, 60, 1],
    window_minutes: ['滚动检测窗口', 15, 360, 1],
    pool_daily_budget_usd: ['全池日预算上限（可选）', 1, 10000000, 0.01],
    daily_budget_usd: ['分组日预算', 1, 10000000, 0.01]
  };
  var finRules = {
    finops_negative_margin: {
      label: '毛利倒挂 / 负毛利失血',
      desc: '识别滚动窗或当日持续亏损',
      defaults: { min_requests: 10, min_loss_usd: 2 },
      fields: { min_loss_usd: ['最小亏损门槛 $', 0.1, 100000] }
    },
    finops_cost_burn_spike: {
      label: '成本暴涨 / 预算超限',
      desc: '对比前 23 小时活跃均耗，预算达 100% 升为 P0',
      defaults: { min_active_hours: 4, min_spike_cost_usd: 5, spike_multiplier: 3, budget_warn_pct: 80 },
      fields: {
        spike_multiplier: ['暴涨倍率 ×', 1.5, 20],
        min_spike_cost_usd: ['1h 最小暴涨额 $', 0.5, 100000],
        budget_warn_pct: ['日预算预警 %', 50, 99]
      }
    },
    finops_cache_collapse: {
      label: '破缓存隐性烧钱',
      desc: '连续两轮命中率塌方后通知',
      defaults: {
        min_baseline_hit_pct: 40,
        collapse_hit_pct: 15,
        min_drop_pp: 25,
        min_eligible_reqs: 15,
        min_eligible_tokens: 50000
      },
      fields: {
        min_baseline_hit_pct: ['基线命中 ≥ %', 10, 95],
        collapse_hit_pct: ['塌方触发 ≤ %', 0, 80],
        min_drop_pp: ['最小跌幅 ≥ pp', 5, 90]
      }
    }
  };
  Object.keys(finRules).forEach(function (k) {
    ALERT_EVENT_LABELS[k] = finRules[k].label;
    DEFAULT_ALERT_POLICY.rules[k] = Object.assign({ enabled: true, severity: 'high' }, finRules[k].defaults);
  });
  function cloneFinConfig(raw) {
    var f = raw || {};
    return {
      guardrail: Object.assign(
        { min_cost_usd: 1, deep_inversion_loss_usd: 5, deep_inversion_margin_pct: -10, thin_margin_pct: 5, high_roi_margin_pct: 15 },
        f.guardrail
      ),
      watchdog: Object.assign({ enabled: true, interval_minutes: 5, window_minutes: 60, pool_daily_budget_usd: null }, f.watchdog, {
        group_overrides: JSON.parse(JSON.stringify((f.watchdog && f.watchdog.group_overrides) || {}))
      })
    };
  }
  function finRangeError(v, b) {
    return typeof v !== 'number' || !isFinite(v) || v < b[1] || v > b[2] ? b[0] + '须为 ' + b[1] + ' 至 ' + b[2] : '';
  }
  function finConfigError(f) {
    if (!f) return '';
    var g = f.guardrail,
      w = f.watchdog,
      m = w.group_overrides,
      err = '';
    function validate(r) {
      Object.keys(g).forEach(function (k) {
        if (finBounds[k]) err = err || finRangeError(r[k], finBounds[k]);
      });
      if (r.high_roi_margin_pct <= r.thin_margin_pct)
        err = err || '高 ROI 优先线（' + r.high_roi_margin_pct + '%）必须严格大于低毛利封顶线（' + r.thin_margin_pct + '%）';
    }
    validate(g);
    ['interval_minutes', 'window_minutes'].forEach(function (k) {
      err = err || finRangeError(w[k], finBounds[k]) || (w[k] % 1 ? '分钟须为整数' : '');
    });
    if (w.pool_daily_budget_usd != null) err = err || finRangeError(w.pool_daily_budget_usd, finBounds.pool_daily_budget_usd);
    if (Object.keys(m).length > 100) return '分组覆盖最多 100 组';
    Object.keys(m).forEach(function (k) {
      var r = Object.assign({}, g);
      Object.keys(m[k]).forEach(function (t) {
        if (m[k][t] != null) r[t] = m[k][t];
      });
      validate(r);
      if (r.daily_budget_usd != null) err = err || finRangeError(r.daily_budget_usd, finBounds.daily_budget_usd);
    });
    return err;
  }
  function financialPolicyError(p) {
    var err = '';
    Object.keys(finRules).forEach(function (k) {
      var fields = finRules[k].fields;
      Object.keys(fields).forEach(function (t) {
        err = err || finRangeError(p.rules[k][t], fields[t]);
      });
    });
    var c = p.rules.finops_cache_collapse;
    if (c.collapse_hit_pct >= c.min_baseline_hit_pct) return '塌方触发线必须低于基线命中率';
    if (c.min_drop_pp > c.min_baseline_hit_pct) return '最小跌幅不能超过基线命中率';
    return err;
  }

  var WINDOWS = ['15m', '1h', '6h', '24h', '7d'];
  var WINDOW_LABELS = {
    '15m': '近 15 分钟',
    '1h': '近 1 小时',
    '6h': '近 6 小时',
    '24h': '近 24 小时',
    '7d': '近 7 天'
  };

  var STORAGE_KEY_WINDOW = 's2p_aq_window';
  var STORAGE_KEY_FAILOVER = 's2p_aq_include_recovered';

  var DEFAULT_CONFIG = {
    default_window: '1h',
    auto_refresh_seconds: 30,
    include_recovered_failovers: true,
    auth_error_immediate_unhealthy: true,
    min_sample_count: 8,
    thresholds: {
      ttft_p95_good_ms: 8000,
      ttft_p95_warn_ms: 20000,
      error_rate_good_pct: 5.0,
      error_rate_warn_pct: 15.0
    }
  };

  var COL_DEFS = [
    { key: 'ttft', title: 'TTFT 延迟', sub: 'P50 / P95', thClass: 's2p-aq-th-ttft' },
    { key: 'tps', title: '输出速度', sub: 'TPS (Tok/s)', thClass: 's2p-aq-th-tps' },
    { key: 'err', title: '错误率 / 成功率', sub: '错误分布', thClass: 's2p-aq-th-err' },
    { key: 'cache', title: '缓存命中率', sub: '读 / 总输入', thClass: 's2p-aq-th-cache' },
    { key: 'status', title: '质量状态', sub: '健康度与最近异常', thClass: 's2p-aq-th-status' }
  ];

  var MECE_BUCKETS = [
    { key: 'auth', field: 'error_auth_count', label: 'Auth', chipClass: 's2p-aq-chip-auth', color: '#ef4444' },
    { key: '5xx', field: 'error_5xx_count', label: '5xx', chipClass: 's2p-aq-chip-5xx', color: '#f87171' },
    { key: 'timeout', field: 'error_timeout_count', label: '超时', chipClass: 's2p-aq-chip-timeout', color: '#f97316' },
    { key: '429', field: 'error_429_count', label: '429', chipClass: 's2p-aq-chip-429', color: '#f59e0b' },
    { key: '4xx', field: 'error_other_4xx_count', label: '4xx', chipClass: 's2p-aq-chip-4xx', color: '#94a3b8' },
    { key: 'other', field: 'error_other_count', label: '其他', chipClass: 's2p-aq-chip-other', color: '#64748b' }
  ];

  var SCRIPT_CSS_URL = (function () {
    try {
      var cs = document.currentScript;
      if (cs && cs.src) {
        var u = new URL(cs.src, window.location.href);
        u.pathname = u.pathname.replace(/loader\.js$/, 'loader.css');
        return u.toString();
      }
    } catch (_) {}
    return '/plugins/' + PLUGIN_ID + '/assets/loader.css';
  })();

  /* ========================================================================
     1. Utility & Formatting Helpers (100% XSS-Safe)
     ======================================================================== */

  function escapeHtml(val) {
    if (val === null || val === undefined) return '';
    return String(val)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  var DEFAULT_SCORING_CONFIG = {
    enabled: true,
    algorithm_version: 'v2',
    preset: 'balanced',
    v2: {
      tiers: {
        primary: 1,
        secondary: 10,
        standby: 50,
        degraded: 200,
        quarantine: 600,
        dead: 950
      },
      head_gap_points: 3.5,
      head_min_score: 75.0,
      min_proven_samples: 2.0,
      tier_hysteresis_margin: 2.5,
      demote_confirm_ticks: 2,
      promote_confirm_ticks: 5,
      min_hold_seconds: 600,
      canary_enabled: true,
      quarantine_wait_minutes: 30,
      canary_duration_minutes: 15,
      canary_backoff_base_minutes: 30,
      max_canaries_per_group: 1,
      auth_lock_minutes: 120,
      ttft_circuit_break_enabled: true,
      ttft_circuit_break_avg_ms: 15000,
      ttft_circuit_break_min_samples: 5,
      ttft_circuit_break_min_slow_count: 3,
      ttft_circuit_break_min_span_seconds: 180,
      ttft_circuit_break_confirm_ticks: 3,
      ttft_circuit_break_max_group_disable_pct: 50,
      ttft_circuit_break_minutes: 60,
      ttft_circuit_break_disable_schedulable: true,
      cold_start_explore_enabled: true,
      explore_duration_minutes: 10,
      explore_cooldown_minutes: 120,
      explore_min_samples: 2
    },
    dimensions: {
      reliability: true,
      ttft: true,
      latency: true,
      stability: true,
      cache_rate: true
    },
    weights: {
      latency: 0.25,
      ttft: 0.25,
      reliability: 0.30,
      stability: 0.05,
      cache_rate: 0.20
    },
    cache_rate: {
      good_pct: 90,
      warn_pct: 80,
      min_input_tokens: 16384,
      min_requests: 8
    },
    tps: {
      enabled: true,
      good_tps: 30,
      warn_tps: 25,
      max_penalty: 25,
      min_samples: 3
    },
    ttft_penalty: {
      enabled: true,
      warn_ms: 10000,
      max_penalty: 35,
      min_samples: 3
    },
    windows: {
      short_minutes: 15,
      medium_minutes: 60,
      long_minutes: 360,
      short_weight: 0.50,
      medium_weight: 0.30,
      long_weight: 0.20,
      window_damp_k: 2.0
    },
    latency: {
      good_ms: 3000,
      warn_ms: 15000,
      half_life_hours: 6.0,
      max_age_hours: 48.0,
      fail_cap_non_auth: 55.0,
      fail_cap_auth: 15.0,
      fail_recent_hours: 2.0,
      online_recovery_successes: 2,
      duration_good_ms: 20000,
      duration_warn_ms: 60000,
      allow_duration_fallback: true,
      probe_bayes_k: 0.25
    },
    reliability: {
      prior_score: 72.0,
      bayes_k: 8.0,
      weight_auth: 3.0,
      weight_timeout: 2.0,
      weight_5xx: 1.5,
      weight_429: 0.75,
      weight_4xx: 0.0,
      weight_other: 0.5,
      recovered_failover_factor: 0.70,
      exempt_non_upstream: true,
      use_explicit_zero_weights: true
    },
    ema: {
      alpha_up: 0.25,
      alpha_down: 0.55,
      reset_gap_minutes: 30
    },
    curve: {
      type: 'head_cluster_tail_spread',
      priority_min: 1,
      priority_max: 1000,
      head_score_threshold: 80.0,
      head_priority_ceil: 20,
      head_exponent: 1.6,
      tail_steepness: 2.4,
      head_bucket_mode: 'tiered',
      head_tier_hysteresis: 1.5,
      head_tiers: [
        { min_score: 92.0, priority: 1 },
        { min_score: 85.0, priority: 6 },
        { min_score: 80.0, priority: 15 }
      ]
    },
    hysteresis: {
      min_score_delta: 3.0,
      min_priority_delta: 5,
      cooldown_seconds: 300,
      max_step_up: 150,
      emergency_drop_delta: 20.0,
      emergency_bypass: true
    },
    anti_starvation: {
      enabled: true,
      demoted_priority_threshold: 500,
      cooldown_minutes: 30,
      probe_priority: 180,
      probe_budget_per_hour: 4,
      auth_lock_minutes: 120,
      probe_cooldown_hours: 6
    },
    scheduling: {
      mode: 'dry_run',
      interval_seconds: 30,
      max_changes_per_run: 50,
      only_schedulable: true,
      pinned_account_ids: [],
      missing_active_data_policy: 'hold_priority'
    },
    daily: {
      default_timezone: 'Asia/Shanghai',
      retention_days: 90,
      today_cache_ttl_seconds: 300,
      min_requests_for_decision: 20,
      strong_topup_min_requests: 80,
      peak_min_requests: 15
    }
  };

  var PERIOD_PRESETS = [
    { key: 'single', label: '单日' },
    { key: '7d', label: '近7天' },
    { key: 'this_week', label: '本周' },
    { key: '30d', label: '近30天' },
    { key: 'this_month', label: '本月' },
    { key: 'custom', label: '自定义' }
  ];

  var RELIABILITY_WEIGHT_FIELDS = [
    { key: 'weight_429', label: '429 限流', hint: '速率/并发限流' },
    { key: 'weight_5xx', label: '5xx 故障', hint: '上游服务端异常' },
    { key: 'weight_timeout', label: '超时(含524)', hint: '408/504/524/超时' },
    { key: 'weight_auth', label: '真实鉴权/WAF', hint: '401/403 凭证或 WAF' },
    { key: 'weight_4xx', label: '其他 4xx', hint: '0 = 不扣分' },
    { key: 'weight_other', label: '其他错误', hint: '未归类上游异常' }
  ];

  function formatExemptReason(reason) {
    switch (reason) {
      case 'balance_insufficient':
        return '余额/额度不足（非上游线路故障，已豁免不扣分）';
      case 'model_unsupported':
        return '模型不支持或未配置（非上游线路故障，已豁免不扣分）';
      case 'content_policy':
        return '内容审核/合规策略拦截（非上游线路故障，已豁免不扣分）';
      case 'client_invalid_request':
        return '客户端请求参数/协议错误（非上游线路故障，已豁免不扣分）';
      case 'client_4xx':
        return '客户端 4xx 请求错误（非上游线路故障，已豁免不扣分）';
      default:
        return reason ? (String(reason) + '（已豁免不扣分）') : '非上游故障错误（已豁免不扣分）';
    }
  }

  function matchesAccountSearch(acc, query) {
    var q = String(query || '').trim().toLowerCase();
    if (!q) return true;
    var tokens = q.split(/\s+/).filter(Boolean);
    if (tokens.length === 0) return true;
    var hay = (
      String((acc && acc.name) || '') + ' ' +
      String((acc && acc.platform) || '') + ' ' +
      '#' + String((acc && acc.account_id != null) ? acc.account_id : '')
    ).toLowerCase();
    for (var i = 0; i < tokens.length; i++) {
      if (hay.indexOf(tokens[i]) === -1) return false;
    }
    return true;
  }

  function formatLocalDateYmd(d) {
    var dt = d instanceof Date ? d : new Date();
    return dt.getFullYear() + '-' + pad2(dt.getMonth() + 1) + '-' + pad2(dt.getDate());
  }

  function shiftDateYmd(ymd, deltaDays) {
    var parts = String(ymd || '').split('-');
    if (parts.length !== 3) return formatLocalDateYmd(new Date());
    var dt = new Date(parseInt(parts[0], 10), parseInt(parts[1], 10) - 1, parseInt(parts[2], 10));
    if (isNaN(dt.getTime())) return formatLocalDateYmd(new Date());
    dt.setDate(dt.getDate() + (deltaDays || 0));
    return formatLocalDateYmd(dt);
  }

  function formatCompactCount(n) {
    if (n === null || n === undefined || !isFinite(Number(n))) return '0';
    var v = Math.max(0, Math.round(Number(n)));
    if (v < 1000) return String(v);
    if (v < 10000) return (v / 1000).toFixed(1) + 'k';
    if (v < 1e6) return Math.round(v / 1000) + 'k';
    return (v / 1e6).toFixed(1) + 'm';
  }

  var DIMENSION_DEFS = [
    { key: 'latency', label: '探针延迟', shortLabel: '测速', fullLabel: '探针延迟 (Sub2API LatencyMS)', color: '#8b5cf6', desc: '定时/手动测速延迟（默认 3s/15s 阈值）；无流量冷组用于初筛，活跃组需配合真实线上表现进 T1' },
    { key: 'ttft', label: '首字速度', shortLabel: 'TTFT', fullLabel: '首字速度 (TTFT)', color: '#0ea5e9', desc: '流式首字延迟 P50 / P95（0.5x 起连续头部梯度 + >10s 强制扣分与 ≥15s 熔断）' },
    { key: 'reliability', label: '可靠性', shortLabel: '可靠', fullLabel: '可靠性 (Reliability)', color: '#10b981', desc: '成功率与 MECE 错码加权（V2 头部 0–3% 严重度高敏斜率 + 5m/15m 突发隔离与鉴权致命封顶）' },
    { key: 'stability', label: '抖动稳定度', shortLabel: '稳定', fullLabel: '抖动稳定度 (Stability)', color: '#f59e0b', desc: 'TTFT P95/P50 抖动比稳定性（低权兜底，可独立关闭）' },
    { key: 'cache_rate', label: '缓存命中率', shortLabel: '缓存', fullLabel: '缓存命中率 (Cache Rate)', color: '#ec4899', desc: 'Prompt Cache 读命中占比（默认开启，同模型 P75 标杆，无缓存模型自动豁免）' }
  ];

  var CACHE_RATE_SCENE_PRESETS = [
    { key: 'coding_agent', label: '编程 / Agent 高缓存（推荐）', good_pct: 90, warn_pct: 80, min_input_tokens: 16384, min_requests: 8 },
    { key: 'balanced', label: '综合均衡场景', good_pct: 75, warn_pct: 45, min_input_tokens: 8192, min_requests: 5 },
    { key: 'short_chat', label: '通用短对话 / 低缓存', good_pct: 50, warn_pct: 20, min_input_tokens: 4096, min_requests: 3 }
  ];

  function detectActiveCachePresetKey(cr) {
    if (!cr || typeof cr !== 'object') return null;
    for (var i = 0; i < CACHE_RATE_SCENE_PRESETS.length; i++) {
      var p = CACHE_RATE_SCENE_PRESETS[i];
      if (
        Number(cr.good_pct) === p.good_pct &&
        Number(cr.warn_pct) === p.warn_pct &&
        Number(cr.min_input_tokens) === p.min_input_tokens &&
        Number(cr.min_requests) === p.min_requests
      ) {
        return p.key;
      }
    }
    return null;
  }

  var DIMENSION_PRESETS = [
    {
      key: 'all_with_cache',
      title: '全维均衡（含缓存）',
      badge: '5 维全开',
      desc: '综合评估可靠性、TTFT、探针延迟、稳定度与缓存命中率',
      dims: { reliability: true, ttft: true, latency: true, stability: true, cache_rate: true },
      allow_duration_fallback: true
    },
    {
      key: 'all',
      title: '经典 4 维（不含缓存）',
      badge: '原口径兼容',
      desc: '综合评估可靠性、TTFT、探针延迟与抖动稳定度',
      dims: { reliability: true, ttft: true, latency: true, stability: true, cache_rate: false },
      allow_duration_fallback: true
    },
    {
      key: 'cache_cost_priority',
      title: '缓存省成本优先',
      badge: '可靠+TTFT+缓存',
      desc: '启用可靠性 + TTFT + 缓存命中率，优先调度高缓存优质账号',
      dims: { reliability: true, ttft: true, latency: false, stability: false, cache_rate: true },
      allow_duration_fallback: true
    },
    {
      key: 'ttft_reliability_stability',
      title: '流式主力（无测速）',
      badge: '可靠+TTFT+稳定',
      desc: '启用可靠性 + TTFT + 稳定度，关闭探针延迟与缓存维度',
      dims: { reliability: true, ttft: true, latency: false, stability: true, cache_rate: false },
      allow_duration_fallback: true
    },
    {
      key: 'latency_reliability',
      title: '非流式 / 探针稳健',
      badge: '可靠+测速',
      desc: '启用可靠性 + 探针延迟，关闭 TTFT、稳定度、缓存与耗时回退',
      dims: { reliability: true, ttft: false, latency: true, stability: false, cache_rate: false },
      allow_duration_fallback: false
    },
    {
      key: 'latency_only',
      title: '纯探针测速优先',
      badge: '仅 LatencyMS',
      desc: '仅以探针测速 LatencyMS 排序调权，关闭在线耗时回退',
      dims: { reliability: false, ttft: false, latency: true, stability: false, cache_rate: false },
      allow_duration_fallback: false
    }
  ];

  var SCORING_PRESETS = {
    balanced: {
      title: '均衡推荐',
      badge: 'balanced',
      desc: 'v2: 四维严选T1(含缓存, 底线≥75, 聚簇3.5分) / 降2升5防抖 · v1: 头部 [1..20] / γ=2.4',
      apply: function (sc) {
        sc.preset = 'balanced';
        if (!sc.dimensions) sc.dimensions = JSON.parse(JSON.stringify(DEFAULT_SCORING_CONFIG.dimensions));
        sc.dimensions.cache_rate = true;
        if (!sc.weights) sc.weights = JSON.parse(JSON.stringify(DEFAULT_SCORING_CONFIG.weights));
        sc.weights.latency = 0.25;
        sc.weights.ttft = 0.25;
        sc.weights.reliability = 0.30;
        sc.weights.stability = 0.05;
        sc.weights.cache_rate = 0.20;
        if (!sc.latency) sc.latency = JSON.parse(JSON.stringify(DEFAULT_SCORING_CONFIG.latency));
        sc.latency.good_ms = 3000;
        sc.latency.warn_ms = 15000;
        sc.ema.alpha_down = 0.55;
        sc.ema.alpha_up = 0.25;
        sc.reliability.bayes_k = 8.0;
        sc.curve.priority_min = 1;
        sc.curve.priority_max = 1000;
        sc.curve.head_score_threshold = 80.0;
        sc.curve.head_priority_ceil = 20;
        sc.curve.tail_steepness = 2.4;
        sc.curve.head_tiers = [
          { min_score: 92.0, priority: 1 },
          { min_score: 85.0, priority: 6 },
          { min_score: 80.0, priority: 15 }
        ];
        sc.hysteresis.min_priority_delta = 5;
        sc.hysteresis.cooldown_seconds = 300;
        sc.hysteresis.max_step_up = 150;
        sc.anti_starvation.demoted_priority_threshold = 500;
        sc.anti_starvation.probe_priority = 180;
        if (!sc.v2) sc.v2 = JSON.parse(JSON.stringify(DEFAULT_SCORING_CONFIG.v2));
        sc.v2.head_gap_points = 3.5;
        sc.v2.head_min_score = 75.0;
        sc.v2.min_proven_samples = 2.0;
        sc.v2.tier_hysteresis_margin = 2.5;
        sc.v2.demote_confirm_ticks = 2;
        sc.v2.promote_confirm_ticks = 5;
        sc.v2.min_hold_seconds = 600;
      }
    },
    aggressive: {
      title: '激进头部集中',
      badge: 'aggressive',
      desc: 'v2: 严苛四维T1(含缓存, 底线≥78, 聚簇3分) / 降1升4快速下沉 · v1: 头部 [1..15] / γ=2.8',
      apply: function (sc) {
        sc.preset = 'aggressive';
        if (!sc.dimensions) sc.dimensions = JSON.parse(JSON.stringify(DEFAULT_SCORING_CONFIG.dimensions));
        sc.dimensions.cache_rate = true;
        if (!sc.weights) sc.weights = JSON.parse(JSON.stringify(DEFAULT_SCORING_CONFIG.weights));
        sc.weights.latency = 0.25;
        sc.weights.ttft = 0.25;
        sc.weights.reliability = 0.30;
        sc.weights.stability = 0.05;
        sc.weights.cache_rate = 0.20;
        if (!sc.latency) sc.latency = JSON.parse(JSON.stringify(DEFAULT_SCORING_CONFIG.latency));
        sc.latency.good_ms = 3000;
        sc.latency.warn_ms = 15000;
        sc.ema.alpha_down = 0.70;
        sc.ema.alpha_up = 0.20;
        sc.reliability.bayes_k = 5.0;
        sc.curve.priority_min = 1;
        sc.curve.priority_max = 1000;
        sc.curve.head_score_threshold = 82.0;
        sc.curve.head_priority_ceil = 15;
        sc.curve.tail_steepness = 2.8;
        sc.curve.head_tiers = [
          { min_score: 93.0, priority: 1 },
          { min_score: 87.0, priority: 5 },
          { min_score: 82.0, priority: 12 }
        ];
        sc.hysteresis.min_priority_delta = 3;
        sc.hysteresis.cooldown_seconds = 180;
        sc.hysteresis.max_step_up = 200;
        sc.anti_starvation.demoted_priority_threshold = 500;
        sc.anti_starvation.probe_priority = 180;
        if (!sc.v2) sc.v2 = JSON.parse(JSON.stringify(DEFAULT_SCORING_CONFIG.v2));
        sc.v2.head_gap_points = 3.0;
        sc.v2.head_min_score = 78.0;
        sc.v2.min_proven_samples = 2.0;
        sc.v2.tier_hysteresis_margin = 2.0;
        sc.v2.demote_confirm_ticks = 1;
        sc.v2.promote_confirm_ticks = 4;
        sc.v2.min_hold_seconds = 300;
      }
    },
    conservative: {
      title: '稳健平滑',
      badge: 'conservative',
      desc: 'v2: 稳健四维T1(含缓存, 底线≥72, 聚簇4.5分) / 降3升6强防抖 · v1: 头部 [1..25] / γ=2.0',
      apply: function (sc) {
        sc.preset = 'conservative';
        if (!sc.dimensions) sc.dimensions = JSON.parse(JSON.stringify(DEFAULT_SCORING_CONFIG.dimensions));
        sc.dimensions.cache_rate = true;
        if (!sc.weights) sc.weights = JSON.parse(JSON.stringify(DEFAULT_SCORING_CONFIG.weights));
        sc.weights.latency = 0.25;
        sc.weights.ttft = 0.25;
        sc.weights.reliability = 0.30;
        sc.weights.stability = 0.05;
        sc.weights.cache_rate = 0.20;
        if (!sc.latency) sc.latency = JSON.parse(JSON.stringify(DEFAULT_SCORING_CONFIG.latency));
        sc.latency.good_ms = 3000;
        sc.latency.warn_ms = 15000;
        sc.ema.alpha_down = 0.40;
        sc.ema.alpha_up = 0.30;
        sc.reliability.bayes_k = 12.0;
        sc.curve.priority_min = 1;
        sc.curve.priority_max = 1000;
        sc.curve.head_score_threshold = 76.0;
        sc.curve.head_priority_ceil = 25;
        sc.curve.tail_steepness = 2.0;
        sc.curve.head_tiers = [
          { min_score: 90.0, priority: 1 },
          { min_score: 83.0, priority: 8 },
          { min_score: 76.0, priority: 20 }
        ];
        sc.hysteresis.min_priority_delta = 10;
        sc.hysteresis.cooldown_seconds = 600;
        sc.hysteresis.max_step_up = 100;
        sc.anti_starvation.demoted_priority_threshold = 500;
        sc.anti_starvation.probe_priority = 180;
        if (!sc.v2) sc.v2 = JSON.parse(JSON.stringify(DEFAULT_SCORING_CONFIG.v2));
        sc.v2.head_gap_points = 4.5;
        sc.v2.head_min_score = 72.0;
        sc.v2.min_proven_samples = 2.0;
        sc.v2.tier_hysteresis_margin = 3.5;
        sc.v2.demote_confirm_ticks = 3;
        sc.v2.promote_confirm_ticks = 6;
        sc.v2.min_hold_seconds = 900;
      }
    }
  };

  function normalizeDimensionsObj(rawDims) {
    var d = rawDims && typeof rawDims === 'object' ? rawDims : {};
    return {
      reliability: d.reliability !== false,
      ttft: d.ttft !== false,
      latency: d.latency !== false,
      stability: d.stability !== false,
      cache_rate: d.cache_rate === true
    };
  }

  function computeEffectiveWeights(sc) {
    var dims = normalizeDimensionsObj(sc && sc.dimensions);
    var weights = (sc && sc.weights) || DEFAULT_SCORING_CONFIG.weights;
    var activeKeys = [];
    var sum = 0;
    for (var i = 0; i < DIMENSION_DEFS.length; i++) {
      var k = DIMENSION_DEFS[i].key;
      if (dims[k]) {
        activeKeys.push(k);
        var w = Number(weights[k]);
        if (isFinite(w) && w > 0) sum += w;
      }
    }
    var pct = { reliability: 0, ttft: 0, latency: 0, stability: 0, cache_rate: 0 };
    for (var j = 0; j < DIMENSION_DEFS.length; j++) {
      var dk = DIMENSION_DEFS[j].key;
      if (dims[dk] && sum > 0) {
        var dw = Number(weights[dk]);
        pct[dk] = (isFinite(dw) && dw > 0) ? (dw / sum) * 100 : 0;
      }
    }
    return {
      dims: dims,
      enabledCount: activeKeys.length,
      isAllEnabled: activeKeys.length === DIMENSION_DEFS.length,
      activeKeys: activeKeys,
      sum: sum,
      pct: pct
    };
  }

  function matchDimensionPreset(sc) {
    var dims = normalizeDimensionsObj(sc && sc.dimensions);
    var allowFallback = !sc || !sc.latency || sc.latency.allow_duration_fallback !== false;
    for (var i = 0; i < DIMENSION_PRESETS.length; i++) {
      var p = DIMENSION_PRESETS[i];
      if (
        dims.reliability === p.dims.reliability &&
        dims.ttft === p.dims.ttft &&
        dims.latency === p.dims.latency &&
        dims.stability === p.dims.stability &&
        dims.cache_rate === p.dims.cache_rate
      ) {
        if (!p.dims.latency || allowFallback === p.allow_duration_fallback) {
          return p;
        }
      }
    }
    return null;
  }

  function getActiveDimensionsSummary(dimsRaw) {
    var dims = normalizeDimensionsObj(dimsRaw);
    var enabledDefs = [];
    for (var i = 0; i < DIMENSION_DEFS.length; i++) {
      if (dims[DIMENSION_DEFS[i].key]) enabledDefs.push(DIMENSION_DEFS[i]);
    }
    if (enabledDefs.length === DIMENSION_DEFS.length) {
      return { isAll: true, shortText: '5 维全开', activeKeys: enabledDefs.map(function (d) { return d.key; }) };
    }
    if (enabledDefs.length === 4 && !dims.cache_rate) {
      return { isAll: true, shortText: '经典 4 维', activeKeys: enabledDefs.map(function (d) { return d.key; }) };
    }
    if (enabledDefs.length === 1) {
      return { isAll: false, shortText: '仅' + enabledDefs[0].shortLabel, activeKeys: [enabledDefs[0].key] };
    }
    return {
      isAll: false,
      shortText: enabledDefs.map(function (d) { return d.shortLabel; }).join('+'),
      activeKeys: enabledDefs.map(function (d) { return d.key; })
    };
  }

  function extractDimBreakdownRows(b, scoringCfg) {
    b = b || {};
    var cfgDims = normalizeDimensionsObj(scoringCfg && scoringCfg.dimensions);
    var disabledArr = Array.isArray(b.disabled_dimensions) ? b.disabled_dimensions : null;
    var activeArr = Array.isArray(b.active_dimensions) ? b.active_dimensions : null;
    var missingAll = !!b.missing_active_signal;
    var effWeightsCfg = computeEffectiveWeights(scoringCfg || DEFAULT_SCORING_CONFIG);

    return DIMENSION_DEFS.map(function (def) {
      var k = def.key;
      var enabled;
      if (typeof b[k + '_enabled'] === 'boolean') {
        enabled = b[k + '_enabled'];
      } else if (disabledArr) {
        enabled = disabledArr.indexOf(k) === -1;
      } else if (activeArr) {
        enabled = activeArr.indexOf(k) !== -1;
      } else {
        enabled = cfgDims[k];
      }

      var available = true;
      if (!enabled) {
        available = false;
      } else if (missingAll) {
        available = false;
      } else if (k === 'latency') {
        if (typeof b.latency_available === 'boolean') {
          available = b.latency_available;
        } else if (typeof b.probe_available === 'boolean' || typeof b.duration_available === 'boolean') {
          available = !!(b.probe_available || b.duration_available);
        }
      } else if (typeof b[k + '_available'] === 'boolean') {
        available = b[k + '_available'];
      } else if (k === 'cache_rate') {
        if (b.cache_rate == null && b.cache_rate_score == null) {
          available = false;
        } else if (b.effective_weights && typeof b.effective_weights === 'object' && !(Number(b.effective_weights.cache_rate) > 0)) {
          available = false;
        }
      }

      var rawScore = null;
      if (k === 'reliability') rawScore = b.reliability != null ? b.reliability : b.reliability_score;
      else if (k === 'ttft') rawScore = b.ttft != null ? b.ttft : b.ttft_score;
      else if (k === 'latency') rawScore = b.latency != null ? b.latency : b.latency_combined_score;
      else if (k === 'stability') rawScore = b.stability != null ? b.stability : b.stability_score;
      else if (k === 'cache_rate') rawScore = b.cache_rate != null ? b.cache_rate : b.cache_rate_score;

      var weightEff = null;
      if (k === 'reliability') {
        weightEff = b.reliability_weight_eff != null ? b.reliability_weight_eff : (b.effective_weights && b.effective_weights.reliability);
      } else if (k === 'ttft') {
        weightEff = b.ttft_weight_eff != null ? b.ttft_weight_eff : (b.effective_weights && b.effective_weights.ttft);
      } else if (k === 'latency') {
        if (b.latency_weight_eff != null) weightEff = b.latency_weight_eff;
        else if (b.effective_weights && b.effective_weights.latency != null) weightEff = b.effective_weights.latency;
        else if (b.probe_weight_eff != null || b.duration_weight_eff != null) {
          weightEff = (Number(b.probe_weight_eff) || 0) + (Number(b.duration_weight_eff) || 0);
        }
      } else if (k === 'stability') {
        weightEff = b.stability_weight_eff != null ? b.stability_weight_eff : (b.effective_weights && b.effective_weights.stability);
      } else if (k === 'cache_rate') {
        weightEff = b.cache_rate_weight_eff != null ? b.cache_rate_weight_eff : (b.effective_weights && b.effective_weights.cache_rate);
      }

      var weightPct = null;
      if (enabled && available) {
        if (weightEff != null && isFinite(Number(weightEff))) {
          weightPct = Math.round(Number(weightEff) * 100);
        } else if (effWeightsCfg.pct[k] > 0) {
          weightPct = Math.round(effWeightsCfg.pct[k]);
        }
      }

      return {
        key: k,
        label: def.label,
        shortLabel: def.shortLabel,
        color: def.color,
        enabled: enabled,
        available: available,
        score: rawScore != null && isFinite(Number(rawScore)) ? Number(rawScore) : null,
        weightPct: weightPct
      };
    });
  }

  function cloneScoringConfig(raw) {
    var base = JSON.parse(JSON.stringify(DEFAULT_SCORING_CONFIG));
    if (!raw || typeof raw !== 'object') return base;
    base.group_policies=JSON.parse(JSON.stringify(raw.group_policies||{}));
    if (typeof raw.enabled === 'boolean') base.enabled = raw.enabled;
    if (typeof raw.algorithm_version === 'string') {
      var av = raw.algorithm_version.trim().toLowerCase();
      if (av === 'v1' || av === 'v2') base.algorithm_version = av;
    }
    if (typeof raw.preset === 'string' && raw.preset) base.preset = raw.preset;
    var subKeys = ['dimensions', 'weights', 'cache_rate', 'tps', 'ttft_penalty', 'windows', 'latency', 'reliability', 'ema', 'curve', 'hysteresis', 'anti_starvation', 'scheduling', 'daily'];
    for (var i = 0; i < subKeys.length; i++) {
      var k = subKeys[i];
      if (raw[k] && typeof raw[k] === 'object') {
        base[k] = Object.assign({}, base[k], raw[k]);
      }
    }
    if (raw.v2 && typeof raw.v2 === 'object') {
      var rawTiers = raw.v2.tiers && typeof raw.v2.tiers === 'object' ? raw.v2.tiers : null;
      base.v2 = Object.assign({}, base.v2, raw.v2);
      base.v2.tiers = Object.assign({}, DEFAULT_SCORING_CONFIG.v2.tiers, rawTiers || {});
      if (typeof base.v2.canary_enabled !== 'boolean') {
        base.v2.canary_enabled = true;
      }
      if (typeof base.v2.ttft_circuit_break_enabled !== 'boolean') {
        base.v2.ttft_circuit_break_enabled = true;
      }
      if (typeof base.v2.ttft_circuit_break_disable_schedulable !== 'boolean') {
        base.v2.ttft_circuit_break_disable_schedulable = true;
      }
      if (!isFinite(Number(base.v2.ttft_circuit_break_avg_ms)) || Number(base.v2.ttft_circuit_break_avg_ms) <= 0) {
        base.v2.ttft_circuit_break_avg_ms = DEFAULT_SCORING_CONFIG.v2.ttft_circuit_break_avg_ms;
      }
      if (!isFinite(Number(base.v2.ttft_circuit_break_min_samples)) || Number(base.v2.ttft_circuit_break_min_samples) <= 0) {
        base.v2.ttft_circuit_break_min_samples = DEFAULT_SCORING_CONFIG.v2.ttft_circuit_break_min_samples;
      }
      if (!isFinite(Number(base.v2.ttft_circuit_break_min_slow_count)) || Number(base.v2.ttft_circuit_break_min_slow_count) <= 0) {
        base.v2.ttft_circuit_break_min_slow_count = DEFAULT_SCORING_CONFIG.v2.ttft_circuit_break_min_slow_count;
      }
      if (!isFinite(Number(base.v2.ttft_circuit_break_min_span_seconds)) || Number(base.v2.ttft_circuit_break_min_span_seconds) <= 0) {
        base.v2.ttft_circuit_break_min_span_seconds = DEFAULT_SCORING_CONFIG.v2.ttft_circuit_break_min_span_seconds;
      }
      if (!isFinite(Number(base.v2.ttft_circuit_break_confirm_ticks)) || Number(base.v2.ttft_circuit_break_confirm_ticks) <= 0) {
        base.v2.ttft_circuit_break_confirm_ticks = DEFAULT_SCORING_CONFIG.v2.ttft_circuit_break_confirm_ticks;
      }
      if (!isFinite(Number(base.v2.ttft_circuit_break_max_group_disable_pct)) || Number(base.v2.ttft_circuit_break_max_group_disable_pct) <= 0) {
        base.v2.ttft_circuit_break_max_group_disable_pct = DEFAULT_SCORING_CONFIG.v2.ttft_circuit_break_max_group_disable_pct;
      }
      if (!isFinite(Number(base.v2.ttft_circuit_break_minutes)) || Number(base.v2.ttft_circuit_break_minutes) <= 0) {
        base.v2.ttft_circuit_break_minutes = DEFAULT_SCORING_CONFIG.v2.ttft_circuit_break_minutes;
      }
    }
    base.dimensions = normalizeDimensionsObj(base.dimensions);
    if (typeof base.tps.enabled !== 'boolean') {
      base.tps.enabled = true;
    }
    if (!base.ttft_penalty || typeof base.ttft_penalty !== 'object') {
      base.ttft_penalty = Object.assign({}, DEFAULT_SCORING_CONFIG.ttft_penalty);
    }
    if (typeof base.ttft_penalty.enabled !== 'boolean') {
      base.ttft_penalty.enabled = true;
    }
    if (!isFinite(Number(base.ttft_penalty.warn_ms)) || Number(base.ttft_penalty.warn_ms) <= 0) {
      base.ttft_penalty.warn_ms = DEFAULT_SCORING_CONFIG.ttft_penalty.warn_ms;
    }
    if (!isFinite(Number(base.ttft_penalty.max_penalty)) || Number(base.ttft_penalty.max_penalty) < 0) {
      base.ttft_penalty.max_penalty = DEFAULT_SCORING_CONFIG.ttft_penalty.max_penalty;
    }
    if (!isFinite(Number(base.ttft_penalty.min_samples)) || Number(base.ttft_penalty.min_samples) <= 0) {
      base.ttft_penalty.min_samples = DEFAULT_SCORING_CONFIG.ttft_penalty.min_samples;
    }
    if (typeof base.reliability.exempt_non_upstream !== 'boolean') {
      base.reliability.exempt_non_upstream = true;
    }
    base.reliability.use_explicit_zero_weights = true;
    if (typeof base.latency.allow_duration_fallback !== 'boolean') {
      base.latency.allow_duration_fallback = true;
    }
    if (base.scheduling.missing_active_data_policy !== 'hold_priority' && base.scheduling.missing_active_data_policy !== 'fallback_prior') {
      base.scheduling.missing_active_data_policy = 'hold_priority';
    }
    if (raw.curve && Array.isArray(raw.curve.head_tiers) && raw.curve.head_tiers.length > 0) {
      base.curve.head_tiers = raw.curve.head_tiers.map(function (t) {
        return { min_score: Number(t.min_score), priority: Math.round(Number(t.priority)) };
      });
    }
    if (raw.scheduling && Array.isArray(raw.scheduling.pinned_account_ids)) {
      base.scheduling.pinned_account_ids = raw.scheduling.pinned_account_ids
        .map(function (id) { return parseInt(id, 10); })
        .filter(function (id) { return id > 0; });
    } else if (!Array.isArray(base.scheduling.pinned_account_ids)) {
      base.scheduling.pinned_account_ids = [];
    }
    return base;
  }

  function cloneDefaultConfig() {
    return {
      default_window: DEFAULT_CONFIG.default_window,
      auto_refresh_seconds: DEFAULT_CONFIG.auto_refresh_seconds,
      include_recovered_failovers: DEFAULT_CONFIG.include_recovered_failovers,
      auth_error_immediate_unhealthy: DEFAULT_CONFIG.auth_error_immediate_unhealthy,
      min_sample_count: DEFAULT_CONFIG.min_sample_count,
      thresholds: {
        ttft_p95_good_ms: DEFAULT_CONFIG.thresholds.ttft_p95_good_ms,
        ttft_p95_warn_ms: DEFAULT_CONFIG.thresholds.ttft_p95_warn_ms,
        error_rate_good_pct: DEFAULT_CONFIG.thresholds.error_rate_good_pct,
        error_rate_warn_pct: DEFAULT_CONFIG.thresholds.error_rate_warn_pct
      },
      finops: cloneFinConfig(),
      scoring: cloneScoringConfig(null)
    };
  }

  function mergeConfig(raw) {
    var cfg = cloneDefaultConfig();
    if (!raw || typeof raw !== 'object') return cfg;
    cfg.finops = cloneFinConfig(raw.finops);
    if (raw.config_version > 0) cfg.config_version=raw.config_version;
    if (WINDOWS.indexOf(raw.default_window) !== -1) cfg.default_window = raw.default_window;
    if (typeof raw.auto_refresh_seconds === 'number' && isFinite(raw.auto_refresh_seconds)) {
      cfg.auto_refresh_seconds = Math.max(0, Math.round(raw.auto_refresh_seconds));
    }
    if (typeof raw.include_recovered_failovers === 'boolean') {
      cfg.include_recovered_failovers = raw.include_recovered_failovers;
    }
    if (typeof raw.auth_error_immediate_unhealthy === 'boolean') {
      cfg.auth_error_immediate_unhealthy = raw.auth_error_immediate_unhealthy;
    }
    if (typeof raw.min_sample_count === 'number' && raw.min_sample_count >= 1) {
      cfg.min_sample_count = Math.round(raw.min_sample_count);
    }
    var th = raw.thresholds && typeof raw.thresholds === 'object' ? raw.thresholds : raw;
    if (typeof th.ttft_p95_good_ms === 'number' && th.ttft_p95_good_ms > 0) {
      cfg.thresholds.ttft_p95_good_ms = Math.round(th.ttft_p95_good_ms);
    }
    if (typeof th.ttft_p95_warn_ms === 'number' && th.ttft_p95_warn_ms > 0) {
      cfg.thresholds.ttft_p95_warn_ms = Math.round(th.ttft_p95_warn_ms);
    }
    if (typeof th.error_rate_good_pct === 'number' && isFinite(th.error_rate_good_pct)) {
      cfg.thresholds.error_rate_good_pct = Number(th.error_rate_good_pct);
    }
    if (typeof th.error_rate_warn_pct === 'number' && isFinite(th.error_rate_warn_pct)) {
      cfg.thresholds.error_rate_warn_pct = Number(th.error_rate_warn_pct);
    }
    if (raw.scoring && typeof raw.scoring === 'object') {
      cfg.scoring = cloneScoringConfig(raw.scoring);
    }
    return cfg;
  }

  function readStorage(key) {
    try {
      return window.localStorage.getItem(key);
    } catch (_) {
      return null;
    }
  }

  function writeStorage(key, val) {
    try {
      window.localStorage.setItem(key, String(val));
    } catch (_) {}
  }

  function formatLatency(ms) {
    if (ms === null || ms === undefined || !isFinite(ms)) return '—';
    var n = Number(ms);
    if (n < 1000) return Math.round(n) + 'ms';
    if (n < 10000) return (n / 1000).toFixed(2) + 's';
    if (n < 60000) return (n / 1000).toFixed(1) + 's';
    var mins = Math.floor(n / 60000);
    var secs = Math.round((n % 60000) / 1000);
    if (secs >= 60) {
      mins += 1;
      secs = 0;
    }
    return mins + 'm' + secs + 's';
  }

  function formatRate(pct, exact) {
    if (pct === null || pct === undefined || !isFinite(pct)) return '—';
    var n = Number(pct);
    if (exact) return n.toFixed(2) + '%';
    if (n === 0) return '0%';
    if (n >= 100) return '100%';
    if (n > 0 && n < 0.1) return '<0.1%';
    return n.toFixed(1) + '%';
  }

  function formatCompactTokens(n) {
    if (n === null || n === undefined || !isFinite(Number(n))) return '0';
    var v = Math.max(0, Number(n));
    if (v < 1000) return String(Math.round(v));
    if (v < 1e6) {
      return v >= 1e5 ? (Math.round(v / 1e3) + 'K') : ((v / 1e3).toFixed(1) + 'K');
    }
    if (v < 1e9) return (v / 1e6).toFixed(1) + 'M';
    return (v / 1e9).toFixed(1) + 'B';
  }

  function formatRelativeAge(sec) {
    if (sec === null || sec === undefined || !isFinite(sec)) return '—';
    var s = Math.max(0, Math.floor(Number(sec)));
    if (s < 5) return '刚刚';
    if (s < 60) return s + '秒前';
    if (s < 3600) return Math.floor(s / 60) + '分钟前';
    if (s < 86400) return Math.floor(s / 3600) + '小时前';
    return Math.floor(s / 86400) + '天前';
  }

  function formatAgeFromIso(isoStr, refIso) {
    if (!isoStr) return '—';
    var ts = Date.parse(isoStr);
    if (isNaN(ts)) return '—';
    var ref = refIso ? Date.parse(refIso) : Date.now();
    if (isNaN(ref)) ref = Date.now();
    return formatRelativeAge(Math.max(0, Math.floor((ref - ts) / 1000)));
  }

  function formatRecoveryCountdown(recoverAtIso, refIso) {
    if (!recoverAtIso) return '';
    var target = Date.parse(recoverAtIso);
    if (isNaN(target)) return '';
    var ref = refIso ? Date.parse(refIso) : Date.now();
    if (isNaN(ref)) ref = Date.now();
    var sec = Math.round((target - ref) / 1000);
    if (sec <= 60) return '即将恢复';
    if (sec < 3600) return '预计 ' + Math.ceil(sec / 60) + ' 分钟后恢复';
    var h = Math.floor(sec / 3600);
    var m = Math.ceil((sec % 3600) / 60);
    return '预计 ' + h + ' 小时 ' + m + ' 分后恢复';
  }

  function pad2(n) {
    return n < 10 ? '0' + n : String(n);
  }

  function formatClockTime(isoStr, includeSeconds, includeDate) {
    if (!isoStr) return '—';
    var d = new Date(isoStr);
    if (isNaN(d.getTime())) return '—';
    var time = pad2(d.getHours()) + ':' + pad2(d.getMinutes()) + (includeSeconds ? ':' + pad2(d.getSeconds()) : '');
    if (includeDate) {
      return pad2(d.getMonth() + 1) + '-' + pad2(d.getDate()) + ' ' + time;
    }
    return time;
  }

  function getHealthMeta(grade) {
    switch (grade) {
      case 'healthy':
        return { label: '健康', badgeClass: 's2p-aq-badge-healthy', hollow: false, dotColor: 'var(--s2p-healthy-dot)' };
      case 'degraded':
        return { label: '降级', badgeClass: 's2p-aq-badge-degraded', hollow: false, dotColor: 'var(--s2p-degraded-dot)' };
      case 'unhealthy':
        return { label: '异常', badgeClass: 's2p-aq-badge-unhealthy', hollow: false, dotColor: 'var(--s2p-unhealthy-dot)' };
      case 'insufficient':
        return { label: '样本不足', badgeClass: 's2p-aq-badge-insufficient', hollow: true, dotColor: 'var(--s2p-neutral-fg)' };
      case 'idle':
      default:
        return { label: '无流量', badgeClass: 's2p-aq-badge-idle', hollow: true, dotColor: 'var(--s2p-neutral-fg)' };
    }
  }

  function getGradeSeverity(grade) {
    switch (grade) {
      case 'unhealthy': return 0;
      case 'degraded': return 1;
      case 'insufficient': return 2;
      case 'idle': return 3;
      case 'healthy': return 4;
      default: return 5;
    }
  }

  function getRuntimeTag(m) {
    if (!m) return null;
    if (m.account_runtime_status === 'error') {
      return { label: '已停摆', cls: 's2p-aq-rt-error' };
    }
    if (m.is_rate_limited_now) {
      return { label: '限流中', cls: 's2p-aq-rt-warn' };
    }
    if (m.is_overloaded_now) {
      return { label: '过载', cls: 's2p-aq-rt-warn' };
    }
    if (m.is_temp_unsched_now) {
      return { label: '暂不可调', cls: 's2p-aq-rt-warn' };
    }
    return null;
  }

  function describeReason(code, m, th) {
    var goodErr = th ? th.error_rate_good_pct : 5;
    var warnErr = th ? th.error_rate_warn_pct : 15;
    var goodTtft = th ? th.ttft_p95_good_ms : 8000;
    var warnTtft = th ? th.ttft_p95_warn_ms : 20000;
    var minSample = th && th.min_sample_count ? th.min_sample_count : 8;
    switch (code) {
      case 'account_status_error':
        return { level: 'unhealthy', text: '账号当前处于 error 停摆状态，已被调度器暂停' };
      case 'auth_error_detected':
        return { level: 'unhealthy', text: '窗口内检测到 ' + (m.error_auth_count || 1) + ' 次 401/403 或凭证异常，请立即检查凭据/封禁状态' };
      case 'isolated_auth_error':
        return { level: 'degraded', text: '窗口内出现 ' + (m.error_auth_count || 1) + ' 次偶发 401/403（占比极低、整体可用率正常），建议顺手核查' };
      case 'high_error_rate':
        return { level: 'unhealthy', text: '错误率 ' + formatRate(m.error_rate_pct, true) + ' 达到异常阈值（≥ ' + warnErr + '%）' };
      case 'high_ttft_p95':
        return {
          level: m.health_grade === 'unhealthy' ? 'unhealthy' : 'degraded',
          text: m.health_grade === 'unhealthy'
            ? 'TTFT P95 为 ' + formatLatency(m.ttft_p95_ms) + '，出现严重延迟卡顿（≥ ' + formatLatency(warnTtft) + '）'
            : 'TTFT P95 为 ' + formatLatency(m.ttft_p95_ms) + '，高于预警线（≥ ' + formatLatency(warnTtft) + '），但整体可用率正常'
        };
      case 'rate_limited_now':
        return { level: 'degraded', text: '账号当前正处于上游限流冷却期' };
      case 'overloaded_now':
        return { level: 'degraded', text: '账号当前处于过载退避期' };
      case 'temp_unsched_now':
        return { level: 'degraded', text: '账号当前处于临时不可调度状态' };
      case 'elevated_error_rate':
        return { level: 'degraded', text: '错误率 ' + formatRate(m.error_rate_pct, true) + ' 高于健康阈值（≥ ' + goodErr + '%）' };
      case 'elevated_ttft_p95':
        return { level: 'degraded', text: 'TTFT P95 为 ' + formatLatency(m.ttft_p95_ms) + '，高于健康阈值（≥ ' + formatLatency(goodTtft) + '）' };
      case 'high_ttft_avg': {
        // Window-level health reason: strictly read window-scoped m.ttft_avg_ms / m.ttft_penalty (never 6h score_breakdown).
        var winTtftPen = (m && m.ttft_penalty > 0) ? m.ttft_penalty : 0;
        var winTtftAvg = formatLatency(m && m.ttft_avg_ms);
        return {
          level: 'degraded',
          text: '首字 TTFT 均值 ' + winTtftAvg + ' 超过强制扣分红线（> 10s）' + (winTtftPen > 0 ? ('，已强制扣 ' + Number(winTtftPen).toFixed(1) + ' 分') : '')
        };
      }
      case 'high_ttft_avg_penalty':
      case 'high_ttft_avg_degraded': {
        var ttftPenVal = (m && m.score_breakdown && m.score_breakdown.ttft_penalty > 0) ? m.score_breakdown.ttft_penalty : (m && m.ttft_penalty > 0 ? m.ttft_penalty : 0);
        var ttftAvgDisp = (m && m.score_breakdown && m.score_breakdown.ttft_penalty_avg_ms != null) ? formatLatency(m.score_breakdown.ttft_penalty_avg_ms) : formatLatency(m && m.ttft_avg_ms);
        return {
          level: 'degraded',
          text: '首字 TTFT 均值 ' + ttftAvgDisp + ' 超过强制扣分红线（> 10s）' + (ttftPenVal > 0 ? ('，已强制扣 ' + Number(ttftPenVal).toFixed(1) + ' 分') : '')
        };
      }
      case 'severe_high_ttft_avg':
      case 'short_15m_severe_ttft_avg_sustained': {
        var ttftAvgS = (m && m.score_breakdown && m.score_breakdown.ttft_penalty_avg_ms != null) ? formatLatency(m.score_breakdown.ttft_penalty_avg_ms) : formatLatency(m && m.ttft_avg_ms);
        return {
          level: 'unhealthy',
          text: '首字 TTFT 均值持续严重偏慢（' + ttftAvgS + '），已满足防抖动多波次熔断条件'
        };
      }
      case 'ttft_circuit_break_guarded_outlier':
        return { level: 'degraded', text: '15m TTFT 均值超阈值但仅个别单点慢请求或中位数正常，防误杀护栏已拦截硬熔断（仅按扣分降级）' };
      case 'ttft_circuit_break_guarded_short_burst':
        return { level: 'degraded', text: '15m TTFT 慢请求持续跨度不足（疑似瞬时抖动），暂不触发硬熔断，先以 T4 降权避流' };
      case 'ttft_circuit_break_guarded_recovering_or_stale':
        return { level: 'degraded', text: '近 5m 首字已回暖或无近期慢样本，跳过陈旧窗口误熔断' };
      case 'v2_cold_start_equalize':
      case 'v2_cold_start_equalized':
        return { level: 'info', text: '未开定时测速且全组暂无近期流量，已归齐健康起跑线等待首批自然分流' };
      case 'v2_cold_start_explore_started':
      case 'v2_cold_start_explore_active':
        return { level: 'info', text: '无定时测速账号冷启动单槽探索中，采满少量真实请求后即刻定级' };
      case 'v2_cold_start_explore_graduated':
        return { level: 'healthy', text: '无测速冷启动探索采样达标，已按真实首字与成功率自动定级' };
      case 'v2_cold_start_explore_expired_idle':
        return { level: 'info', text: '冷启动探索窗口期满仍无足够流量，已自动释放槽位回 T3 并进入冷却' };
      case 'v2_cold_start_explore_aborted_backoff':
      case 'v2_cold_start_explore_aborted_ttft':
        return { level: 'degraded', text: '冷启动探索期间出现异常或高 TTFT，已立刻中止降级并进入指数退避冷却' };
      case 't1_unverified_online':
        return { level: 'info', text: 'T1 实战门控：仅测速无真实流量，待实战验证 TTFT / 报错 / 缓存后再晋升 T1（当前限制在 T2）' };
      case 't1_shortboard_reliability':
        return { level: 'degraded', text: 'T1 短板门控：可靠性子分明显落后同组中位数，限制在 T2（不能仅凭延迟占 T1）' };
      case 't1_fallback_group_best':
        return { level: 'neutral', text: '组内无全维达标账号，缓存短板下择优保留一名健康主力' };
      case 't1_below_group_cut':
        return { level: 'degraded', text: '综合分低于组内主力分界' };
      case 't1_shortboard_cache_rate':
        return { level: 'degraded', text: 'T1 短板门控：缓存命中子分明显落后同组中位数，限制在 T2（不能仅凭延迟占 T1）' };
      case 't1_shortboard_ttft':
        return { level: 'degraded', text: 'T1 短板门控：首字 TTFT 子分明显落后同组中位数，限制在 T2' };
      case 't1_shortboard_latency':
        return { level: 'degraded', text: 'T1 短板门控：延迟子分明显落后同组中位数，限制在 T2' };
      case 't1_shortboard_stability':
        return { level: 'degraded', text: 'T1 短板门控：稳定性子分明显落后同组中位数，限制在 T2' };
      case 't1_speed_penalty':
        return { level: 'degraded', text: 'T1 速度门控：存在首字或吞吐扣分，禁止占用 T1 主力档位' };
      case 't1_below_floor':
        return { level: 'degraded', text: '综合分低于 T1 主力底线分（head_min_score），不进入 T1' };
      case 'v2_pool_rank_t1':
        return { level: 'healthy', text: '同组池头部 25% 且全维无明显短板，评为 T1 主力' };
      case 'v2_pool_rank_t2':
        return { level: 'healthy', text: '位于同组池前 50%（或受 T1 多维短板门控限档），评为 T2 次主力' };
      case 'v2_pool_rank_t3':
        return { level: 'info', text: '位于同组池中段，评为 T3 备选' };
      case 'v2_pool_rank_t4':
        return { level: 'degraded', text: '位于同组池后 25% 且大幅落后组中位数（>15分），评为 T4 降级' };
      case 'v2_pool_tail_t5':
        return { level: 'unhealthy', text: '位于同组池最末 15% 且综合分极低（<20），评为 T5 尾部隔离' };
      case 'v2_ttft_circuit_break_keep_schedulable_group_cap':
        return { level: 'degraded', text: '触发同组熔断比例上限保护：保持可调度并打入 T5(P600) 垫底，防止同组连片停用' };
      case 'v2_ttft_circuit_break_keep_schedulable_last_in_group':
        return { level: 'degraded', text: '同组最后 1 个可用账号保底不关闭调度，仅压至 T5(P600) 垫底' };
      case 'low_tps': {
        // Window-level health reason: strictly read window-scoped m.tps_effective / m.tps_penalty (never 6h score_breakdown).
        var warnTpsW = (th && th.tps_warn > 0) ? th.tps_warn : 25;
        var tpsValStrW = (m && m.tps_effective != null && isFinite(Number(m.tps_effective))) ? (Number(m.tps_effective).toFixed(1) + ' TPS') : '偏低';
        var penValW = (m && m.tps_penalty > 0) ? m.tps_penalty : 0;
        return {
          level: 'degraded',
          text: '输出吞吐速度 ' + tpsValStrW + ' 低于扣分线（< ' + warnTpsW + ' TPS）' + (penValW > 0 ? ('，已扣 ' + Number(penValW).toFixed(1) + ' 分') : '')
        };
      }
      case 'low_tps_penalty': {
        var warnTps = (th && th.tps_warn > 0) ? th.tps_warn : 25;
        var scTpsRaw = (m && m.score_breakdown && m.score_breakdown.tps_value != null && isFinite(Number(m.score_breakdown.tps_value))) ? m.score_breakdown.tps_value : (m && m.tps_effective);
        var tpsValStr = (scTpsRaw != null && isFinite(Number(scTpsRaw))) ? (Number(scTpsRaw).toFixed(1) + ' TPS') : '偏低';
        var penVal = (m && m.score_breakdown && m.score_breakdown.tps_penalty > 0) ? m.score_breakdown.tps_penalty : (m && m.tps_penalty > 0 ? m.tps_penalty : 0);
        return {
          level: 'degraded',
          text: '输出吞吐速度 ' + tpsValStr + ' 低于扣分线（< ' + warnTps + ' TPS）' + (penVal > 0 ? ('，已扣 ' + Number(penVal).toFixed(1) + ' 分') : '')
        };
      }
      case 'severe_low_tps': {
        var warnTpsS = (th && th.tps_warn > 0) ? th.tps_warn : 25;
        var tpsValS = (m && m.tps_effective != null && isFinite(Number(m.tps_effective))) ? (Number(m.tps_effective).toFixed(1) + ' TPS') : '极慢';
        return {
          level: 'unhealthy',
          text: '输出吞吐速度严重偏慢（' + tpsValS + ' < ' + (warnTpsS * 0.6).toFixed(0) + ' TPS），存在明显生成卡顿'
        };
      }
      case 'no_traffic':
        return { level: 'neutral', text: '所选时间窗口内暂无请求记录' };
      case 'ops_monitoring_disabled':
        return { level: 'degraded', text: 'Sub2API 已关闭 Ops 监控，错误率数据暂缺，无法判定为健康' };
      case 'low_sample_count':
        return { level: 'neutral', text: '窗口内仅 ' + (m.total_requests || 0) + ' 次请求（少于最小样本数 ' + minSample + '），暂不触发阈值告警' };
      default:
        return { level: 'neutral', text: String(code) };
    }
  }

  function getCategoryBadgeMeta(category) {
    for (var i = 0; i < MECE_BUCKETS.length; i++) {
      if (MECE_BUCKETS[i].key === category) return MECE_BUCKETS[i];
    }
    return MECE_BUCKETS[MECE_BUCKETS.length - 1];
  }

  function renderHealthBadgeHtml(grade) {
    var meta = getHealthMeta(grade);
    var dot = meta.hollow ? '<span class="s2p-aq-dot-hollow"></span>' : '<span class="s2p-aq-dot"></span>';
    return '<span class="s2p-aq-badge ' + meta.badgeClass + '">' + dot + '<span>' + escapeHtml(meta.label) + '</span></span>';
  }

  function copyToClipboard(text, btnEl, owner) {
    var done = function () {
      if (!btnEl || (owner && !btnEl.isConnected)) return;
      var orig = btnEl.getAttribute('data-s2p-orig-text') || btnEl.textContent;
      btnEl.setAttribute('data-s2p-orig-text', orig);
      btnEl.textContent = '已复制';
      if (owner) window.clearTimeout(owner.copyTimer);
      var timer = window.setTimeout(function () {
        if (btnEl.isConnected) btnEl.textContent = orig;
      }, 1400);
      if (owner) owner.copyTimer = timer;
    };
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(done).catch(function () {
        fallbackCopy(text);
        done();
      });
    } else {
      fallbackCopy(text);
      done();
    }
  }

  function fallbackCopy(text) {
    try {
      var ta = document.createElement('textarea');
      ta.value = text;
      ta.style.position = 'fixed';
      ta.style.opacity = '0';
      document.body.appendChild(ta);
      ta.select();
      document.execCommand('copy');
    } catch (_) {
      // Clipboard access may be blocked by the host.
    } finally {
      if (ta && ta.parentNode) ta.parentNode.removeChild(ta);
    }
  }

  function formatUptime(sec) {
    if (sec === null || sec === undefined || !isFinite(sec)) return '—';
    var s = Math.max(0, Math.floor(Number(sec)));
    var d = Math.floor(s / 86400);
    var h = Math.floor((s % 86400) / 3600);
    var m = Math.floor((s % 3600) / 60);
    var r = s % 60;
    if (d > 0) return d + '天 ' + h + '小时 ' + m + '分';
    if (h > 0) return h + '小时 ' + m + '分';
    if (m > 0) return m + '分 ' + r + '秒';
    return r + '秒';
  }

  function validateConfigPayload(payload) {
    if (!payload || typeof payload !== 'object') {
      return '配置数据无效';
    }
    var finErr = finConfigError(payload.finops);
    if (finErr) return finErr;
    if (WINDOWS.indexOf(payload.default_window) === -1) {
      return '默认统计窗口无效';
    }
    if (isNaN(payload.auto_refresh_seconds) || (payload.auto_refresh_seconds !== 0 && (payload.auto_refresh_seconds < 10 || payload.auto_refresh_seconds > 300))) {
      return '自动刷新秒数必须为 0（关闭）或 10 ~ 300 之间的整数';
    }
    if (isNaN(payload.min_sample_count) || payload.min_sample_count < 1 || payload.min_sample_count > 1000) {
      return '最小样本数必须在 1 ~ 1000 之间';
    }
    var th = payload.thresholds || {};
    if (isNaN(th.ttft_p95_good_ms) || th.ttft_p95_good_ms < 100 || th.ttft_p95_good_ms > 60000) {
      return 'TTFT P95 良好上限需在 100 ~ 60000 ms 之间';
    }
    if (isNaN(th.ttft_p95_warn_ms) || th.ttft_p95_warn_ms < 200 || th.ttft_p95_warn_ms > 120000) {
      return 'TTFT P95 异常下限需在 200 ~ 120000 ms 之间';
    }
    if (th.ttft_p95_good_ms >= th.ttft_p95_warn_ms) {
      return 'TTFT P95 良好上限必须小于异常下限';
    }
    if (isNaN(th.error_rate_good_pct) || th.error_rate_good_pct < 0 || th.error_rate_good_pct > 100) {
      return '错误率良好上限需在 0 ~ 100% 之间';
    }
    if (isNaN(th.error_rate_warn_pct) || th.error_rate_warn_pct < 0.1 || th.error_rate_warn_pct > 100) {
      return '错误率异常下限需在 0.1 ~ 100% 之间';
    }
    if (th.error_rate_good_pct >= th.error_rate_warn_pct) {
      return '错误率良好上限必须小于异常下限';
    }
    if (payload.scoring) {
      var scErr = validateScoringConfig(payload.scoring);
      if (scErr) return scErr;
    }
    return null;
  }

  function validateScoringConfig(sc) {
    if (!sc || typeof sc !== 'object') return null;
    var dims = normalizeDimensionsObj(sc.dimensions);
    var weights = sc.weights || DEFAULT_SCORING_CONFIG.weights;
    var enabledCount = 0;
    var activeWeightSum = 0;
    for (var i = 0; i < DIMENSION_DEFS.length; i++) {
      var dk = DIMENSION_DEFS[i].key;
      var wv = Number(weights[dk]);
      if (!isFinite(wv) || wv < 0 || wv > 1) {
        return '维度权重 (' + DIMENSION_DEFS[i].label + ') 需在 0 ~ 1 之间';
      }
      if (dims[dk]) {
        enabledCount++;
        activeWeightSum += wv;
      }
    }
    if (enabledCount < 1) {
      return '至少需要启用 1 个评分维度';
    }
    if (activeWeightSum < 0.01) {
      return '已启用维度的权重之和不能小于 0.01';
    }
    var rel = sc.reliability || DEFAULT_SCORING_CONFIG.reliability;
    for (var ri = 0; ri < RELIABILITY_WEIGHT_FIELDS.length; ri++) {
      var rf = RELIABILITY_WEIGHT_FIELDS[ri];
      var rwv = Number(rel[rf.key]);
      if (rel[rf.key] === '' || !isFinite(rwv) || rwv < 0 || rwv > 20) {
        return '错误扣分权重 (' + rf.label + ') 需在 0 ~ 20 之间（0 表示不扣分）';
      }
    }
    if (rel.recovered_failover_factor != null) {
      var rff = Number(rel.recovered_failover_factor);
      if (!isFinite(rff) || rff < 0 || rff > 1) {
        return '切流恢复折算系数需在 0 ~ 1 之间';
      }
    }
    var cr = sc.cache_rate || DEFAULT_SCORING_CONFIG.cache_rate;
    var crGood = Number(cr.good_pct);
    var crWarn = Number(cr.warn_pct);
    var crMinTok = Number(cr.min_input_tokens);
    var crMinReq = Number(cr.min_requests);
    if (!isFinite(crGood) || crGood <= 0 || crGood > 100) {
      return '缓存命中率优秀阈值 (good_pct) 需在 (0, 100]% 之间';
    }
    if (!isFinite(crWarn) || crWarn < 0 || crWarn >= crGood) {
      return '缓存命中率告警阈值 (warn_pct) 需在 [0, good_pct) 之间';
    }
    if (!isFinite(crMinTok) || crMinTok < 0 || crMinTok > 100000000) {
      return '缓存最小总输入 Token 门槛需在 0 ~ 100000000 之间';
    }
    if (!isFinite(crMinReq) || crMinReq < 1 || crMinReq > 1000) {
      return '缓存最小有效请求数需在 1 ~ 1000 之间';
    }
    var tps = sc.tps || DEFAULT_SCORING_CONFIG.tps;
    var tpsGood = Number(tps.good_tps);
    var tpsWarn = Number(tps.warn_tps);
    var tpsMaxPen = Number(tps.max_penalty);
    var tpsMinSamp = Number(tps.min_samples);
    if (!isFinite(tpsGood) || tpsGood <= 0 || tpsGood > 500) {
      return 'TPS 正常基线 (good_tps) 需在 (0, 500] 之间';
    }
    if (!isFinite(tpsWarn) || tpsWarn <= 0 || tpsWarn > tpsGood) {
      return 'TPS 扣分触发线 (warn_tps) 需大于 0 且不大于正常基线 (good_tps)';
    }
    if (!isFinite(tpsMaxPen) || tpsMaxPen < 0 || tpsMaxPen > 50) {
      return '低 TPS 最大扣分上限 (max_penalty) 需在 0 ~ 50 分之间';
    }
    if (!isFinite(tpsMinSamp) || tpsMinSamp < 1 || tpsMinSamp > 100) {
      return 'TPS 最少生效样本数 (min_samples) 需在 1 ~ 100 之间';
    }
    var ttftPen = sc.ttft_penalty || DEFAULT_SCORING_CONFIG.ttft_penalty;
    var tpWarn = Number(ttftPen.warn_ms);
    var tpMaxPen = Number(ttftPen.max_penalty);
    var tpMinSamp = Number(ttftPen.min_samples);
    if (!isFinite(tpWarn) || tpWarn < 2000 || tpWarn > 60000) {
      return '高 TTFT 强制扣分阈值 (warn_ms) 需在 2000 ~ 60000 ms 之间';
    }
    if (!isFinite(tpMaxPen) || tpMaxPen < 0 || tpMaxPen > 60) {
      return '高 TTFT 最大扣分上限 (max_penalty) 需在 0 ~ 60 分之间';
    }
    if (!isFinite(tpMinSamp) || tpMinSamp < 1 || tpMinSamp > 100) {
      return '高 TTFT 扣分最少样本数 (min_samples) 需在 1 ~ 100 之间';
    }
    var c = sc.curve || {};
    if (isNaN(c.priority_min) || c.priority_min < 1 || c.priority_min > 999) {
      return '最高优先级 (priority_min) 需在 1 ~ 999 之间';
    }
    if (isNaN(c.priority_max) || c.priority_max < 2 || c.priority_max > 1000) {
      return '最低优先级 (priority_max) 需在 2 ~ 1000 之间';
    }
    if (c.priority_min >= c.priority_max) {
      return 'priority_min 必须小于 priority_max';
    }
    if (isNaN(c.head_score_threshold) || c.head_score_threshold <= 0 || c.head_score_threshold >= 100) {
      return '头部切分阈值需在 (0, 100) 之间';
    }
    if (isNaN(c.head_priority_ceil) || c.head_priority_ceil <= c.priority_min || c.head_priority_ceil >= c.priority_max) {
      return '头部优先级上界需严格在 priority_min 与 priority_max 之间';
    }
    if (isNaN(c.tail_steepness) || c.tail_steepness < 1.0 || c.tail_steepness > 5.0) {
      return '尾部陡峭指数 γ 需在 1.0 ~ 5.0 之间';
    }
    if (c.head_bucket_mode !== 'tiered' && c.head_bucket_mode !== 'continuous') {
      return '头部映射模式必须为 tiered 或 continuous';
    }
    var h = sc.hysteresis || {};
    if (isNaN(h.cooldown_seconds) || h.cooldown_seconds < 0 || h.cooldown_seconds > 86400) {
      return '变更冷却时间需在 0 ~ 86400 秒之间';
    }
    if (isNaN(h.max_step_up) || h.max_step_up < 1 || h.max_step_up > 1000) {
      return '单次最大提权步长需在 1 ~ 1000 之间';
    }
    var as = sc.anti_starvation || {};
    if (isNaN(as.probe_priority) || as.probe_priority < c.priority_min || as.probe_priority > c.priority_max) {
      return '反饥饿探测优先级需在 [' + c.priority_min + ', ' + c.priority_max + '] 之间';
    }
    var algVer = (sc.algorithm_version || 'v2').toLowerCase();
    if (algVer !== 'v1' && algVer !== 'v2') {
      return '调度算法版本必须为 v1 或 v2';
    }
    if (sc.v2 && typeof sc.v2 === 'object') {
      var v2 = sc.v2;
      var vt = v2.tiers || DEFAULT_SCORING_CONFIG.v2.tiers;
      var tKeys = ['primary', 'secondary', 'standby', 'degraded', 'quarantine', 'dead'];
      var prevP = 0;
      for (var ti = 0; ti < tKeys.length; ti++) {
        var pv = Number(vt[tKeys[ti]]);
        if (!isFinite(pv) || pv < 1 || pv > 1000) {
          return 'v2 离散档位优先级 (' + tKeys[ti] + ') 需在 1 ~ 1000 之间';
        }
        if (pv <= prevP) {
          return 'v2 离散档位优先级必须严格递增 (T1 < T2 < T3 < T4 < T5 < T6)';
        }
        prevP = pv;
      }
      if (!isFinite(Number(v2.head_gap_points)) || Number(v2.head_gap_points) < 1 || Number(v2.head_gap_points) > 25) {
        return '组内头部聚簇分差 (head_gap_points) 需在 1 ~ 25 之间';
      }
      if (!isFinite(Number(v2.head_min_score)) || Number(v2.head_min_score) < 50 || Number(v2.head_min_score) > 98) {
        return '头部主力门槛分 (head_min_score) 需在 50 ~ 98 之间';
      }
      if (!isFinite(Number(v2.min_proven_samples)) || Number(v2.min_proven_samples) < 1 || Number(v2.min_proven_samples) > 100) {
        return '主力最少有效样本数 (min_proven_samples) 需在 1 ~ 100 之间';
      }
      if (!isFinite(Number(v2.tier_hysteresis_margin)) || Number(v2.tier_hysteresis_margin) < 0 || Number(v2.tier_hysteresis_margin) > 15) {
        return '跨档滞回余量 (tier_hysteresis_margin) 需在 0 ~ 15 之间';
      }
      if (!isFinite(Number(v2.demote_confirm_ticks)) || Number(v2.demote_confirm_ticks) < 1 || Number(v2.demote_confirm_ticks) > 20) {
        return '降级确认周期 (demote_confirm_ticks) 需在 1 ~ 20 之间';
      }
      if (!isFinite(Number(v2.promote_confirm_ticks)) || Number(v2.promote_confirm_ticks) < 1 || Number(v2.promote_confirm_ticks) > 30) {
        return '升级确认周期 (promote_confirm_ticks) 需在 1 ~ 30 之间';
      }
      if (!isFinite(Number(v2.min_hold_seconds)) || Number(v2.min_hold_seconds) < 0 || Number(v2.min_hold_seconds) > 86400) {
        return '最小稳定保持时间 (min_hold_seconds) 需在 0 ~ 86400 秒之间';
      }
      if (!isFinite(Number(v2.quarantine_wait_minutes)) || Number(v2.quarantine_wait_minutes) < 5 || Number(v2.quarantine_wait_minutes) > 1440) {
        return '隔离冷却等待期 (quarantine_wait_minutes) 需在 5 ~ 1440 分钟之间';
      }
      if (!isFinite(Number(v2.canary_duration_minutes)) || Number(v2.canary_duration_minutes) < 5 || Number(v2.canary_duration_minutes) > 120) {
        return '金丝雀探活窗口 (canary_duration_minutes) 需在 5 ~ 120 分钟之间';
      }
      if (!isFinite(Number(v2.max_canaries_per_group)) || Number(v2.max_canaries_per_group) < 1 || Number(v2.max_canaries_per_group) > 5) {
        return '每组同时金丝雀上限 (max_canaries_per_group) 需在 1 ~ 5 之间';
      }
      if (v2.ttft_circuit_break_avg_ms != null && v2.ttft_circuit_break_avg_ms !== 0) {
        if (!isFinite(Number(v2.ttft_circuit_break_avg_ms)) || Number(v2.ttft_circuit_break_avg_ms) < 3000 || Number(v2.ttft_circuit_break_avg_ms) > 120000) {
          return '高 TTFT 均值熔断阈值 (ttft_circuit_break_avg_ms) 需在 3000 ~ 120000 ms 之间';
        }
      }
      if (v2.ttft_circuit_break_min_samples != null && v2.ttft_circuit_break_min_samples !== 0) {
        if (!isFinite(Number(v2.ttft_circuit_break_min_samples)) || Number(v2.ttft_circuit_break_min_samples) < 2 || Number(v2.ttft_circuit_break_min_samples) > 100) {
          return '高 TTFT 熔断最小样本数 (ttft_circuit_break_min_samples) 需在 2 ~ 100 之间';
        }
      }
      if (v2.ttft_circuit_break_min_slow_count != null && v2.ttft_circuit_break_min_slow_count !== 0) {
        if (!isFinite(Number(v2.ttft_circuit_break_min_slow_count)) || Number(v2.ttft_circuit_break_min_slow_count) < 1 || Number(v2.ttft_circuit_break_min_slow_count) > 50) {
          return '高 TTFT 熔断最少慢请求数 (ttft_circuit_break_min_slow_count) 需在 1 ~ 50 之间';
        }
        if (v2.ttft_circuit_break_min_samples != null && Number(v2.ttft_circuit_break_min_samples) > 0 && Number(v2.ttft_circuit_break_min_slow_count) > Number(v2.ttft_circuit_break_min_samples)) {
          return '最少慢请求数 (ttft_circuit_break_min_slow_count) 不能大于最小触发样本数';
        }
      }
      if (v2.ttft_circuit_break_min_span_seconds != null && v2.ttft_circuit_break_min_span_seconds !== 0) {
        if (!isFinite(Number(v2.ttft_circuit_break_min_span_seconds)) || Number(v2.ttft_circuit_break_min_span_seconds) < 30 || Number(v2.ttft_circuit_break_min_span_seconds) > 900) {
          return '高 TTFT 熔断慢请求最小跨度 (ttft_circuit_break_min_span_seconds) 需在 30 ~ 900 秒之间';
        }
      }
      if (v2.ttft_circuit_break_confirm_ticks != null && v2.ttft_circuit_break_confirm_ticks !== 0) {
        if (!isFinite(Number(v2.ttft_circuit_break_confirm_ticks)) || Number(v2.ttft_circuit_break_confirm_ticks) < 1 || Number(v2.ttft_circuit_break_confirm_ticks) > 20) {
          return '高 TTFT 熔断连续确认周期 (ttft_circuit_break_confirm_ticks) 需在 1 ~ 20 之间';
        }
      }
      if (v2.ttft_circuit_break_max_group_disable_pct != null && v2.ttft_circuit_break_max_group_disable_pct !== 0) {
        if (!isFinite(Number(v2.ttft_circuit_break_max_group_disable_pct)) || Number(v2.ttft_circuit_break_max_group_disable_pct) < 10 || Number(v2.ttft_circuit_break_max_group_disable_pct) > 80) {
          return '同组最大熔断禁用比例 (ttft_circuit_break_max_group_disable_pct) 需在 10 ~ 80% 之间';
        }
      }
      if (v2.ttft_circuit_break_minutes != null && v2.ttft_circuit_break_minutes !== 0) {
        if (!isFinite(Number(v2.ttft_circuit_break_minutes)) || Number(v2.ttft_circuit_break_minutes) < 5 || Number(v2.ttft_circuit_break_minutes) > 1440) {
          return '高 TTFT 熔断隔离时长 (ttft_circuit_break_minutes) 需在 5 ~ 1440 分钟之间';
        }
      }
      if (v2.explore_duration_minutes != null && v2.explore_duration_minutes !== 0) {
        if (!isFinite(Number(v2.explore_duration_minutes)) || Number(v2.explore_duration_minutes) < 2 || Number(v2.explore_duration_minutes) > 60) {
          return '冷启动探索窗口 (explore_duration_minutes) 需在 2 ~ 60 分钟之间';
        }
      }
      if (v2.explore_cooldown_minutes != null && v2.explore_cooldown_minutes !== 0) {
        if (!isFinite(Number(v2.explore_cooldown_minutes)) || Number(v2.explore_cooldown_minutes) < 10 || Number(v2.explore_cooldown_minutes) > 1440) {
          return '冷启动探索冷却期 (explore_cooldown_minutes) 需在 10 ~ 1440 分钟之间';
        }
      }
      if (v2.explore_min_samples != null && v2.explore_min_samples !== 0) {
        if (!isFinite(Number(v2.explore_min_samples)) || Number(v2.explore_min_samples) < 1 || Number(v2.explore_min_samples) > 20) {
          return '冷启动探索目标样本数 (explore_min_samples) 需在 1 ~ 20 之间';
        }
      }
    }
    return null;
  }

  function getV2TierMeta(tier) {
    switch (String(tier || '').toUpperCase()) {
      case 'T1': return { code: 'T1', label: 'T1 主力', cls: 's2p-aq-v2-tier-t1' };
      case 'T2': return { code: 'T2', label: 'T2 备选', cls: 's2p-aq-v2-tier-t2' };
      case 'T3': return { code: 'T3', label: 'T3 候补', cls: 's2p-aq-v2-tier-t3' };
      case 'T4': return { code: 'T4', label: 'T4 降级', cls: 's2p-aq-v2-tier-t4' };
      case 'T5': return { code: 'T5', label: 'T5 隔离', cls: 's2p-aq-v2-tier-t5' };
      case 'T6': return { code: 'T6', label: 'T6 熔断', cls: 's2p-aq-v2-tier-t6' };
      default: return null;
    }
  }

  function getV2HealthStateMeta(hs) {
    switch (String(hs || '').toUpperCase()) {
      case 'HEALTHY': return { label: '健康', cls: 's2p-aq-v2-hs-healthy' };
      case 'IDLE': return { label: '空闲', cls: 's2p-aq-v2-hs-idle' };
      case 'DEGRADED': return { label: '降级', cls: 's2p-aq-v2-hs-degraded' };
      case 'QUARANTINED': return { label: '隔离', cls: 's2p-aq-v2-hs-quarantined' };
      case 'DEAD': return { label: '熔断', cls: 's2p-aq-v2-hs-dead' };
      default: return null;
    }
  }

  function formatLatencySource(src) {
    switch (src) {
      case 'scheduled_test': return '定时测速';
      case 'manual_sample': return '手动探针';
      case 'duration_proxy': return '耗时估算';
      case 'ttft_proxy': return 'TTFT 估算';
      case 'none':
      default: return '无测速';
    }
  }

  function formatHysteresisStatus(st, cooldownSec, dwellProgress) {
    switch (st) {
      case 'insufficient_data':
        return { label: '缺信号跳过', cls: 's2p-aq-chip-missing' };
      case 'pinned':
        return { label: '已固定', cls: 's2p-aq-chip-other' };
      case 'dwell_confirming':
        return { label: '确认中' + (dwellProgress ? ' ' + dwellProgress : ''), cls: 's2p-aq-chip-dwell' };
      case 'canary_probing':
        return { label: '金丝雀探活', cls: 's2p-aq-chip-canary' };
      case 'cooldown':
        return { label: '冷却中' + (cooldownSec > 0 ? ' ' + Math.ceil(cooldownSec / 60) + 'm' : ''), cls: 's2p-aq-chip-429' };
      case 'pending_change':
        return { label: '待变更', cls: 's2p-aq-chip-promote' };
      case 'emergency_bypass':
        return { label: '紧急降权', cls: 's2p-aq-chip-auth' };
      case 'circuit_broken':
        return { label: 'TTFT熔断' + (cooldownSec > 0 ? ' ' + Math.ceil(cooldownSec / 60) + 'm' : ''), cls: 's2p-aq-chip-auth' };
      case 'starvation_probe':
        return { label: '反饥饿探测', cls: 's2p-aq-chip-timeout' };
      case 'deadband':
        return { label: '死区保持', cls: 's2p-aq-chip-other' };
      case 'stable':
      default:
        return { label: '稳定', cls: 's2p-aq-chip-other' };
    }
  }

  function getRechargeTierMeta(tier) {
    switch (tier) {
      case 'strong_topup':
        return { label: '强烈推荐加仓', short: '强烈推荐加仓', cls: 's2p-aq-tier-strong' };
      case 'maintain':
        return { label: '正常维持', short: '正常维持', cls: 's2p-aq-tier-maintain' };
      case 'reduce_observe':
        return { label: '降额观察', short: '降额观察', cls: 's2p-aq-tier-observe' };
      case 'stop_topup':
        return { label: '建议停充', short: '建议停充', cls: 's2p-aq-tier-stop' };
      case 'excluded_disabled':
        return { label: '已停用不参评', short: '已停用', cls: 's2p-aq-tier-insuff' };
      case 'insufficient_data':
      default:
        return { label: '样本不足暂不评估', short: '样本不足', cls: 's2p-aq-tier-insuff' };
    }
  }

  function formatPriorityProjHtml(curr, proj, delta) {
    if (proj === null || proj === undefined) return '';
    var d = delta != null ? delta : (curr != null ? proj - curr : 0);
    if (curr === null || curr === undefined || d === 0) {
      return '<span class="s2p-aq-prio-same">P' + escapeHtml(proj) + '</span>';
    }
    if (d < 0) {
      return '<span class="s2p-aq-prio-promote">P' + escapeHtml(curr) + '→P' + escapeHtml(proj) + ' ↑</span>';
    }
    var cls = d >= 100 ? 's2p-aq-prio-demote-hard' : 's2p-aq-prio-demote';
    return '<span class="' + cls + '">P' + escapeHtml(curr) + '→P' + escapeHtml(proj) + ' ↓</span>';
  }

  function getScoreColor(score) {
    if (score === null || score === undefined || !isFinite(score)) return '#94a3b8';
    if (score >= 80) return '#10b981';
    if (score >= 60) return '#f59e0b';
    return '#ef4444';
  }

  function parsePinnedIds(str) {
    if (!str) return [];
    var parts = String(str).split(/[\s,，;；]+/);
    var seen = Object.create(null);
    var out = [];
    for (var i = 0; i < parts.length; i++) {
      var n = parseInt(parts[i], 10);
      if (n > 0 && !seen[n]) {
        seen[n] = true;
        out.push(n);
      }
    }
    out.sort(function (a, b) { return a - b; });
    return out;
  }

  function formatPinnedIds(arr) {
    if (!Array.isArray(arr) || arr.length === 0) return '';
    return arr.join(', ');
  }

  function computeLocalCurvePoints(curve) {
    var pMin = Math.max(1, Number(curve.priority_min) || 1);
    var pMax = Math.max(pMin + 1, Number(curve.priority_max) || 1000);
    var sHead = Math.max(1, Math.min(99, Number(curve.head_score_threshold) || 80));
    var pHead = Math.max(pMin + 1, Math.min(pMax - 1, Number(curve.head_priority_ceil) || 20));
    var headExp = Math.max(0.5, Math.min(4.0, Number(curve.head_exponent) || 1.6));
    var gamma = Math.max(1.0, Math.min(5.0, Number(curve.tail_steepness) || 2.4));
    var tiered = curve.head_bucket_mode === 'tiered';
    var tiers = Array.isArray(curve.head_tiers) ? curve.head_tiers.slice().sort(function (a, b) { return b.min_score - a.min_score; }) : [];
    var pts = [];
    for (var s = 0; s <= 100; s += 2) {
      var rawP;
      if (s >= sHead) {
        rawP = pMin + (pHead - pMin) * Math.pow((100 - s) / Math.max(1, 100 - sHead), headExp);
      } else {
        rawP = pHead + (pMax - pHead) * (1 - Math.pow(s / Math.max(1, sHead), gamma));
      }
      var contP = Math.max(pMin, Math.min(pMax, Math.round(rawP)));
      var finalP = contP;
      if (tiered && s >= sHead && tiers.length > 0) {
        for (var t = 0; t < tiers.length; t++) {
          if (s >= tiers[t].min_score) {
            finalP = Math.max(pMin, Math.min(pMax, Math.round(tiers[t].priority)));
            break;
          }
        }
      }
      pts.push({ score: s, priority: finalP, continuous_priority: contP });
    }
    return pts;
  }

  function computeLocalV2CurvePoints(v2Cfg) {
    var v2 = v2Cfg || DEFAULT_SCORING_CONFIG.v2;
    var t = (v2 && v2.tiers) ? v2.tiers : DEFAULT_SCORING_CONFIG.v2.tiers;
    var headMin = Math.max(50, Math.min(95, Number(v2.head_min_score) || 60));
    var t3Ref = Math.max(40, headMin);
    var t1Ref = Math.min(95, Math.max(t3Ref + 20, 80));
    var t2Ref = Math.min(t1Ref - 5, Math.max(t3Ref + 10, 70));
    var pts = [];
    for (var s = 0; s <= 100; s += 2) {
      var p;
      if (s >= t1Ref) p = Number(t.primary) || 1;
      else if (s >= t2Ref) p = Number(t.secondary) || 10;
      else if (s >= t3Ref) p = Number(t.standby) || 50;
      else if (s >= 20) p = Number(t.degraded) || 200;
      else if (s >= 10) p = Number(t.quarantine) || 600;
      else p = Number(t.dead) || 950;
      pts.push({ score: s, priority: p, continuous_priority: p });
    }
    return pts;
  }

  function navigateToRoute(path, hash) {
    clearPendingNavigation();
    var navEpoch = navigationEpoch;
    if (path === HOST_DOM.routes.settings && hash === SETTINGS_HASH) {
      pendingAutoOpenSettingsTab = true;
    }
    var links = document.querySelectorAll(HOST_DOM.navLinkSelector(path));
    for (var i = 0; i < links.length; i++) {
      var a = links[i];
      if (!a.closest('[data-s2p-plugin]')) {
        a.click();
        if (hash && navEpoch === navigationEpoch) {
          navigateHashTimer = window.setTimeout(function () {
            navigateHashTimer = null;
            if (navEpoch !== navigationEpoch) return;
            if (window.location.pathname.indexOf(path) === 0 && window.location.hash !== hash) {
              try {
                window.history.replaceState(window.history.state, '', window.location.pathname + window.location.search + hash);
              } catch (_) {}
            }
          }, 120);
        }
        return;
      }
    }
    window.location.assign(path + (hash || ''));
  }

  /* ========================================================================
     2. Plugin Instance Implementation
     ======================================================================== */

  function createAccountQualityPlugin() {
    var state = {
      mounted: false,
      config: cloneDefaultConfig(),
      configLoaded: false,
      window: '1h',
      includeRecovered: true,
      focusGrade: null, // null | 'unhealthy' | 'degraded' | 'healthy' | 'other'
      thresholds: {
        min_sample_count: DEFAULT_CONFIG.min_sample_count,
        auth_error_immediate_unhealthy: DEFAULT_CONFIG.auth_error_immediate_unhealthy,
        ttft_p95_good_ms: DEFAULT_CONFIG.thresholds.ttft_p95_good_ms,
        ttft_p95_warn_ms: DEFAULT_CONFIG.thresholds.ttft_p95_warn_ms,
        error_rate_good_pct: DEFAULT_CONFIG.thresholds.error_rate_good_pct,
        error_rate_warn_pct: DEFAULT_CONFIG.thresholds.error_rate_warn_pct,
        cache_rate_good_pct: DEFAULT_SCORING_CONFIG.cache_rate.good_pct,
        cache_rate_warn_pct: DEFAULT_SCORING_CONFIG.cache_rate.warn_pct,
        cache_rate_min_input_tokens: DEFAULT_SCORING_CONFIG.cache_rate.min_input_tokens
      },
      batchThresholds: null,
      dataCompleteness: { ops_monitoring_enabled: true, warning: '' },
      generatedAt: null,
      metricsCache: new Map(),
      failedIds: new Map(),
      inFlightIds: new Map(),
      accountNames: new Map(),
      cacheEpoch: 0,
      batchSeq: 0,
      batchBarrierSeq: 0,
      lastSuccessBatchSeq: 0,
      lastSummaryKey: '',
      visibleIds: [],
      isFetching: false,
      authPaused: false,
      lastError: null,
      backoffActive: false,
      nextRefreshAt: 0,

      // R5 Runtime Diagnostics state (/admin/accounts toolbar pill + popover)
      diagnostics: null,
      diagnosticsError: null,
      diagnosticsUpdatedAt: 0,
      diagLastFetchAt: 0,
      diagReqSeq: 0,
      diagController: null,
      diagLoading: false,
      diagPopoverOpen: false,
      diagPopoverEl: null,

      // DOM refs
      toolbarEl: null,
      portalEl: null,
      tooltipEl: null,
      popoverEl: null,
      drawerEl: null,
      modalEl: null,
      styleLinkEl: null,

      // UI overlay states
      popoverOpen: false,
      popoverTab: 'severity', // 'severity' | 'ttft' | 'cache'
      popoverCacheOrder: 'asc', // 'asc' | 'desc'
      popoverTpsOrder: 'asc',   // 'asc' (slowest first) | 'desc'
      intervention: null,
      drawerAudit: null,
      detailSeq: 0,
      drawerAccountId: null,
      drawerData: null,
      drawerLoading: false,
      drawerError: null,
      drawerChartMode: 'dual', // 'dual' | 'requests' | 'ttft' | 'cache'
      modalOpen: false,

      // Handles & listeners
      observer: null,
      rafId: null,
      fetchTimer: null,
      tickTimer: null,
      tooltipShowTimer: null,
      tooltipHideTimer: null,
      rowFlashTimer: null,
      tooltipTarget: null,
      configController: null,
      batchControllers: [],
      detailController: null
    };

    /* -------------------- Stylesheet Management -------------------- */

    function ensureStylesheet() {
      var existing = document.querySelector(HOST_DOM.stylesheetSelector(PLUGIN_ID));
      if (existing) {
        if (existing.getAttribute('data-s2p-plugin') === PLUGIN_ID) {
          state.styleLinkEl = existing;
        }
        return;
      }
      var link = document.createElement('link');
      link.rel = 'stylesheet';
      link.href = SCRIPT_CSS_URL;
      link.setAttribute('data-s2p-plugin', PLUGIN_ID);
      document.head.appendChild(link);
      state.styleLinkEl = link;
    }

    function removeProxyStylesheet() {
      var proxyLinks = document.querySelectorAll(HOST_DOM.proxyCssSelector(PLUGIN_ID));
      for (var i = 0; i < proxyLinks.length; i++) {
        proxyLinks[i].remove();
      }
    }

    function teardownPermanent() {
      if (window.__SUB2API_PLUGINS__ && typeof window.__SUB2API_PLUGINS__.unmount === 'function') {
        window.__SUB2API_PLUGINS__.unmount(PLUGIN_ID);
      } else {
        unmount();
      }
      removeProxyStylesheet();
    }

    function handlePluginDisabledExit(source) {
      if (disabledExitHandled) return;
      disabledExitHandled = true;
      teardownPermanent();
      showPluginDisabledNotice(source || 'external');
    }

    /* -------------------- R5 Runtime Diagnostics & Warnings SSOT Helpers -------------------- */

    function isValidDiagnosticsPayload(data) {
      if (!data || typeof data !== 'object') return false;
      var hasValidStatus = data.status === 'ok' || data.status === 'degraded';
      var hasSubObj = !!(
        (data.scheduler && typeof data.scheduler === 'object') ||
        (data.persistence && typeof data.persistence === 'object') ||
        (data.database && typeof data.database === 'object') ||
        (data.alerting && typeof data.alerting === 'object')
      );
      return hasValidStatus && hasSubObj;
    }

    function mapSchedulerErrorCode(code) {
      var c = String(code || '').trim().toLowerCase();
      if (c === 'admin_credential_required') return '请在系统设置中配置有效的管理员 API Key';
      if (c === 'persistence_precheck_failed') return '写盘前健康检查未通过，已暂停自动写入，请排查磁盘与权限';
      if (c === 'persistence_save_failed') return '因写盘失败触发保护，请先排查磁盘与权限';
      if (c === 'state_load_degraded') return '本地状态文件读取异常，已暂停写盘防止覆盖历史状态';
      if (c === 'db_query_failed') return '只读库查询异常导致调度中断，请检查数据库连接与负载';
      if (c === 'db_query_timeout') return '只读库查询超时导致调度中断，请排查数据库负载';
      if (c === 'tick_timeout') return '单次调度执行超时，请检查上游响应延迟与数据库负载';
      if (c === 'upstream_auth_failed_401') return '上游 Sub2API 管理员凭证失效 (401)，请更新管理员 API Key';
      if (c === 'upstream_auth_failed_403') return '上游 Sub2API 管理员权限不足 (403)，请检查 API Key 权限';
      if (c === 'upstream_auth_failed_423') return '上游 Sub2API 处于合规确认锁定 (423)，请先完成主站合规确认';
      if (c === 'upstream_unreachable') return '无法连通上游 Sub2API 管理接口，请检查网络与上游服务状态';
      if (c === 'auto_apply_exec_error') return '自动调权执行存在部分失败，请查看变更审计明细与运行日志';
      return '调度连续执行失败，请检查 plugin-host 运行日志';
    }

    function mapPersistenceErrorCode(code) {
      var c = String(code || '').trim().toLowerCase();
      if (c === 'disk_full') return '磁盘空间不足';
      if (c === 'read_only_fs') return '文件系统处于只读状态';
      if (c === 'permission_denied') return '数据目录缺少写权限';
      if (c === 'too_many_open_files') return '文件句柄数达到上限';
      if (c === 'quota_exceeded') return '磁盘配额已耗尽';
      if (c === 'io_error') return '底层磁盘 I/O 错误';
      if (c === 'path_missing') return '数据目录或目标路径不存在';
      if (c === 'corrupt_state') return '状态文件内容损坏或格式异常';
      if (c === 'persistence_io_error') return '持久化写入异常';
      return '本地持久化读写异常';
    }

    function sanitizeWarningText(raw) {
      var s = String(raw || '').replace(/[\r\n]+/g, ' ').replace(/\s+/g, ' ').trim();
      if (!s) return '';
      var mSave = s.match(/^state_save_failed:([a-z0-9_]+)$/i);
      if (mSave) {
        return '状态文件落盘失败（' + mapPersistenceErrorCode(mSave[1]) + '），已自动进入落盘保护态';
      }
      var mAudit = s.match(/^audit_append_failed:([a-z0-9_]+)$/i);
      if (mAudit) {
        return '审计日志追加失败（' + mapPersistenceErrorCode(mAudit[1]) + '），已自动进入落盘保护态';
      }
      var mSg = s.match(/^safe_guard_blocked_circuit_break:(\d+)$/i);
      if (mSg) {
        return '落盘保护期间已拦截 ' + mSg[1] + ' 个新增自动熔断写入，待磁盘恢复后自动解除';
      }
      var mPin = s.match(/^pin_limit_reached:\s*pinned\s+(\d+),\s*skipped\s+(\d+)\s+of\s+(\d+)/i);
      if (mPin) {
        return '已达 500 个固定账号上限（已固定 ' + mPin[1] + ' 个，跳过 ' + mPin[2] + '/' + mPin[3] + ' 个），后台自动调权已暂停防止覆写';
      }
      // Strip absolute OS paths and stack trace fragments defensively
      s = s.replace(/(?:[A-Za-z]:\\|\/(?:data|var|etc|tmp|home|Users|usr|opt|root|proc|sys|dev|srv|mnt|app)\/)[^\s,;:'"()<>]*/g, '[已脱敏路径]');
      s = s.replace(/\bat\s+\S+\s+\([^)]+\)/g, '');
      if (s.length > 240) s = s.slice(0, 237) + '...';
      return s;
    }

    function renderResponseWarningsHtml(persistenceWarnings, guardrailWarnings) {
      var pList = [];
      if (Array.isArray(persistenceWarnings)) {
        for (var i = 0; i < persistenceWarnings.length; i++) {
          var pt = sanitizeWarningText(persistenceWarnings[i]);
          if (pt) pList.push(pt);
        }
      }
      var gList = [];
      if (Array.isArray(guardrailWarnings)) {
        for (var j = 0; j < guardrailWarnings.length; j++) {
          var gt = sanitizeWarningText(guardrailWarnings[j]);
          if (gt) gList.push(gt);
        }
      }
      if (pList.length === 0 && gList.length === 0) return '';

      var html = '<div class="s2p-aq-pw-stack" data-s2p-pw-stack="1">';
      if (pList.length > 0) {
        var pBody = pList.length === 1
          ? '<p class="s2p-aq-pw-text">' + escapeHtml(pList[0]) + '</p>'
          : '<ul class="s2p-aq-pw-list">' + pList.map(function (it) { return '<li>' + escapeHtml(it) + '</li>'; }).join('') + '</ul>';
        html +=
          '<div class="s2p-aq-pw-alert s2p-aq-pw-alert-crit" role="alert" data-s2p-pw-type="persistence">' +
            '<div class="s2p-aq-pw-title">⚠ 本地落盘警告 · 请尽快检查宿主机磁盘与写权限</div>' +
            pBody +
          '</div>';
      }
      if (gList.length > 0) {
        var gBody = gList.length === 1
          ? '<p class="s2p-aq-pw-text">' + escapeHtml(gList[0]) + '</p>'
          : '<ul class="s2p-aq-pw-list">' + gList.map(function (it) { return '<li>' + escapeHtml(it) + '</li>'; }).join('') + '</ul>';
        html +=
          '<div class="s2p-aq-pw-alert s2p-aq-pw-alert-warn" role="status" data-s2p-pw-type="guardrail">' +
            '<div class="s2p-aq-pw-title">⚠ 保护护栏提醒</div>' +
            gBody +
          '</div>';
      }
      html += '</div>';
      return html;
    }

    function evaluateDiagnosticsSummary(diag) {
      if (!isValidDiagnosticsPayload(diag)) return null;
      var sc = (diag.scheduler && typeof diag.scheduler === 'object') ? diag.scheduler : {};
      var pe = (diag.persistence && typeof diag.persistence === 'object') ? diag.persistence : {};
      var db = (diag.database && typeof diag.database === 'object') ? diag.database : {};
      var al = (diag.alerting && typeof diag.alerting === 'object') ? diag.alerting : {};

      var pluginDisabled = sc.plugin_enabled === false;
      var safeGuard = pe.safe_guard_active === true;
      var persistErr = pe.state_healthy === false || pe.audit_healthy === false || pe.state_load_degraded === true;
      var dbErr = db.status === 'error';
      var schedFails = Number(sc.consecutive_failures) || 0;
      var schedMissingCred = sc.mode === 'auto' && sc.auto_apply_ready === false;
      var dbTimeouts = Number(db.timeouts_1h) || 0;
      var alertDelivFail = Number(al.delivery_failures_24h) || 0;
      var alertDropped = Number(al.queue_dropped_total) || 0;

      var isCrit = !pluginDisabled && (safeGuard || persistErr || dbErr);
      var isWarn = !pluginDisabled && !isCrit && (
        schedFails > 0 ||
        schedMissingCred ||
        dbTimeouts > 0 ||
        alertDelivFail > 0 ||
        alertDropped > 0 ||
        diag.status === 'degraded'
      );
      var isHealthy = !pluginDisabled && !isCrit && !isWarn && diag.status === 'ok';

      var pill = null;
      if (!pluginDisabled) {
        if (safeGuard) {
          pill = { level: 'crit', text: '落盘保护中', ariaLabel: '系统运行严重异常：落盘保护中，点击查看诊断详情' };
        } else if (persistErr) {
          pill = { level: 'crit', text: '落盘异常', ariaLabel: '系统运行严重异常：本地持久化写盘异常，点击查看诊断详情' };
        } else if (dbErr) {
          pill = { level: 'crit', text: '只读库异常', ariaLabel: '系统运行严重异常：只读数据库连接异常，点击查看诊断详情' };
        } else if (schedFails > 0) {
          var failBadgeNum = schedFails > 99 ? '99+' : String(schedFails);
          pill = { level: 'warn', text: '调度异常 ×' + failBadgeNum, ariaLabel: '系统运行降级：调度连续失败 ' + schedFails + ' 次，点击查看诊断详情' };
        } else if (dbTimeouts > 0) {
          pill = { level: 'warn', text: '查询超时', ariaLabel: '系统运行降级：近 1 小时存在只读库查询超时，点击查看诊断详情' };
        } else if (alertDelivFail > 0 || alertDropped > 0) {
          pill = { level: 'warn', text: '告警投递异常', ariaLabel: '系统运行降级：主动告警存在投递失败或丢弃，点击查看诊断详情' };
        } else if (isWarn) {
          pill = { level: 'warn', text: '运行降级', ariaLabel: '系统运行降级，点击查看诊断详情' };
        }
      }

      var subtags = [];
      if (!pluginDisabled) {
        if (safeGuard) subtags.push({ level: 'crit', text: '落盘保护' });
        else if (persistErr) subtags.push({ level: 'crit', text: '落盘异常' });
        if (dbErr) subtags.push({ level: 'crit', text: '只读库异常' });
        else if (dbTimeouts > 0) subtags.push({ level: 'warn', text: '查询超时' });
        if (schedFails > 0) {
          subtags.push({ level: 'warn', text: '调度异常 ×' + (schedFails > 99 ? '99+' : String(schedFails)) });
        } else if (schedMissingCred) {
          subtags.push({ level: 'warn', text: '未配管理员Key' });
        }
        if (alertDelivFail > 0 || alertDropped > 0) {
          subtags.push({ level: 'warn', text: '告警投递异常' });
        }
      }

      return {
        pluginDisabled: pluginDisabled,
        safeGuard: safeGuard,
        persistErr: persistErr,
        dbErr: dbErr,
        schedFails: schedFails,
        schedMissingCred: schedMissingCred,
        dbTimeouts: dbTimeouts,
        alertDelivFail: alertDelivFail,
        alertDropped: alertDropped,
        isCrit: isCrit,
        isWarn: isWarn,
        isHealthy: isHealthy,
        pill: pill,
        subtags: subtags,
        sc: sc,
        pe: pe,
        db: db,
        al: al
      };
    }

    function formatClockHms(tsMs) {
      var d = tsMs ? new Date(tsMs) : new Date();
      if (isNaN(d.getTime())) return '—';
      return pad2(d.getHours()) + ':' + pad2(d.getMinutes()) + ':' + pad2(d.getSeconds());
    }

    /* -------------------- Auth & API Client -------------------- */

    function getAuthHeaders(hasBody) {
      var headers = { Accept: 'application/json' };
      if (hasBody) headers['Content-Type'] = 'application/json';
      var token = readStorage(HOST_DOM.auth.tokenStorageKey);
      if (token) headers.Authorization = 'Bearer ' + token;
      return headers;
    }

    function apiFetchRaw(fullUrl, opts) {
      opts = opts || {};
      var fetchOpts = {
        method: opts.method || 'GET',
        headers: opts.noAuth ? { Accept: 'application/json' } : getAuthHeaders(!!opts.body),
        credentials: 'same-origin'
      };
      if (opts.body !== undefined) {
        fetchOpts.body = typeof opts.body === 'string' ? opts.body : JSON.stringify(opts.body);
      }

      var timeoutMs = typeof opts.timeoutMs === 'number' ? opts.timeoutMs : 15000;
      var internalCtrl = (timeoutMs > 0 && typeof AbortController !== 'undefined') ? new AbortController() : null;
      var timeoutId = null;
      var timedOut = false;
      var extSignal = opts.signal;
      var onExtAbort = null;

      if (internalCtrl) {
        fetchOpts.signal = internalCtrl.signal;
        if (extSignal) {
          if (extSignal.aborted) {
            try { internalCtrl.abort(); } catch (_) {}
          } else {
            onExtAbort = function () {
              try { internalCtrl.abort(); } catch (_) {}
              cleanupSignal();
            };
            extSignal.addEventListener('abort', onExtAbort, { once: true });
          }
        }
        timeoutId = window.setTimeout(function () {
          timedOut = true;
          try { internalCtrl.abort(); } catch (_) {}
        }, timeoutMs);
      } else if (extSignal) {
        fetchOpts.signal = extSignal;
      }

      function cleanupSignal() {
        if (timeoutId) {
          window.clearTimeout(timeoutId);
          timeoutId = null;
        }
        if (extSignal && onExtAbort) {
          extSignal.removeEventListener('abort', onExtAbort);
          onExtAbort = null;
        }
      }

      return window.fetch(fullUrl, fetchOpts).then(function (res) {
        if (res.status === 404) {
          var read404 = typeof res.text === 'function' ? res.text() : Promise.resolve('');
          return read404.then(function (txt404) {
            var parsed404 = null;
            if (txt404) {
              try { parsed404 = JSON.parse(txt404); } catch (_) { parsed404 = null; }
            }
            var isDisabled404 = !!(parsed404 && parsed404.reason === 'PLUGIN_DISABLED');
            var hasExplicitBusinessReason = !!(parsed404 && typeof parsed404.reason === 'string' && parsed404.reason && parsed404.reason !== 'PLUGIN_DISABLED');
            if (isDisabled404 || (!opts.ignore404 && !hasExplicitBusinessReason)) {
              handlePluginDisabledExit('external');
              var err404 = new Error((parsed404 && parsed404.message) ? parsed404.message : 'PLUGIN_DISABLED');
              err404.code = 404;
              err404.reason = isDisabled404 ? 'PLUGIN_DISABLED' : ((parsed404 && parsed404.reason) || 'PLUGIN_DISABLED');
              throw err404;
            }
            var msg404 = (parsed404 && parsed404.message) ? parsed404.message : 'HTTP 404';
            var errNormal404 = new Error(msg404);
            errNormal404.code = 404;
            if (parsed404 && typeof parsed404 === 'object') {
              if (parsed404.reason) errNormal404.reason = parsed404.reason;
              if ('data' in parsed404) errNormal404.data = parsed404.data;
            }
            throw errNormal404;
          });
        }
        if ((res.status === 401 || res.status === 403) && !opts.noAuth && !opts.ignoreAuthError) {
          state.authPaused = true;
          stopCountdownTimer();
          var errAuth = new Error('AUTH_REQUIRED');
          errAuth.code = res.status;
          throw errAuth;
        }
        return res.text().then(function (text) {
          var parsed = null;
          if (text) {
            try {
              parsed = JSON.parse(text);
            } catch (_) {
              parsed = null;
            }
          }
          if (!res.ok) {
            var msg = (parsed && parsed.message) ? parsed.message : ('HTTP ' + res.status);
            var errHttp = new Error(msg);
            errHttp.code = res.status;
            if (parsed && typeof parsed === 'object') {
              if (parsed.reason) errHttp.reason = parsed.reason;
              if ('data' in parsed) errHttp.data = parsed.data;
            }
            throw errHttp;
          }
          if (parsed && typeof parsed === 'object' && 'data' in parsed) {
            if (typeof parsed.code === 'number' && parsed.code !== 0) {
              var errBiz = new Error(parsed.message || 'API error');
              errBiz.code = parsed.code;
              errBiz.reason = parsed.reason;
              errBiz.data = parsed.data;
              throw errBiz;
            }
            return parsed.data;
          }
          return parsed;
        });
      }).catch(function (err) {
        if (timedOut) {
          var errTimeout = new Error('REQUEST_TIMEOUT');
          errTimeout.code = 'TIMEOUT';
          errTimeout.isTimeout = true;
          throw errTimeout;
        }
        throw err;
      }).then(function (val) {
        cleanupSignal();
        return val;
      }, function (err) {
        cleanupSignal();
        throw err;
      });
    }

    function apiFetch(path, opts) {
      return apiFetchRaw(API_BASE + path, opts);
    }

    function parseSafeExportFilename(contentDisposition, fallbackName) {
      var fallback = String(fallbackName || 'sub2api-finops-export.csv')
        .replace(/[^A-Za-z0-9._-]/g, '_')
        .slice(0, 120) || 'sub2api-finops-export.csv';
      if (!contentDisposition) return fallback;
      var raw = String(contentDisposition);
      var extracted = '';
      var starM = raw.match(/filename\*\s*=\s*UTF-8''([^;\r\n]+)/i);
      if (starM && starM[1]) {
        try {
          extracted = decodeURIComponent(starM[1].trim());
        } catch (_) {
          extracted = starM[1].trim();
        }
      }
      if (!extracted) {
        var plainM = raw.match(/filename\s*=\s*"([^"\r\n]+)"/i) || raw.match(/filename\s*=\s*([^;\r\n]+)/i);
        if (plainM && plainM[1]) extracted = plainM[1].trim();
      }
      if (!extracted) return fallback;
      extracted = extracted.replace(/[\x00-\x1f\x7f]/g, '');
      extracted = extracted.replace(/^.*[\/\\]/, '');
      extracted = extracted.replace(/\.\./g, '');
      extracted = extracted.replace(/[^A-Za-z0-9._-]/g, '_');
      if (!extracted || extracted === '.' || extracted === '..') return fallback;
      return extracted.slice(0, 120);
    }

    function apiFetchFinOpsBlob(path, opts) {
      opts = opts || {};
      var fullUrl = API_BASE + path;
      var headers = getAuthHeaders(false);
      headers.Accept = '*/*';
      var fetchOpts = {
        method: 'GET',
        headers: headers,
        credentials: 'same-origin'
      };

      var timeoutMs = typeof opts.timeoutMs === 'number' ? opts.timeoutMs : 30000;
      var internalCtrl = (timeoutMs > 0 && typeof AbortController !== 'undefined') ? new AbortController() : null;
      var timeoutId = null;
      var timedOut = false;
      var extSignal = opts.signal;
      var onExtAbort = null;

      if (internalCtrl) {
        fetchOpts.signal = internalCtrl.signal;
        if (extSignal) {
          if (extSignal.aborted) {
            try { internalCtrl.abort(); } catch (_) {}
          } else {
            onExtAbort = function () {
              try { internalCtrl.abort(); } catch (_) {}
            };
            extSignal.addEventListener('abort', onExtAbort, { once: true });
          }
        }
        timeoutId = window.setTimeout(function () {
          timedOut = true;
          try { internalCtrl.abort(); } catch (_) {}
        }, timeoutMs);
      } else if (extSignal) {
        fetchOpts.signal = extSignal;
      }

      function cleanupSignal() {
        if (timeoutId) {
          window.clearTimeout(timeoutId);
          timeoutId = null;
        }
        if (extSignal && onExtAbort) {
          extSignal.removeEventListener('abort', onExtAbort);
          onExtAbort = null;
        }
      }

      function readHeader(res, name) {
        if (!res || !res.headers) return '';
        if (typeof res.headers.get === 'function') return res.headers.get(name) || '';
        var lower = name.toLowerCase();
        var keys = Object.keys(res.headers);
        for (var i = 0; i < keys.length; i++) {
          if (keys[i].toLowerCase() === lower) return res.headers[keys[i]] || '';
        }
        return '';
      }

      return window.fetch(fullUrl, fetchOpts).then(function (res) {
        if (res.status === 401 || res.status === 403) {
          var errAuth = new Error('管理员会话已过期，请刷新页面重新登录');
          errAuth.code = res.status;
          throw errAuth;
        }
        if (!res.ok) {
          var readText = typeof res.text === 'function' ? res.text() : Promise.resolve('');
          return readText.then(function (txt) {
            var parsed = null;
            if (txt) {
              try { parsed = JSON.parse(txt); } catch (_) { parsed = null; }
            }
            if (res.status === 404 && parsed && parsed.reason === 'PLUGIN_DISABLED') {
              handlePluginDisabledExit('external');
            }
            var msg = '';
            if (res.status === 413) {
              msg = '导出文件超过 16 MiB 上限，请缩短周期范围后重试';
            } else if (parsed && parsed.message) {
              msg = parsed.message;
            } else if (res.status === 404) {
              msg = '导出接口暂不可用（插件未启用或后端版本不支持）';
            } else {
              msg = 'HTTP ' + res.status;
            }
            var errHttp = new Error(msg);
            errHttp.code = res.status;
            if (parsed && parsed.reason) errHttp.reason = parsed.reason;
            throw errHttp;
          });
        }
        var disp = readHeader(res, 'Content-Disposition');
        var filename = parseSafeExportFilename(disp, opts.fallbackFilename);
        var capHdr = readHeader(res, 'X-FinOps-Capability');
        var recHdr = readHeader(res, 'X-FinOps-Reconciled');
        var readBlob = typeof res.blob === 'function'
          ? res.blob()
          : (typeof res.text === 'function'
            ? res.text().then(function (t) {
                return typeof Blob !== 'undefined' ? new Blob([t], { type: 'application/octet-stream' }) : { size: t.length, _text: t };
              })
            : Promise.resolve(null));
        return readBlob.then(function (blob) {
          return {
            blob: blob,
            filename: filename,
            capability: capHdr,
            reconciled: recHdr
          };
        });
      }).catch(function (err) {
        if (timedOut) {
          var errTimeout = new Error('导出请求超时（30s），请缩短周期范围或稍后重试');
          errTimeout.code = 'TIMEOUT';
          errTimeout.isTimeout = true;
          throw errTimeout;
        }
        throw err;
      }).then(function (val) {
        cleanupSignal();
        return val;
      }, function (err) {
        cleanupSignal();
        throw err;
      });
    }

    function triggerFinOpsBlobDownload(blob, filename) {
      if (!blob || typeof window.URL === 'undefined' || typeof window.URL.createObjectURL !== 'function') {
        return false;
      }
      var objUrl = window.URL.createObjectURL(blob);
      var a = document.createElement('a');
      a.href = objUrl;
      a.setAttribute('download', filename || 'sub2api-finops-export.csv');
      a.style.display = 'none';
      document.body.appendChild(a);
      try {
        if (typeof a.click === 'function') a.click();
      } finally {
        a.remove();
        window.setTimeout(function () {
          try {
            if (typeof window.URL.revokeObjectURL === 'function') {
              window.URL.revokeObjectURL(objUrl);
            }
          } catch (_) {}
        }, 1000);
      }
      return true;
    }

    function loadInitialConfig() {
      var savedWin = readStorage(STORAGE_KEY_WINDOW);
      var savedFailover = readStorage(STORAGE_KEY_FAILOVER);

      if (state.configController) {
        try { state.configController.abort(); } catch (_) {}
      }
      var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
      state.configController = controller;

      return apiFetch('/config', {
        signal: controller ? controller.signal : undefined
      }).then(function (data) {
        if (!state.mounted) return;
        state.config = mergeConfig(data);
        state.configLoaded = true;
        applyThresholdsFromConfig(state.config);
        state.window = (savedWin && WINDOWS.indexOf(savedWin) !== -1) ? savedWin : state.config.default_window;
        state.includeRecovered = (savedFailover === 'true' || savedFailover === 'false')
          ? savedFailover === 'true'
          : state.config.include_recovered_failovers;
        resetAutoRefreshSchedule();
        renderToolbar();
        triggerBatchFetch(true);
        loadToolbarOverviewSilent(false);
        loadDiagnosticsSilent(false);
      }).catch(function (err) {
        if (!state.mounted) return;
        if (err && (err.name === 'AbortError' || err.code === 404 || err.code === 401 || err.code === 403)) return;
        if (savedWin && WINDOWS.indexOf(savedWin) !== -1) state.window = savedWin;
        if (savedFailover === 'true' || savedFailover === 'false') state.includeRecovered = savedFailover === 'true';
        resetAutoRefreshSchedule();
        renderToolbar();
        triggerBatchFetch(true);
      });
    }

    function applyThresholdsFromConfig(cfg) {
      var cr = (cfg && cfg.scoring && cfg.scoring.cache_rate) || DEFAULT_SCORING_CONFIG.cache_rate;
      var tps = (cfg && cfg.scoring && cfg.scoring.tps) || DEFAULT_SCORING_CONFIG.tps;
      state.thresholds = {
        min_sample_count: cfg.min_sample_count,
        auth_error_immediate_unhealthy: cfg.auth_error_immediate_unhealthy,
        ttft_p95_good_ms: cfg.thresholds.ttft_p95_good_ms,
        ttft_p95_warn_ms: cfg.thresholds.ttft_p95_warn_ms,
        error_rate_good_pct: cfg.thresholds.error_rate_good_pct,
        error_rate_warn_pct: cfg.thresholds.error_rate_warn_pct,
        cache_rate_good_pct: cr.good_pct,
        cache_rate_warn_pct: cr.warn_pct,
        cache_rate_min_input_tokens: cr.min_input_tokens,
        tps_enabled: tps.enabled !== false,
        tps_good: tps.good_tps,
        tps_warn: tps.warn_tps,
        tps_max_penalty: tps.max_penalty,
        tps_min_samples: tps.min_samples
      };
      state.batchThresholds = Object.assign({}, state.batchThresholds || {}, {
        cache_rate_good_pct: cr.good_pct,
        cache_rate_warn_pct: cr.warn_pct,
        cache_rate_min_input_tokens: cr.min_input_tokens,
        tps_enabled: tps.enabled !== false,
        tps_good: tps.good_tps,
        tps_warn: tps.warn_tps,
        tps_max_penalty: tps.max_penalty,
        tps_min_samples: tps.min_samples
      });
    }

    function getTPSThresholds() {
      var bt = state.batchThresholds || state.thresholds || {};
      var cfgTps = (state.config && state.config.scoring && state.config.scoring.tps) || DEFAULT_SCORING_CONFIG.tps;
      var goodVal = (bt.tps_good != null && isFinite(Number(bt.tps_good)) && Number(bt.tps_good) > 0)
        ? Number(bt.tps_good)
        : (cfgTps.good_tps != null && isFinite(Number(cfgTps.good_tps)) && Number(cfgTps.good_tps) > 0 ? Number(cfgTps.good_tps) : 30);
      var warnVal = (bt.tps_warn != null && isFinite(Number(bt.tps_warn)) && Number(bt.tps_warn) > 0)
        ? Number(bt.tps_warn)
        : (cfgTps.warn_tps != null && isFinite(Number(cfgTps.warn_tps)) && Number(cfgTps.warn_tps) > 0 ? Number(cfgTps.warn_tps) : 25);
      var maxPen = (bt.tps_max_penalty != null && isFinite(Number(bt.tps_max_penalty)))
        ? Number(bt.tps_max_penalty)
        : (cfgTps.max_penalty != null && isFinite(Number(cfgTps.max_penalty)) ? Number(cfgTps.max_penalty) : 25);
      var minSamp = (bt.tps_min_samples != null && isFinite(Number(bt.tps_min_samples)) && Number(bt.tps_min_samples) >= 1)
        ? Math.round(Number(bt.tps_min_samples))
        : (cfgTps.min_samples != null && isFinite(Number(cfgTps.min_samples)) && Number(cfgTps.min_samples) >= 1 ? Math.round(Number(cfgTps.min_samples)) : 3);
      var enabled = bt.tps_enabled !== undefined ? !!bt.tps_enabled : (cfgTps.enabled !== false);
      return {
        enabled: enabled,
        good_tps: goodVal,
        warn_tps: warnVal,
        max_penalty: maxPen,
        min_samples: minSamp
      };
    }

    function computeLocalTPSPenalty(tps, warnTps, maxPenalty) {
      var v = Number(tps);
      var w = Number(warnTps) > 0 ? Number(warnTps) : 25;
      var mp = Number(maxPenalty) >= 0 ? Number(maxPenalty) : 25;
      if (!isFinite(v) || v < 0 || v >= w || mp <= 0) return 0;
      var deficit = Math.max(0, Math.min(1, (w - v) / w));
      var frac = 0;
      if (deficit <= 0.40) frac = 1.30 * deficit;
      else if (deficit <= 0.80) frac = 0.52 + 1.00 * (deficit - 0.40);
      else frac = 0.92 + 0.40 * (deficit - 0.80);
      return Math.round(Math.max(0, Math.min(mp, mp * frac)) * 10) / 10;
    }

    function formatTPS(val, withUnit) {
      if (val === null || val === undefined || !isFinite(Number(val))) return '—';
      return Number(val).toFixed(1) + (withUnit === false ? '' : ' t/s');
    }

    function formatTPSSource(src) {
      if (src === 'decode') return '解码 TPS（推理/伪流式自动回退端到端 E2E）';
      if (src === 'e2e_fallback') return '端到端估算 (E2E)';
      return '—';
    }

    function getTPSVisualTier(tpsVal, sampleCount, th) {
      var t = th || getTPSThresholds();
      var n = Number(sampleCount) || 0;
      if (tpsVal === null || tpsVal === undefined || !isFinite(Number(tpsVal)) || n <= 0) {
        return { tier: 'none', valCls: 's2p-aq-val-muted', hex: '#94a3b8', pillTone: 's2p-aq-pill-other', badgeText: '', badgeCls: '', lowSample: false };
      }
      var v = Number(tpsVal);
      if (n < t.min_samples) {
        return { tier: 'low_sample', valCls: 's2p-aq-val-muted', hex: '#94a3b8', pillTone: 's2p-aq-pill-other', badgeText: '低样本', badgeCls: 's2p-aq-cgrade-lowvol', lowSample: true };
      }
      if (v >= t.good_tps) {
        return { tier: 'good', valCls: 's2p-aq-val-healthy', hex: '#10b981', pillTone: 's2p-aq-pill-healthy', badgeText: '正常', badgeCls: 's2p-aq-cgrade-a', lowSample: false };
      }
      if (v >= t.warn_tps) {
        return { tier: 'observe', valCls: 's2p-aq-val-normal', hex: '#0ea5e9', pillTone: 's2p-aq-pill-other', badgeText: '观察', badgeCls: 's2p-aq-cgrade-b', lowSample: false };
      }
      if (v >= t.warn_tps * 0.6) {
        return { tier: 'slow', valCls: 's2p-aq-val-degraded', hex: '#f59e0b', pillTone: 's2p-aq-pill-degraded', badgeText: t.enabled ? '偏慢扣分' : '偏慢', badgeCls: 's2p-aq-cgrade-c', lowSample: false };
      }
      return { tier: 'severe', valCls: 's2p-aq-val-unhealthy', hex: '#ef4444', pillTone: 's2p-aq-pill-unhealthy', badgeText: t.enabled ? '严重偏慢' : '极慢', badgeCls: 's2p-aq-cgrade-f', lowSample: false };
    }

    function getEffectiveMetricTPSPenalty(m) {
      if (!m) return 0;
      return (m.tps_penalty != null && Number(m.tps_penalty) > 0) ? Number(m.tps_penalty) : 0;
    }

    function getCacheThresholds() {
      var bt = state.batchThresholds || state.thresholds || {};
      var cfgCr = (state.config && state.config.scoring && state.config.scoring.cache_rate) || DEFAULT_SCORING_CONFIG.cache_rate;
      return {
        good_pct: (bt.cache_rate_good_pct != null && isFinite(Number(bt.cache_rate_good_pct)))
          ? Number(bt.cache_rate_good_pct)
          : (cfgCr.good_pct != null && isFinite(Number(cfgCr.good_pct)) ? Number(cfgCr.good_pct) : 90),
        warn_pct: (bt.cache_rate_warn_pct != null && isFinite(Number(bt.cache_rate_warn_pct)))
          ? Number(bt.cache_rate_warn_pct)
          : (cfgCr.warn_pct != null && isFinite(Number(cfgCr.warn_pct)) ? Number(cfgCr.warn_pct) : 80),
        min_input_tokens: (bt.cache_rate_min_input_tokens != null && isFinite(Number(bt.cache_rate_min_input_tokens)))
          ? Number(bt.cache_rate_min_input_tokens)
          : (cfgCr.min_input_tokens != null && isFinite(Number(cfgCr.min_input_tokens)) ? Number(cfgCr.min_input_tokens) : 16384),
        min_requests: (cfgCr.min_requests != null && isFinite(Number(cfgCr.min_requests)))
          ? Number(cfgCr.min_requests)
          : 8
      };
    }

    /* -------------------- Batch Telemetry Fetching -------------------- */

    function createIdleMetricFallback(accountId) {
      return {
        account_id: parseInt(accountId, 10) || 0,
        health_grade: 'idle',
        health_score: null,
        health_reasons: ['no_traffic'],
        total_requests: 0,
        success_count: 0,
        error_count: 0,
        recovered_failover_count: 0,
        client_visible_error_count: 0,
        error_rate_pct: null,
        success_rate_pct: null,
        error_429_count: 0,
        error_auth_count: 0,
        error_5xx_count: 0,
        error_timeout_count: 0,
        error_other_4xx_count: 0,
        error_other_count: 0,
        ttft_sample_count: 0,
        ttft_avg_ms: null,
        ttft_p50_ms: null,
        ttft_p95_ms: null,
        ttft_p99_ms: null,
        duration_p50_ms: null,
        duration_p95_ms: null,
        output_tokens: 0,
        tps_sample_count: 0,
        tps_avg: null,
        tps_p50: null,
        tps_effective: null,
        tps_source: '',
        tps_penalty: 0,
        input_tokens: 0,
        cache_read_tokens: 0,
        cache_creation_tokens: 0,
        cache_total_input_tokens: 0,
        cache_eligible_requests: 0,
        cache_eligible_input_tokens: 0,
        cache_hit_rate_pct: null,
        cache_eligible_hit_rate_pct: null,
        cache_creation_rate_pct: null,
        last_error_at: null,
        last_error_age_sec: null,
        last_error_status: null,
        last_error_type: '',
        last_error_recovered: false,
        last_error_summary: '',
        account_runtime_status: 'active',
        is_rate_limited_now: false,
        is_overloaded_now: false,
        is_temp_unsched_now: false,
        runtime_recover_at: null
      };
    }

    function scheduleDebouncedFetch(missingIds) {
      if (!state.mounted || state.authPaused || !missingIds || missingIds.length === 0) return;
      var hasActionable = false;
      for (var i = 0; i < missingIds.length; i++) {
        var id = missingIds[i];
        if (!state.metricsCache.has(id) && !state.inFlightIds.has(id) && !state.failedIds.has(id)) {
          hasActionable = true;
          break;
        }
      }
      if (!hasActionable) return;
      // Starvation-proof coalesce: if a timer is already armed, let it fire on schedule
      // instead of resetting it on every MutationObserver / rAF tick.
      if (state.fetchTimer) return;
      state.fetchTimer = window.setTimeout(function () {
        state.fetchTimer = null;
        if (!state.mounted || state.authPaused) return;
        var toFetch = [];
        for (var j = 0; j < state.visibleIds.length; j++) {
          var vid = state.visibleIds[j];
          if (!state.metricsCache.has(vid) && !state.inFlightIds.has(vid) && !state.failedIds.has(vid)) {
            toFetch.push(vid);
          }
        }
        if (toFetch.length > 0) {
          fetchBatchIds(toFetch, false);
        }
      }, 80);
    }

    function triggerBatchFetch(forceAll) {
      if (!state.mounted) return;
      if (state.fetchTimer) {
        window.clearTimeout(state.fetchTimer);
        state.fetchTimer = null;
      }
      if (state.visibleIds.length === 0) return;
      if (forceAll) {
        state.failedIds.clear();
      }
      var ids = forceAll ? state.visibleIds.slice() : state.visibleIds.filter(function (id) {
        return !state.metricsCache.has(id) && !state.inFlightIds.has(id);
      });
      if (ids.length === 0) return;
      fetchBatchIds(ids, !!forceAll);
    }

    function abortAllBatchControllers() {
      state.batchBarrierSeq = state.batchSeq;
      for (var i = 0; i < state.batchControllers.length; i++) {
        try { state.batchControllers[i].abort(); } catch (_) {}
      }
      state.batchControllers = [];
    }

    function removeBatchController(ctrl) {
      if (!ctrl) return;
      var idx = state.batchControllers.indexOf(ctrl);
      if (idx !== -1) state.batchControllers.splice(idx, 1);
    }

    function fetchBatchIds(idStrings, abortPrevious) {
      if (!state.mounted || !idStrings || idStrings.length === 0) return;
      var numericIds = [];
      var requestedKeyStrings = [];
      var seen = Object.create(null);
      for (var i = 0; i < idStrings.length; i++) {
        var n = parseInt(idStrings[i], 10);
        if (n > 0 && !seen[n]) {
          seen[n] = true;
          numericIds.push(n);
          requestedKeyStrings.push(String(n));
        }
      }
      if (numericIds.length === 0) return;

      if (abortPrevious) {
        abortAllBatchControllers();
        state.inFlightIds.clear();
      }
      var seq = ++state.batchSeq;
      var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
      if (controller) state.batchControllers.push(controller);

      for (var m = 0; m < requestedKeyStrings.length; m++) {
        state.failedIds.delete(requestedKeyStrings[m]);
        state.inFlightIds.set(requestedKeyStrings[m], seq);
      }

      state.isFetching = true;
      updateRefreshButtonUI();

      // Chunk at 200 IDs max per backend contract
      var chunks = [];
      for (var c = 0; c < numericIds.length; c += 200) {
        chunks.push(numericIds.slice(c, c + 200));
      }

      var reqWindow = state.window;
      var reqFailover = state.includeRecovered;

      function releaseInFlight() {
        for (var idx = 0; idx < requestedKeyStrings.length; idx++) {
          var k = requestedKeyStrings[idx];
          if (state.inFlightIds.get(k) === seq) {
            state.inFlightIds.delete(k);
          }
        }
      }

      Promise.all(chunks.map(function (chunk) {
        return apiFetch('/metrics/batch', {
          method: 'POST',
          body: {
            account_ids: chunk,
            window: reqWindow,
            include_recovered_failovers: reqFailover
          },
          signal: controller ? controller.signal : undefined,
          timeoutMs: 15000
        });
      })).then(function (results) {
        removeBatchController(controller);
        releaseInFlight();
        if (!state.mounted) return;
        if (seq <= state.batchBarrierSeq || reqWindow !== state.window || reqFailover !== state.includeRecovered) {
          if (state.inFlightIds.size === 0) {
            state.isFetching = false;
            updateRefreshButtonUI();
          }
          return;
        }
        if (abortPrevious && seq !== state.batchSeq) {
          if (state.inFlightIds.size === 0) {
            state.isFetching = false;
            updateRefreshButtonUI();
          }
          return;
        }

        if (seq > state.lastSuccessBatchSeq) {
          state.lastSuccessBatchSeq = seq;
        }
        state.isFetching = state.inFlightIds.size > 0;
        state.lastError = null;
        state.backoffActive = false;
        state.authPaused = false;

        var returnedKeys = Object.create(null);
        for (var r = 0; r < results.length; r++) {
          var data = results[r];
          if (!data || typeof data !== 'object') continue;
          if (data.data_completeness) {
            state.dataCompleteness = {
              ops_monitoring_enabled: data.data_completeness.ops_monitoring_enabled !== false,
              warning: data.data_completeness.warning || ''
            };
          }
          if (data.thresholds && typeof data.thresholds === 'object') {
            state.thresholds = Object.assign({}, state.thresholds, data.thresholds);
            state.batchThresholds = Object.assign({}, state.batchThresholds || {}, data.thresholds);
          }
          if (data.generated_at) {
            state.generatedAt = data.generated_at;
          }
          if (data.items && typeof data.items === 'object') {
            var keys = Object.keys(data.items);
            for (var k = 0; k < keys.length; k++) {
              var key = String(keys[k]);
              var item = data.items[keys[k]];
              if (item && typeof item === 'object') {
                state.metricsCache.set(key, item);
                state.failedIds.delete(key);
                returnedKeys[key] = true;
              }
            }
          }
        }

        // Guarantee every requested ID exits skeleton even if backend omitted it from items
        for (var q = 0; q < requestedKeyStrings.length; q++) {
          var reqKey = requestedKeyStrings[q];
          if (!returnedKeys[reqKey] && !state.metricsCache.has(reqKey)) {
            state.metricsCache.set(reqKey, createIdleMetricFallback(reqKey));
            state.failedIds.delete(reqKey);
          }
        }

        state.cacheEpoch += 1;
        resetAutoRefreshSchedule();
        renderToolbar();
        syncDOM();
        if (state.popoverOpen) renderPopover();
      }).catch(function (err) {
        removeBatchController(controller);
        releaseInFlight();
        if (!state.mounted) return;
        if (err && err.name === 'AbortError' && !err.isTimeout) {
          if (state.inFlightIds.size === 0) {
            state.isFetching = false;
            updateRefreshButtonUI();
          }
          return;
        }
        if (seq <= state.batchBarrierSeq || reqWindow !== state.window || reqFailover !== state.includeRecovered) {
          if (state.inFlightIds.size === 0) {
            state.isFetching = false;
            updateRefreshButtonUI();
          }
          return;
        }
        if (seq < state.batchSeq || seq <= state.lastSuccessBatchSeq) {
          state.isFetching = state.inFlightIds.size > 0;
          if (!err || err.code !== 404) {
            var staleIsAuthErr = !!(err && (err.code === 401 || err.code === 403));
            var staleIsTimeout = !!(err && err.isTimeout);
            var staleCellErrMsg = staleIsAuthErr ? '登录已过期' : (staleIsTimeout ? '请求超时' : '加载失败');
            var staleMarked = false;
            for (var sf = 0; sf < requestedKeyStrings.length; sf++) {
              var sfk = requestedKeyStrings[sf];
              if (!state.metricsCache.has(sfk) && !state.inFlightIds.has(sfk)) {
                state.failedIds.set(sfk, staleCellErrMsg);
                staleMarked = true;
              }
            }
            if (staleMarked) {
              state.cacheEpoch += 1;
              syncDOM();
            }
          }
          updateRefreshButtonUI();
          return;
        }

        try {
          if (typeof console !== 'undefined' && console.warn) {
            console.warn('[account-quality] batch metrics fetch failed:', err && err.message ? err.message : err, {
              code: err && err.code,
              window: reqWindow,
              includeRecovered: reqFailover,
              count: requestedKeyStrings.length
            });
          }
        } catch (_) {}

        state.isFetching = state.inFlightIds.size > 0;
        if (err && err.code === 404) {
          updateRefreshButtonUI();
          return;
        }

        var isAuthErr = !!(err && (err.code === 401 || err.code === 403));
        var isTimeout = !!(err && err.isTimeout);
        var cellErrMsg = isAuthErr ? '登录已过期' : (isTimeout ? '请求超时' : '加载失败');
        for (var f = 0; f < requestedKeyStrings.length; f++) {
          var fk = requestedKeyStrings[f];
          if (!state.metricsCache.has(fk)) {
            state.failedIds.set(fk, cellErrMsg);
          }
        }

        state.lastError = isAuthErr ? '管理员凭证已过期' : (isTimeout ? '遥测请求超时' : '遥测加载失败');
        state.backoffActive = !isAuthErr;
        state.cacheEpoch += 1;
        if (!isAuthErr) {
          resetAutoRefreshSchedule();
        }
        renderToolbar();
        syncDOM();
      });
    }

    /* -------------------- Auto-Refresh Countdown -------------------- */

    function getEffectiveRefreshSeconds() {
      var base = state.config.auto_refresh_seconds;
      if (!base || base <= 0) return 0;
      return state.backoffActive ? Math.max(base, 60) : base;
    }

    function resetAutoRefreshSchedule() {
      var secs = getEffectiveRefreshSeconds();
      if (secs <= 0) {
        state.nextRefreshAt = 0;
        stopCountdownTimer();
        updateRefreshButtonUI();
        return;
      }
      state.nextRefreshAt = Date.now() + secs * 1000;
      startCountdownTimer();
      updateRefreshButtonUI();
    }

    function startCountdownTimer() {
      stopCountdownTimer();
      if (!state.mounted || state.authPaused) return;
      var secs = getEffectiveRefreshSeconds();
      if (secs <= 0) return;
      state.tickTimer = window.setInterval(function () {
        if (!state.mounted || state.authPaused) return;
        if (document.hidden) return;
        if (state.nextRefreshAt > 0 && Date.now() >= state.nextRefreshAt) {
          state.nextRefreshAt = Date.now() + getEffectiveRefreshSeconds() * 1000;
          triggerBatchFetch(true);
          loadDiagnosticsSilent(false);
        }
        updateRefreshButtonUI();
      }, 1000);
    }

    function stopCountdownTimer() {
      if (state.tickTimer) {
        window.clearInterval(state.tickTimer);
        state.tickTimer = null;
      }
    }

    function onVisibilityChange() {
      if (!state.mounted || state.authPaused) return;
      if (!document.hidden && state.nextRefreshAt > 0 && Date.now() >= state.nextRefreshAt) {
        triggerBatchFetch(true);
        loadDiagnosticsSilent(false);
      }
      updateRefreshButtonUI();
    }

    /* -------------------- DOM Anchors & Reconciliation -------------------- */

    function findScrollContainer() {
      var containers = document.querySelectorAll(HOST_DOM.selectors.tableScrollContainer);
      for (var i = 0; i < containers.length; i++) {
        var el = containers[i];
        if (!el.closest(HOST_DOM.selectors.excludeHostAncestor)) return el;
      }
      return null;
    }

    function findAccountsTable(container) {
      var scope = container || document;
      var tables = scope.querySelectorAll(HOST_DOM.selectors.table);
      for (var i = 0; i < tables.length; i++) {
        var t = tables[i];
        if (t.closest(HOST_DOM.selectors.excludeHostAncestor)) continue;
        if (t.querySelector(HOST_DOM.selectors.theadRow) && t.querySelector(HOST_DOM.selectors.tbody)) {
          return t;
        }
      }
      return null;
    }

    function isInitialSkeletonTable(table) {
      var tbody = table.querySelector(HOST_DOM.selectors.tbody);
      if (!tbody) return true;
      var hasDataRows = !!tbody.querySelector(HOST_DOM.selectors.dataRow);
      if (hasDataRows) return false;
      var hasColspanRow = !!tbody.querySelector(HOST_DOM.selectors.colspanCell);
      if (hasColspanRow) return false;
      var busyHost = table.closest(HOST_DOM.selectors.busyAncestor);
      if (busyHost) return true;
      // Loading skeletons in DataTable.vue have animate-pulse inside tr without data-row-id
      var firstTr = tbody.querySelector('tr');
      if (firstTr && firstTr.querySelector(HOST_DOM.selectors.skeletonPulse)) return true;
      return false;
    }

    function extractRowAccountName(tr, accountId) {
      var tds = tr.children;
      for (var i = 0; i < tds.length; i++) {
        var td = tds[i];
        if (td.getAttribute('data-s2p-plugin') === PLUGIN_ID) continue;
        var nameNode = td.querySelector(HOST_DOM.selectors.rowNameCandidates);
        if (nameNode) {
          var txt = (nameNode.textContent || '').trim();
          if (txt && txt !== '#' + accountId && !/^\d+$/.test(txt)) {
            return txt;
          }
        }
      }
      return state.accountNames.get(accountId) || ('账号 #' + accountId);
    }

    function extractCardAccountName(cardEl, accountId) {
      var nameField = cardEl.querySelector(HOST_DOM.selectors.mobileNameField);
      if (nameField) {
        var valEl = nameField.lastElementChild;
        var txt = valEl ? (valEl.textContent || '').trim().split('\n')[0].trim() : '';
        if (txt) return txt;
      }
      return state.accountNames.get(accountId) || ('账号 #' + accountId);
    }

    function getNativeActionsCell(tr) {
      var child = tr.lastElementChild;
      while (child && child.getAttribute('data-s2p-plugin') === PLUGIN_ID) {
        child = child.previousElementSibling;
      }
      return child;
    }

    function scheduleSync() {
      if (!state.mounted || state.rafId) return;
      state.rafId = window.requestAnimationFrame(function () {
        state.rafId = null;
        if (state.mounted) syncDOM();
      });
    }

    function syncDOM() {
      if (!state.mounted) return;
      var container = findScrollContainer();
      var table = findAccountsTable(container);

      // 1. Mount or verify Toolbar
      if (container) {
        ensureToolbarAttached(container, true);
      } else if (table) {
        var wrapper = table.closest(HOST_DOM.selectors.tableWrapper) || table;
        if (wrapper.parentElement) {
          ensureToolbarAttached(wrapper.parentElement, false, wrapper);
        }
      }

      var newVisibleIds = [];
      var missingIds = [];

      // 2. Desktop Table Mode
      if (table) {
        if (!isInitialSkeletonTable(table)) {
          var nativeColCount = syncTableHeader(table);
          syncTableBody(table, nativeColCount, newVisibleIds, missingIds);
        }
      } else if (container) {
        // 3. Mobile (<768px) Card View Mode
        syncMobileCards(container, newVisibleIds, missingIds);
      }

      state.visibleIds = newVisibleIds;
      updateToolbarSummaryPills();

      if (missingIds.length > 0 && !state.authPaused) {
        scheduleDebouncedFetch(missingIds);
      }
    }

    function ensureToolbarAttached(parentEl, prependMode, beforeEl) {
      if (!state.toolbarEl) {
        state.toolbarEl = createToolbarElement();
        renderToolbar();
      }
      if (!state.toolbarEl.isConnected || state.toolbarEl.parentElement !== parentEl) {
        if (prependMode) {
          parentEl.insertBefore(state.toolbarEl, parentEl.firstChild);
        } else if (beforeEl && beforeEl.parentElement === parentEl) {
          parentEl.insertBefore(state.toolbarEl, beforeEl);
        } else {
          parentEl.insertBefore(state.toolbarEl, parentEl.firstChild);
        }
      }
    }

    function syncTableHeader(table) {
      var theadTr = table.querySelector(HOST_DOM.selectors.theadRow);
      if (!theadTr) return 0;

      var actionsTh = getNativeActionsCell(theadTr);
      var existing = theadTr.querySelectorAll('th[data-s2p-plugin="' + PLUGIN_ID + '"]');
      var needsBuild = existing.length !== COL_DEFS.length;

      if (!needsBuild && actionsTh) {
        // Verify our 3 headers remain strictly before actionsTh
        var expectedPrev = actionsTh.previousElementSibling;
        if (!expectedPrev || expectedPrev.getAttribute('data-s2p-col') !== COL_DEFS[COL_DEFS.length - 1].key) {
          needsBuild = true;
        }
      }

      if (needsBuild) {
        for (var i = 0; i < existing.length; i++) {
          existing[i].remove();
        }
        var frag = document.createDocumentFragment();
        for (var c = 0; c < COL_DEFS.length; c++) {
          var def = COL_DEFS[c];
          var th = document.createElement('th');
          th.scope = 'col';
          th.className = HOST_DOM.classes.stickyHeaderCell + ' s2p-aq-th ' + def.thClass;
          th.setAttribute('data-s2p-plugin', PLUGIN_ID);
          th.setAttribute('data-s2p-col', def.key);
          th.innerHTML =
            '<div class="s2p-aq-th-inner">' +
              '<span class="s2p-aq-th-title">' + escapeHtml(def.title) + '</span>' +
              '<span class="s2p-aq-th-sub">' + escapeHtml(def.sub) + '</span>' +
            '</div>';
          frag.appendChild(th);
        }
        if (actionsTh) {
          theadTr.insertBefore(frag, actionsTh);
        } else {
          theadTr.appendChild(frag);
        }
      }

      return Math.max(1, theadTr.children.length - COL_DEFS.length);
    }

    function syncTableBody(table, nativeColCount, visibleIds, missingIds) {
      var tbody = table.querySelector(HOST_DOM.selectors.tbody);
      if (!tbody) return;

      var rows = tbody.children;
      for (var i = 0; i < rows.length; i++) {
        var tr = rows[i];
        if (tr.tagName !== 'TR') continue;

        var isVirtualSpacer = HOST_DOM.isVirtualSpacerRow(tr);
        var rawRowId = HOST_DOM.getRowId(tr);

        if (isVirtualSpacer || !rawRowId) {
          // Handle virtual scroll padding row & empty-state colspan row
          var spanTd = tr.querySelector(HOST_DOM.selectors.colspanCell);
          if (spanTd) {
            var currentSpan = parseInt(spanTd.getAttribute('colspan'), 10) || nativeColCount;
            var expectedSpan = nativeColCount + COL_DEFS.length;
            if (!spanTd.hasAttribute('data-s2p-orig-colspan')) {
              spanTd.setAttribute('data-s2p-orig-colspan', String(currentSpan));
              spanTd.setAttribute('colspan', String(currentSpan + COL_DEFS.length));
            } else if (currentSpan !== expectedSpan) {
              // Vue updated colspan reactively (e.g. hiddenColumns toggled)
              spanTd.setAttribute('data-s2p-orig-colspan', String(nativeColCount));
              spanTd.setAttribute('colspan', String(expectedSpan));
            }
          }
          continue;
        }

        var numId = parseInt(rawRowId, 10);
        if (!numId || numId <= 0) continue;
        var accountId = String(numId);
        visibleIds.push(accountId);

        var name = extractRowAccountName(tr, accountId);
        if (name) state.accountNames.set(accountId, name);

        var actionsTd = getNativeActionsCell(tr);
        var injectedTds = tr.querySelectorAll('td[data-s2p-plugin="' + PLUGIN_ID + '"]');
        var needCells = injectedTds.length !== COL_DEFS.length;

        if (!needCells && actionsTd) {
          var prev = actionsTd.previousElementSibling;
          if (!prev || prev.getAttribute('data-s2p-col') !== COL_DEFS[COL_DEFS.length - 1].key) {
            needCells = true;
          }
        }

        var cellMap = Object.create(null);
        if (needCells) {
          for (var j = 0; j < injectedTds.length; j++) injectedTds[j].remove();
          var frag = document.createDocumentFragment();
          for (var c = 0; c < COL_DEFS.length; c++) {
            var td = document.createElement('td');
            td.className = 's2p-aq-td';
            td.setAttribute('data-s2p-plugin', PLUGIN_ID);
            td.setAttribute('data-s2p-col', COL_DEFS[c].key);
            td.setAttribute('data-s2p-account-id', accountId);
            td.setAttribute('title', '');
            frag.appendChild(td);
            cellMap[COL_DEFS[c].key] = td;
          }
          if (actionsTd) {
            tr.insertBefore(frag, actionsTd);
          } else {
            tr.appendChild(frag);
          }
          tr.removeAttribute('data-s2p-render-key');
        } else {
          for (var k = 0; k < injectedTds.length; k++) {
            var cell = injectedTds[k];
            cell.setAttribute('data-s2p-account-id', accountId);
            cellMap[cell.getAttribute('data-s2p-col')] = cell;
          }
        }

        var metric = state.metricsCache.get(accountId) || null;
        var failedMsg = metric ? null : (state.failedIds.get(accountId) || null);
        if (!metric && !failedMsg && !state.inFlightIds.has(accountId)) {
          missingIds.push(accountId);
        }

        var cellStateTag = metric
          ? ('ok:' + state.cacheEpoch)
          : (failedMsg ? ('err:' + failedMsg + ':' + state.cacheEpoch) : 'sk');
        var renderKey = accountId + '|' + cellStateTag + '|' + (state.focusGrade || '') + '|' + (state.dataCompleteness.ops_monitoring_enabled ? '1' : '0');
        if (metric) renderKey += '|' + (metric.auth_locked ? 'A' : '') + (metric.manual_drained ? 'D' : '') +
          (metric.pinned ? 'P' : '') + (metric.circuit_broken_by_plugin ? 'C' : '');
        if (tr.getAttribute('data-s2p-render-key') !== renderKey) {
          if (metric) {
            renderDesktopCells(cellMap, metric);
          } else if (failedMsg) {
            renderErrorCells(cellMap, failedMsg);
          } else {
            renderSkeletonCells(cellMap);
          }
          applyRowVisualClasses(tr, metric, false);
          tr.setAttribute('data-s2p-render-key', renderKey);
        }
      }
    }

    function syncMobileCards(container, visibleIds, missingIds) {
      var idFields = container.querySelectorAll(HOST_DOM.selectors.mobileIdField);
      for (var i = 0; i < idFields.length; i++) {
        var fieldEl = idFields[i];
        var match = (fieldEl.textContent || '').match(/#?(\d+)/);
        if (!match) continue;
        var accountId = String(parseInt(match[1], 10));
        if (!accountId || accountId === '0') continue;

        var innerStack = fieldEl.parentElement;
        if (!innerStack) continue;
        var cardEl = innerStack.parentElement || innerStack;
        visibleIds.push(accountId);

        var name = extractCardAccountName(cardEl, accountId);
        if (name) state.accountNames.set(accountId, name);

        var bar = innerStack.querySelector('.s2p-aq-mobile-bar[data-s2p-plugin="' + PLUGIN_ID + '"]');
        if (!bar) {
          bar = document.createElement('div');
          bar.className = 's2p-aq-mobile-bar';
          bar.setAttribute('data-s2p-plugin', PLUGIN_ID);
          bar.setAttribute('data-s2p-account-id', accountId);
          var lastChild = innerStack.lastElementChild;
          if (lastChild && lastChild.className && lastChild.className.indexOf(HOST_DOM.classes.mobileActionsDivider) !== -1) {
            innerStack.insertBefore(bar, lastChild);
          } else {
            innerStack.appendChild(bar);
          }
        } else {
          bar.setAttribute('data-s2p-account-id', accountId);
        }

        var metric = state.metricsCache.get(accountId) || null;
        var failedMsg = metric ? null : (state.failedIds.get(accountId) || null);
        if (!metric && !failedMsg && !state.inFlightIds.has(accountId)) {
          missingIds.push(accountId);
        }

        var barStateTag = metric
          ? ('ok:' + state.cacheEpoch)
          : (failedMsg ? ('err:' + failedMsg + ':' + state.cacheEpoch) : 'sk');
        var renderKey = accountId + '|' + barStateTag + '|' + (state.focusGrade || '');
        if (bar.getAttribute('data-s2p-render-key') !== renderKey) {
          renderMobileBar(bar, metric, failedMsg);
          applyRowVisualClasses(cardEl, metric, true);
          bar.setAttribute('data-s2p-render-key', renderKey);
        }
      }
    }

    /* -------------------- Cell & Mobile Bar Renderers -------------------- */

    function renderSkeletonCells(cellMap) {
      var skHtml =
        '<div class="s2p-aq-cell" data-s2p-state="loading">' +
          '<span class="s2p-aq-skeleton s2p-aq-sk-main"></span>' +
          '<span class="s2p-aq-skeleton s2p-aq-sk-sub"></span>' +
        '</div>';
      cellMap.ttft.innerHTML = skHtml;
      if (cellMap.tps) cellMap.tps.innerHTML = skHtml;
      cellMap.err.innerHTML = skHtml;
      if (cellMap.cache) cellMap.cache.innerHTML = skHtml;
      cellMap.status.innerHTML = skHtml;
      cellMap.ttft.removeAttribute('data-s2p-has-data');
      if (cellMap.tps) cellMap.tps.removeAttribute('data-s2p-has-data');
      cellMap.err.removeAttribute('data-s2p-has-data');
      if (cellMap.cache) cellMap.cache.removeAttribute('data-s2p-has-data');
      cellMap.status.removeAttribute('data-s2p-has-data');
    }

    function renderErrorCells(cellMap, errMsg) {
      var msg = errMsg || '加载失败';
      var dashHtml =
        '<div class="s2p-aq-cell" data-s2p-state="error">' +
          '<div class="s2p-aq-cell-main"><span class="s2p-aq-val-muted">—</span></div>' +
          '<div class="s2p-aq-cell-sub">' + escapeHtml(msg) + '</div>' +
        '</div>';
      cellMap.ttft.innerHTML = dashHtml;
      if (cellMap.tps) cellMap.tps.innerHTML = dashHtml;
      cellMap.err.innerHTML = dashHtml;
      if (cellMap.cache) cellMap.cache.innerHTML = dashHtml;
      cellMap.status.innerHTML =
        '<div class="s2p-aq-cell" data-s2p-state="error">' +
          '<div class="s2p-aq-cell-main"><span class="s2p-aq-val-unhealthy">⚠ ' + escapeHtml(msg) + '</span></div>' +
          '<div class="s2p-aq-cell-sub"><button type="button" class="s2p-aq-cell-retry-btn" data-s2p-cell-retry="1">点击重试</button></div>' +
        '</div>';
      cellMap.ttft.removeAttribute('data-s2p-has-data');
      if (cellMap.tps) cellMap.tps.removeAttribute('data-s2p-has-data');
      cellMap.err.removeAttribute('data-s2p-has-data');
      if (cellMap.cache) cellMap.cache.removeAttribute('data-s2p-has-data');
      cellMap.status.removeAttribute('data-s2p-has-data');
    }

    function getTtftColorClass(m) {
      var minSample = state.thresholds.min_sample_count || 8;
      if (!m || m.ttft_p95_ms === null || m.ttft_p95_ms === undefined) return 's2p-aq-val-muted';
      if ((m.ttft_sample_count || 0) < minSample) return 's2p-aq-val-normal';
      if (m.ttft_p95_ms >= state.thresholds.ttft_p95_warn_ms) return 's2p-aq-val-unhealthy';
      if (m.ttft_p95_ms >= state.thresholds.ttft_p95_good_ms) return 's2p-aq-val-degraded';
      return 's2p-aq-val-normal';
    }

    function getErrorRateColorClass(m) {
      var minSample = state.thresholds.min_sample_count || 8;
      if (!m || m.error_rate_pct === null || m.error_rate_pct === undefined) return 's2p-aq-val-muted';
      if ((m.total_requests || 0) < minSample) return 's2p-aq-val-normal';
      if (m.error_rate_pct >= state.thresholds.error_rate_warn_pct) return 's2p-aq-val-unhealthy';
      if (m.error_rate_pct >= state.thresholds.error_rate_good_pct) return 's2p-aq-val-degraded';
      return 's2p-aq-val-normal';
    }

    function getCacheVisualTier(ratePct, totalInputTokens, th) {
      var t = th || getCacheThresholds();
      var tot = Number(totalInputTokens) || 0;
      if (ratePct === null || ratePct === undefined || !isFinite(Number(ratePct)) || !(tot > 0)) {
        return {
          tier: 'none',
          valCls: 's2p-aq-val-muted',
          hex: '#94a3b8',
          pillTone: 's2p-aq-pill-other',
          badgeText: '',
          badgeCls: '',
          lowVol: false
        };
      }
      if (tot < t.min_input_tokens) {
        return {
          tier: 'low_vol',
          valCls: 's2p-aq-val-normal',
          hex: '#64748b',
          pillTone: 's2p-aq-pill-other',
          badgeText: '低量',
          badgeCls: 's2p-aq-cgrade-low',
          lowVol: true
        };
      }
      var good = Number(t.good_pct);
      var warn = Number(t.warn_pct);
      var eliteCutoff = (good + 100) / 2;
      var midWarnCutoff = (good + warn) / 2;
      var rate = Number(ratePct);
      if (rate >= eliteCutoff) {
        return {
          tier: 'elite',
          valCls: 's2p-aq-val-cache-elite',
          hex: '#059669',
          pillTone: 's2p-aq-pill-healthy',
          badgeText: '极佳 (S)',
          badgeCls: 's2p-aq-cgrade-s',
          lowVol: false
        };
      }
      if (rate >= good) {
        return {
          tier: 'good',
          valCls: 's2p-aq-val-healthy',
          hex: '#14b8a6',
          pillTone: 's2p-aq-pill-healthy',
          badgeText: '优良 (A)',
          badgeCls: 's2p-aq-cgrade-a',
          lowVol: false
        };
      }
      if (rate >= midWarnCutoff) {
        return {
          tier: 'fair_b',
          valCls: 's2p-aq-val-degraded',
          hex: '#f59e0b',
          pillTone: 's2p-aq-pill-degraded',
          badgeText: '良好 (B)',
          badgeCls: 's2p-aq-cgrade-b',
          lowVol: false
        };
      }
      if (rate >= warn) {
        return {
          tier: 'fair_c',
          valCls: 's2p-aq-val-degraded',
          hex: '#f59e0b',
          pillTone: 's2p-aq-pill-degraded',
          badgeText: '临界 (C)',
          badgeCls: 's2p-aq-cgrade-c',
          lowVol: false
        };
      }
      return {
        tier: 'low',
        valCls: 's2p-aq-val-unhealthy',
        hex: '#ef4444',
        pillTone: 's2p-aq-pill-unhealthy',
        badgeText: '偏低',
        badgeCls: 's2p-aq-cgrade-f',
        lowVol: false
      };
    }

    function buildCacheDiagnosticHint(ratePct, createTokens, totalInputTokens, th) {
      var t = th || getCacheThresholds();
      var tot = Number(totalInputTokens) || 0;
      if (ratePct === null || ratePct === undefined || !isFinite(Number(ratePct)) || tot < t.min_input_tokens) {
        return '';
      }
      var rate = Number(ratePct);
      if (rate >= t.warn_pct) return '';
      var createRatio = (Number(createTokens) || 0) / tot;
      var createPct = (createRatio * 100).toFixed(1);
      if (createRatio > 0.20) {
        return '缓存写入占比偏高（' + createPct + '%），可能处于新会话预热或近期发生切流';
      }
      if (createRatio < 0.05) {
        return '几乎无缓存写入（' + createPct + '%），疑似上游未透传/剥离 Prompt Cache 或以单轮短请求为主';
      }
      return '缓存读取命中低于告警阈值，建议排查粘性会话稳定性与前缀变动';
    }

    function getCacheRateColorClassRaw(ratePct, totalInputTokens, th) {
      return getCacheVisualTier(ratePct, totalInputTokens, th).valCls;
    }

    function getCacheRateColorClass(m) {
      if (!m) return 's2p-aq-val-muted';
      return getCacheVisualTier(m.cache_hit_rate_pct, m.cache_total_input_tokens, getCacheThresholds()).valCls;
    }

    function getCacheRateHexColor(ratePct, totalInputTokens, th) {
      return getCacheVisualTier(ratePct, totalInputTokens, th).hex;
    }

    function renderCacheStackBarHtml(readTok, createTok, uncachedTok, totalTok, extraCls) {
      var tot = Number(totalTok) || 0;
      if (tot <= 0) {
        return '<div class="s2p-aq-cache-stack-bar' + (extraCls ? ' ' + extraCls : '') + '"></div>';
      }
      var rPct = Math.max(0, Math.min(100, (Number(readTok) || 0) * 100 / tot));
      var cPct = Math.max(0, Math.min(100 - rPct, (Number(createTok) || 0) * 100 / tot));
      var uPct = Math.max(0, 100 - rPct - cPct);
      var segs = [];
      if (rPct > 0) segs.push('<div class="s2p-aq-cache-seg" style="width:' + rPct.toFixed(2) + '%;background-color:#10b981" title="缓存读: ' + escapeHtml(formatCompactTokens(readTok)) + ' (' + rPct.toFixed(1) + '%)"></div>');
      if (cPct > 0) segs.push('<div class="s2p-aq-cache-seg" style="width:' + cPct.toFixed(2) + '%;background-color:#0ea5e9" title="缓存写: ' + escapeHtml(formatCompactTokens(createTok)) + ' (' + cPct.toFixed(1) + '%)"></div>');
      if (uPct > 0) segs.push('<div class="s2p-aq-cache-seg" style="width:' + uPct.toFixed(2) + '%;background-color:#94a3b8" title="未命中输入: ' + escapeHtml(formatCompactTokens(uncachedTok)) + ' (' + uPct.toFixed(1) + '%)"></div>');
      return '<div class="s2p-aq-cache-stack-bar' + (extraCls ? ' ' + extraCls : '') + '">' + segs.join('') + '</div>';
    }

    function renderMeceChipsHtml(m, maxChips) {
      var nonZero = [];
      for (var i = 0; i < MECE_BUCKETS.length; i++) {
        var b = MECE_BUCKETS[i];
        var cnt = m[b.field] || 0;
        if (cnt > 0) nonZero.push({ bucket: b, count: cnt });
      }
      if (nonZero.length === 0) return '';
      var limit = maxChips || 2;
      var parts = [];
      for (var j = 0; j < Math.min(nonZero.length, limit); j++) {
        var item = nonZero[j];
        var dot = item.bucket.key === 'auth' ? '<span class="s2p-aq-chip-auth-dot"></span>' : '';
        parts.push(
          '<span class="s2p-aq-chip ' + item.bucket.chipClass + '">' +
            dot + escapeHtml(item.bucket.label + ':' + item.count) +
          '</span>'
        );
      }
      if (nonZero.length > limit) {
        parts.push('<span class="s2p-aq-chip s2p-aq-chip-other">+' + (nonZero.length - limit) + '</span>');
      }
      return parts.join('');
    }

    function renderDesktopCells(cellMap, m) {
      var opsEnabled = state.dataCompleteness.ops_monitoring_enabled !== false;

      // ---- Col 1: TTFT 延迟 ----
      var ttftMain = '';
      var ttftSub = '';
      if ((m.total_requests || 0) === 0) {
        ttftMain = '<span class="s2p-aq-val-muted">—</span>';
        ttftSub = '窗口内无请求';
      } else if ((m.ttft_sample_count || 0) > 0) {
        var p95Cls = getTtftColorClass(m);
        ttftMain =
          '<span class="s2p-aq-val-normal">' + escapeHtml(formatLatency(m.ttft_p50_ms)) + '</span>' +
          '<span class="s2p-aq-slash">/</span>' +
          '<span class="' + p95Cls + '">' + escapeHtml(formatLatency(m.ttft_p95_ms)) + '</span>';
        ttftSub = '均值 ' + formatLatency(m.ttft_avg_ms) + ' · ' + m.ttft_sample_count + '样本';
      } else if ((m.success_count || 0) > 0) {
        ttftMain = '<span class="s2p-aq-val-muted">非流式</span>';
        ttftSub = m.duration_p50_ms != null
          ? ('总耗时 P50 ' + formatLatency(m.duration_p50_ms))
          : ('共 ' + m.success_count + ' 次成功');
      } else {
        ttftMain = '<span class="s2p-aq-val-muted">—</span>';
        ttftSub = '无成功样本';
      }

      cellMap.ttft.innerHTML =
        '<div class="s2p-aq-cell" data-s2p-state="' + ((m.total_requests || 0) === 0 ? 'idle' : 'ready') + '">' +
          '<div class="s2p-aq-cell-main">' + ttftMain + '</div>' +
          '<div class="s2p-aq-cell-sub">' + escapeHtml(ttftSub) + '</div>' +
        '</div>';
      cellMap.ttft.setAttribute('data-s2p-has-data', '1');

      // ---- Col 1b: 输出速度 TPS ----
      if (cellMap.tps) {
        var tpsTh = getTPSThresholds();
        var tpsN = Number(m.tps_sample_count) || 0;
        var tpsEff = m.tps_effective;
        var tpsMain = '';
        var tpsSub = '';
        var tpsPen = getEffectiveMetricTPSPenalty(m);
        if ((m.total_requests || 0) === 0) {
          tpsMain = '<span class="s2p-aq-val-muted">—</span>';
          tpsSub = '窗口内无请求';
        } else if (tpsN <= 0 || tpsEff === null || tpsEff === undefined || !isFinite(Number(tpsEff))) {
          tpsMain = '<span class="s2p-aq-val-muted">—</span>';
          tpsSub = (m.success_count || 0) > 0 ? '无有效文本样本' : '无成功样本';
        } else {
          var tpsTier = getTPSVisualTier(tpsEff, tpsN, tpsTh);
          var penTag = (tpsTh.enabled && tpsPen > 0)
            ? '<span class="s2p-aq-tps-pen-tag" title="TPS 低于 ' + escapeHtml(tpsTh.warn_tps) + ' 触发低速扣分">-' + escapeHtml(tpsPen.toFixed(1)) + '分</span>'
            : '';
          tpsMain =
            '<span class="s2p-aq-metric-val ' + tpsTier.valCls + '">' + escapeHtml(formatTPS(tpsEff)) + '</span>' +
            penTag;
          var subBits = [];
          if (m.tps_p50 != null && isFinite(Number(m.tps_p50))) {
            subBits.push('P50 ' + Number(m.tps_p50).toFixed(1));
          } else if (m.tps_source === 'e2e_fallback') {
            subBits.push('E2E');
          }
          subBits.push(tpsN + '样本' + (tpsTier.lowSample ? '·低量' : ''));
          tpsSub = subBits.join(' · ');
        }
        cellMap.tps.innerHTML =
          '<div class="s2p-aq-cell" data-s2p-state="' + ((m.total_requests || 0) === 0 ? 'idle' : 'ready') + '">' +
            '<div class="s2p-aq-cell-main">' + tpsMain + '</div>' +
            '<div class="s2p-aq-cell-sub">' + escapeHtml(tpsSub) + '</div>' +
          '</div>';
        cellMap.tps.setAttribute('data-s2p-has-data', '1');
      }

      // ---- Col 2: 错误率 / 成功率 ----
      var errMain = '';
      var errSub = '';
      if (!opsEnabled) {
        errMain =
          '<span class="s2p-aq-val-degraded">监控未开</span>' +
          '<span class="s2p-aq-qmark" title="Sub2API Ops 监控未开启，错误率暂缺">?</span>';
        errSub = (m.success_count || 0) > 0 ? (m.success_count + ' 次成功') : '错误率暂缺';
      } else if ((m.total_requests || 0) === 0) {
        errMain = '<span class="s2p-aq-val-muted">—</span>';
        errSub = '0 次请求';
      } else {
        var errCls = getErrorRateColorClass(m);
        errMain =
          '<span class="' + errCls + '">' + escapeHtml(formatRate(m.error_rate_pct, false)) + '</span>' +
          '<span class="s2p-aq-rate-sub">(' + escapeHtml(formatRate(m.success_rate_pct, false)) + ')</span>';
        if ((m.error_count || 0) === 0) {
          errSub = escapeHtml('0/' + m.total_requests + ' · 零错误');
        } else {
          errSub =
            '<span>' + escapeHtml(m.error_count + '/' + m.total_requests) + '</span>' +
            renderMeceChipsHtml(m, 2);
        }
      }

      cellMap.err.innerHTML =
        '<div class="s2p-aq-cell" data-s2p-state="' + ((m.total_requests || 0) === 0 ? 'idle' : 'ready') + '">' +
          '<div class="s2p-aq-cell-main">' + errMain + '</div>' +
          '<div class="s2p-aq-cell-sub">' + errSub + '</div>' +
        '</div>';
      cellMap.err.setAttribute('data-s2p-has-data', '1');

      // ---- Col 3: 缓存命中率 ----
      if (cellMap.cache) {
        var cTh = getCacheThresholds();
        var cacheTot = Number(m.cache_total_input_tokens) || 0;
        var cacheRead = Number(m.cache_read_tokens) || 0;
        var cacheCreate = Number(m.cache_creation_tokens) || 0;
        var cacheRate = m.cache_hit_rate_pct;
        var cacheMain = '';
        var cacheSub = '';
        var cacheState = (m.total_requests || 0) === 0 ? 'idle' : 'ready';

        if ((m.total_requests || 0) === 0) {
          cacheMain = '<span class="s2p-aq-val-muted">—</span>';
          cacheSub = '窗口内无请求';
        } else if (cacheTot <= 0 || cacheRate === null || cacheRate === undefined || !isFinite(Number(cacheRate))) {
          cacheMain = '<span class="s2p-aq-val-muted">—</span>';
          cacheSub = '无缓存数据';
        } else {
          var rateNum = Math.max(0, Math.min(100, Number(cacheRate)));
          var cacheCls = getCacheRateColorClass(m);
          var barHex = getCacheRateHexColor(rateNum, cacheTot, cTh);
          cacheMain =
            '<span class="s2p-aq-metric-val ' + cacheCls + '">' + escapeHtml(rateNum.toFixed(1) + '%') + '</span>' +
            '<span class="s2p-aq-cache-bar"><span class="s2p-aq-cache-bar-fill" style="width:' + rateNum.toFixed(1) + '%;background-color:' + barHex + '"></span></span>';
          if (cacheTot < cTh.min_input_tokens) {
            cacheSub = formatCompactTokens(cacheRead) + ' / ' + formatCompactTokens(cacheTot) + ' · 低量';
          } else if (rateNum < cTh.warn_pct && cacheCreate > cacheRead * 2) {
            cacheSub = '写 ' + formatCompactTokens(cacheCreate) + ' · 读 ' + formatCompactTokens(cacheRead);
          } else {
            cacheSub = formatCompactTokens(cacheRead) + ' / ' + formatCompactTokens(cacheTot);
          }
        }

        cellMap.cache.innerHTML =
          '<div class="s2p-aq-cell" data-s2p-state="' + cacheState + '">' +
            '<div class="s2p-aq-cell-main">' + cacheMain + '</div>' +
            '<div class="s2p-aq-cell-sub">' + escapeHtml(cacheSub) + '</div>' +
          '</div>';
        cellMap.cache.setAttribute('data-s2p-has-data', '1');
      }

      // ---- Col 4: 质量状态 ----
      var rtTag = getRuntimeTag(m);
      var statusMain = renderHealthBadgeHtml(m.health_grade) +
        (rtTag ? '<span class="s2p-aq-rt-tag ' + rtTag.cls + '">' + escapeHtml(rtTag.label) + '</span>' : '');

      var statusSubHtml = '';
      var scoreTitle = '';
      if (m.runtime_recover_at) {
        statusSubHtml = '<span class="s2p-aq-val-degraded s2p-aq-sub-truncate">' +
          escapeHtml(formatRecoveryCountdown(m.runtime_recover_at, state.generatedAt)) + '</span>';
      } else if (m.last_error_at) {
        var ageStr = m.last_error_age_sec != null
          ? formatRelativeAge(m.last_error_age_sec)
          : formatAgeFromIso(m.last_error_at, state.generatedAt);
        var isAuthLast = m.last_error_status === 401 || m.last_error_status === 403 ||
          m.last_error_type === 'authentication_error' || m.last_error_type === 'permission_error';
        var codeLabel = (m.last_error_status && m.last_error_status > 0)
          ? String(m.last_error_status)
          : (m.last_error_type || '错误');
        var textCls = isAuthLast ? 's2p-aq-val-unhealthy' : '';
        var extraTag = isAuthLast ? ' 鉴权' : '';
        var recTag = m.last_error_recovered ? ' <span class="s2p-aq-failover-tag">(切流)</span>' : '';
        statusSubHtml = '<span class="s2p-aq-sub-truncate ' + textCls + '">' +
          escapeHtml(ageStr + ' · ' + codeLabel + extraTag) + recTag + '</span>';
      } else if (m.health_grade === 'healthy') {
        if (m.health_score != null) scoreTitle = ' title="评分（当前窗口 · 不含缓存）"';
        statusSubHtml = escapeHtml(m.health_score != null ? ('评分 ' + m.health_score + ' · 稳定') : '窗口内无异常');
      } else if (m.health_grade === 'insufficient') {
        statusSubHtml = escapeHtml(!opsEnabled ? 'Ops 监控未开' : ('仅 ' + (m.total_requests || 0) + ' 次请求'));
      } else if (m.health_grade === 'idle') {
        statusSubHtml = escapeHtml(!opsEnabled ? 'Ops 监控未开' : '窗口内无请求');
      } else if (m.account_runtime_status === 'error') {
        statusSubHtml = '<span class="s2p-aq-val-unhealthy">账号已暂停调度</span>';
      } else {
        statusSubHtml = '—';
      }

      var micro = itvBadges(m, 'column');
      if (!rtTag) statusMain += micro;
      var dynLineHtml = '';
      var probeHtml = m.probe_recommended
        ? '<span class="s2p-aq-probe-pill" title="低优长时间无流量或测速陈旧，建议复检"><span class="s2p-aq-probe-dot"></span>待复检</span>'
        : '';
      if (rtTag && micro) statusSubHtml = micro + '<span class="s2p-aq-sub-truncate">' + statusSubHtml + '</span>';
      if (m.hysteresis_status === 'insufficient_data') {
        var holdP = m.current_priority != null ? m.current_priority : m.projected_priority;
        dynLineHtml =
          '<div class="s2p-aq-dyn-line">' +
            '<span class="s2p-aq-chip s2p-aq-chip-missing" title="所选激活评分维度暂无有效数据，按策略保持原优先级">缺信号 · 保持' + (holdP != null ? (' P' + escapeHtml(holdP)) : '') + '</span>' +
            probeHtml +
          '</div>';
      } else if (m.dynamic_score != null && m.projected_priority != null) {
        var projHtml = formatPriorityProjHtml(m.current_priority, m.projected_priority, m.priority_delta);
        var tierBadgeHtml = '';
        var breakdown = m.score_breakdown || {};
        var mTierMeta = getV2TierMeta(m.assigned_tier || breakdown.assigned_tier);
        var move = breakdown.tier_transition;
        if (move && mTierMeta && move.target === mTierMeta.code && m.current_priority === m.projected_priority && !m.priority_delta) {
          var effective = getV2TierMeta(move.effective);
          var hint = '';
          if (move.status === 'cooldown' && Number.isFinite(move.remaining_sec) && move.remaining_sec > 0) {
            hint = '冷却 ' + Math.ceil(move.remaining_sec / 60) + 'm';
          } else if (move.status === 'dwell_confirming' && typeof move.progress === 'string' && /^[0-9]{1,6}\/[0-9]{1,6}$/.test(move.progress)) {
            hint = '确认 ' + move.progress;
          }
          if (effective && effective.code !== mTierMeta.code && hint) {
            var pending = escapeHtml('→' + mTierMeta.code + ' · ' + hint);
            statusMain += '<span class="s2p-aq-sub-truncate s2p-aq-failover-tag" title="' + pending + '">' + pending + '</span>';
            mTierMeta = effective;
          }
        }
        if (mTierMeta) {
          var mHsMeta = getV2HealthStateMeta(m.health_state || (m.score_breakdown && m.score_breakdown.health_state));
          var mTierTip = 'Engine v2 离散档位: ' + mTierMeta.label + (mHsMeta ? (' · 健康态: ' + mHsMeta.label) : '');
          tierBadgeHtml = '<span class="s2p-aq-v2-tier-chip ' + mTierMeta.cls + '" title="' + escapeHtml(mTierTip) + '">' + escapeHtml(mTierMeta.code) + '</span>';
        }
        dynLineHtml =
          '<div class="s2p-aq-dyn-line">' +
            tierBadgeHtml +
            '<span class="s2p-aq-dyn-score" title="动态（15m/1h/6h 周期评估 · ' +
              (Array.isArray(breakdown.disabled_dimensions) && breakdown.disabled_dimensions.indexOf('cache_rate') >= 0 ? '缓存已关闭' : '含缓存') + '）">动态 ' + escapeHtml(Math.round(m.dynamic_score)) + '</span>' +
            '<span class="s2p-aq-slash">·</span>' +
            projHtml +
            probeHtml +
          '</div>';
      }
      cellMap.status.innerHTML =
        '<div class="s2p-aq-cell" data-s2p-state="' + ((m.total_requests || 0) === 0 ? 'idle' : 'ready') + '">' +
          '<div class="s2p-aq-cell-main">' + statusMain + '</div>' +
          '<div class="s2p-aq-cell-sub"' + scoreTitle + '>' + statusSubHtml + '</div>' +
          dynLineHtml +
        '</div>';
      cellMap.status.setAttribute('data-s2p-has-data', '1');
    }

    function renderMobileBar(bar, m, failedMsg) {
      if (!m) {
        bar.className = 's2p-aq-mobile-bar';
        if (failedMsg) {
          bar.innerHTML =
            '<div class="s2p-aq-mobile-top" data-s2p-state="error">' +
              '<span class="s2p-aq-val-unhealthy">⚠ ' + escapeHtml(failedMsg) + '</span>' +
              '<button type="button" class="s2p-aq-cell-retry-btn" data-s2p-cell-retry="1">点击重试</button>' +
            '</div>';
          return;
        }
        bar.innerHTML =
          '<div class="s2p-aq-mobile-top" data-s2p-state="loading">' +
            '<span class="s2p-aq-skeleton s2p-aq-sk-main"></span>' +
            '<span class="s2p-aq-mobile-detail-link">质量详情 ›</span>' +
          '</div>';
        return;
      }

      var opsEnabled = state.dataCompleteness.ops_monitoring_enabled !== false;
      bar.className = 's2p-aq-mobile-bar' + (m.health_grade === 'unhealthy' ? ' s2p-aq-mobile-unhealthy' : '');

      var scorePart = m.health_score != null ? ' (' + m.health_score + ')' : '';
      var ttftStr = (m.ttft_sample_count || 0) > 0
        ? (formatLatency(m.ttft_p50_ms) + '/' + formatLatency(m.ttft_p95_ms))
        : ((m.success_count || 0) > 0 ? '非流式' : '—');
      var errStr = !opsEnabled ? '监控未开' : formatRate(m.error_rate_pct, false);
      var errCls = !opsEnabled ? 's2p-aq-val-degraded' : getErrorRateColorClass(m);
      var mCacheTot = Number(m.cache_total_input_tokens) || 0;
      var mCacheRead = Number(m.cache_read_tokens) || 0;
      var mCacheStr = (mCacheTot > 0 && m.cache_hit_rate_pct != null && isFinite(Number(m.cache_hit_rate_pct)))
        ? (Number(m.cache_hit_rate_pct).toFixed(1) + '%')
        : '—';
      var mCacheCls = getCacheRateColorClass(m);
      var mTpsTh = getTPSThresholds();
      var mTpsN = Number(m.tps_sample_count) || 0;
      var mHasTps = mTpsN > 0 && m.tps_effective != null && isFinite(Number(m.tps_effective));
      var mTpsTier = getTPSVisualTier(m.tps_effective, mTpsN, mTpsTh);
      var mTpsStr = mHasTps ? (Number(m.tps_effective).toFixed(1) + 't/s') : '—';

      var bottomParts = [];
      if ((m.total_requests || 0) > 0) {
        bottomParts.push('<span>' + escapeHtml((m.error_count || 0) + '/' + m.total_requests) + '</span>');
        var chips = renderMeceChipsHtml(m, 3);
        if (chips) bottomParts.push(chips);
      } else {
        bottomParts.push('<span>窗口内无请求</span>');
      }
      if (mCacheTot > 0) {
        bottomParts.push('<span>缓存读 ' + escapeHtml(formatCompactTokens(mCacheRead) + '/' + formatCompactTokens(mCacheTot)) + '</span>');
      }
      if (m.runtime_recover_at) {
        bottomParts.push('<span class="s2p-aq-val-degraded">' + escapeHtml(formatRecoveryCountdown(m.runtime_recover_at, state.generatedAt)) + '</span>');
      } else if (m.last_error_at) {
        var age = m.last_error_age_sec != null ? formatRelativeAge(m.last_error_age_sec) : formatAgeFromIso(m.last_error_at, state.generatedAt);
        bottomParts.push('<span>最近 ' + escapeHtml(age + (m.last_error_status ? ' ' + m.last_error_status : '')) + '</span>');
      }

      bar.innerHTML =
        '<div class="s2p-aq-mobile-top">' +
          '<div class="s2p-aq-mobile-metrics">' +
            renderHealthBadgeHtml(m.health_grade) +
            (scorePart ? '<span class="s2p-aq-rate-sub">' + escapeHtml(scorePart) + '</span>' : '') +
            '<span>TTFT ' + escapeHtml(ttftStr) + '</span>' +
            '<span class="' + mTpsTier.valCls + '">TPS ' + escapeHtml(mTpsStr) + '</span>' +
            '<span class="' + errCls + '">错率 ' + escapeHtml(errStr) + '</span>' +
            '<span class="' + mCacheCls + '">缓存 ' + escapeHtml(mCacheStr) + '</span>' +
          '</div>' +
          '<span class="s2p-aq-mobile-detail-link">详情 ›</span>' +
        '</div>' +
        '<div class="s2p-aq-mobile-bottom">' + bottomParts.join('') + '</div>';
    }

    function applyRowVisualClasses(el, m, isCard) {
      var dimClass = isCard ? 's2p-aq-card-dimmed' : 's2p-aq-row-dimmed';
      if (!isCard) {
        var isUnhealthy = !!(m && (m.health_grade === 'unhealthy' || (m.error_auth_count || 0) >= 1));
        el.classList.toggle('s2p-aq-row-unhealthy', isUnhealthy);
      }

      if (!state.focusGrade) {
        el.classList.remove(dimClass);
        return;
      }
      if (!m) {
        el.classList.add(dimClass);
        return;
      }
      var match = false;
      if (state.focusGrade === 'other') {
        match = (m.health_grade === 'idle' || m.health_grade === 'insufficient');
      } else {
        match = (m.health_grade === state.focusGrade);
      }
      el.classList.toggle(dimClass, !match);
    }

    /* -------------------- Top Toolbar -------------------- */

    function createToolbarElement() {
      var el = document.createElement('div');
      el.className = 's2p-aq-toolbar';
      el.setAttribute('data-s2p-plugin', PLUGIN_ID);
      el.setAttribute('data-s2p-role', 'toolbar');

      el.addEventListener('click', function (e) {
        var target = e.target;
        var winBtn = target.closest('[data-s2p-win]');
        if (winBtn) {
          var w = winBtn.getAttribute('data-s2p-win');
          if (w && WINDOWS.indexOf(w) !== -1 && w !== state.window) {
            onWindowChange(w);
          }
          return;
        }
        var pillBtn = target.closest('[data-s2p-focus]');
        if (pillBtn && !pillBtn.disabled) {
          var g = pillBtn.getAttribute('data-s2p-focus');
          state.focusGrade = state.focusGrade === g ? null : g;
          renderToolbar();
          syncDOM();
          return;
        }
        var grpOpenBtn = target.closest('[data-s2p-grp-open-topology="1"]');
        if (grpOpenBtn) {
          openSchedPanel('overview', { expandTopology: true, scrollToTopology: true });
          return;
        }
        var actionBtn = target.closest('[data-s2p-action]');
        if (actionBtn) {
          var act = actionBtn.getAttribute('data-s2p-action');
          if (act === 'refresh' || act === 'retry') {
            state.authPaused = false;
            state.lastError = null;
            state.failedIds.clear();
            state.cacheEpoch += 1;
            renderToolbar();
            syncDOM();
            triggerBatchFetch(true);
            loadToolbarOverviewSilent(true);
            loadDiagnosticsSilent(true);
          } else if (act === 'diag-popover') {
            toggleDiagPopover(actionBtn);
          } else if (act === 'ranking') {
            toggleRankingPopover(actionBtn);
          } else if (act === 'ranking-cache') {
            if (state.diagPopoverOpen) closeDiagPopover(false);
            if (state.popoverOpen && state.popoverTab === 'cache') {
              closePopover();
            } else {
              state.popoverTab = 'cache';
              state.popoverOpen = true;
              renderToolbar();
              renderPopover(actionBtn);
            }
          } else if (act === 'ranking-tps') {
            if (state.diagPopoverOpen) closeDiagPopover(false);
            if (state.popoverOpen && state.popoverTab === 'tps') {
              closePopover();
            } else {
              state.popoverTab = 'tps';
              state.popoverOpen = true;
              renderToolbar();
              renderPopover(actionBtn);
            }
          } else if (act === 'sched-panel') {
            openSchedPanel('daily');
          } else if (act === 'open-dim-settings') {
            navigateToRoute(HOST_DOM.routes.settings, SETTINGS_HASH);
          } else if (act === 'config') {
            openConfigModal();
          }
        }
      });

      el.addEventListener('change', function (e) {
        var target = e.target;
        if (target && target.getAttribute('data-s2p-toggle') === 'failover') {
          abortAllBatchControllers();
          state.includeRecovered = !!target.checked;
          writeStorage(STORAGE_KEY_FAILOVER, state.includeRecovered ? 'true' : 'false');
          state.metricsCache.clear();
          state.failedIds.clear();
          state.inFlightIds.clear();
          state.cacheEpoch += 1;
          renderToolbar();
          syncDOM();
          triggerBatchFetch(true);
          if (state.drawerAccountId) {
            fetchDrawerDetail(state.drawerAccountId);
          }
        }
      });

      return el;
    }

    function onWindowChange(newWin) {
      abortAllBatchControllers();
      state.window = newWin;
      writeStorage(STORAGE_KEY_WINDOW, newWin);
      state.metricsCache.clear();
      state.failedIds.clear();
      state.inFlightIds.clear();
      state.cacheEpoch += 1;
      renderToolbar();
      syncDOM();
      triggerBatchFetch(true);
      if (state.drawerAccountId) {
        fetchDrawerDetail(state.drawerAccountId);
      }
    }

    function computeVisibleSummary() {
      var counts = {
        unhealthy: 0,
        degraded: 0,
        healthy: 0,
        other: 0,
        cacheReadSum: 0,
        cacheTotalSum: 0,
        cacheAvgPct: null,
        tpsWeightedSum: 0,
        tpsSampleSum: 0,
        tpsAvg: null,
        lowTpsCount: 0
      };
      var tpsTh = getTPSThresholds();
      for (var i = 0; i < state.visibleIds.length; i++) {
        var m = state.metricsCache.get(state.visibleIds[i]);
        if (!m) continue;
        if (m.health_grade === 'unhealthy') counts.unhealthy++;
        else if (m.health_grade === 'degraded') counts.degraded++;
        else if (m.health_grade === 'healthy') counts.healthy++;
        else counts.other++;
        var cTot = Number(m.cache_total_input_tokens) || 0;
        if (cTot > 0) {
          counts.cacheReadSum += Number(m.cache_read_tokens) || 0;
          counts.cacheTotalSum += cTot;
        }
        var tN = Number(m.tps_sample_count) || 0;
        if (tN > 0 && m.tps_effective != null && isFinite(Number(m.tps_effective))) {
          var tv = Number(m.tps_effective);
          counts.tpsWeightedSum += tv * tN;
          counts.tpsSampleSum += tN;
          if (tN >= tpsTh.min_samples && tv < tpsTh.warn_tps) {
            counts.lowTpsCount++;
          }
        }
      }
      if (counts.cacheTotalSum > 0) {
        counts.cacheAvgPct = (counts.cacheReadSum / counts.cacheTotalSum) * 100;
      }
      if (counts.tpsSampleSum > 0) {
        counts.tpsAvg = counts.tpsWeightedSum / counts.tpsSampleSum;
      }
      return counts;
    }

    function buildSummaryKey(counts) {
      var cacheTag = (counts.cacheTotalSum > 0 && counts.cacheAvgPct != null)
        ? (counts.cacheAvgPct.toFixed(1) + ':' + counts.cacheTotalSum + ':' + ((state.popoverOpen && state.popoverTab === 'cache') ? '1' : '0'))
        : 'none';
      var tpsTag = (counts.tpsSampleSum > 0 && counts.tpsAvg != null)
        ? (counts.tpsAvg.toFixed(1) + ':' + counts.lowTpsCount + ':' + ((state.popoverOpen && state.popoverTab === 'tps') ? '1' : '0'))
        : 'none';
      return counts.unhealthy + '|' + counts.degraded + '|' + counts.healthy + '|' + counts.other + '|' + (state.focusGrade || '') + '|' + cacheTag + '|' + tpsTag;
    }

    function renderTPSAvgPillHtml(counts) {
      if (!counts || !(counts.tpsSampleSum > 0) || counts.tpsAvg === null || counts.tpsAvg === undefined) {
        return '';
      }
      var th = getTPSThresholds();
      var pillTone = getTPSVisualTier(counts.tpsAvg, counts.tpsSampleSum, th).pillTone;
      var activeCls = (state.popoverOpen && state.popoverTab === 'tps') ? ' s2p-aq-pill-active' : '';
      var lowNote = counts.lowTpsCount > 0 ? (' · ' + counts.lowTpsCount + ' 个低于 ' + th.warn_tps + ' TPS') : '';
      var pageRows = state.visibleIds ? state.visibleIds.length : 0;
      var tip = '本页（当前分页 ' + pageRows + ' 个账号）样本加权平均输出速度（有效样本 ' + counts.tpsSampleSum + ' 条' + lowNote + '；推理/伪流式已自动回退 E2E），点击打开本页 TPS 速度排行';
      return '<button type="button" class="s2p-aq-pill s2p-aq-tps-avg-pill ' + pillTone + activeCls + '" data-s2p-action="ranking-tps" title="' + escapeHtml(tip) + '">' +
        '本页 TPS ' + escapeHtml(counts.tpsAvg.toFixed(1)) + (counts.lowTpsCount > 0 ? (' (慢' + counts.lowTpsCount + ')') : '') +
      '</button>';
    }

    function renderCacheAvgPillHtml(counts) {
      if (!counts || !(counts.cacheTotalSum > 0) || counts.cacheAvgPct === null || counts.cacheAvgPct === undefined) {
        return '';
      }
      var th = getCacheThresholds();
      var pillTone = getCacheVisualTier(counts.cacheAvgPct, counts.cacheTotalSum, th).pillTone;
      var activeCls = (state.popoverOpen && state.popoverTab === 'cache') ? ' s2p-aq-pill-active' : '';
      var pageRows = state.visibleIds ? state.visibleIds.length : 0;
      var tip = '本页（当前分页 ' + pageRows + ' 个账号）按输入 Token 加权的平均缓存命中率（缓存读 ' + formatCompactTokens(counts.cacheReadSum) + ' / 总输入 ' + formatCompactTokens(counts.cacheTotalSum) + '，分母含写缓存 cache_creation，即真实节省率口径），点击打开本页缓存率排行';
      return '<button type="button" class="s2p-aq-pill s2p-aq-cache-avg-pill ' + pillTone + activeCls + '" data-s2p-action="ranking-cache" title="' + escapeHtml(tip) + '">' +
        '本页缓存 ' + escapeHtml(counts.cacheAvgPct.toFixed(1) + '%') +
      '</button>';
    }

    function getRefreshLabelText() {
      if (state.isFetching) return '刷新中';
      var secs = getEffectiveRefreshSeconds();
      if (secs <= 0 || state.authPaused) return '刷新';
      var remain = Math.max(0, Math.ceil((state.nextRefreshAt - Date.now()) / 1000));
      return remain + 's';
    }

    function renderToolbar() {
      if (!state.toolbarEl) return;
      var counts = computeVisibleSummary();
      state.lastSummaryKey = buildSummaryKey(counts);
      var opsEnabled = state.dataCompleteness.ops_monitoring_enabled !== false;

      var winHtml = WINDOWS.map(function (w) {
        var active = w === state.window ? ' s2p-aq-active' : '';
        return '<button type="button" class="s2p-aq-seg-btn' + active + '" data-s2p-win="' + w + '">' + w + '</button>';
      }).join('');

      var pillsHtml =
        renderSummaryPill('unhealthy', '异常', counts.unhealthy, 's2p-aq-pill-unhealthy') +
        renderSummaryPill('degraded', '降级', counts.degraded, 's2p-aq-pill-degraded') +
        renderSummaryPill('healthy', '健康', counts.healthy, 's2p-aq-pill-healthy') +
        renderSummaryPill('other', '空闲/样本不足', counts.other, 's2p-aq-pill-other') +
        renderTPSAvgPillHtml(counts) +
        renderCacheAvgPillHtml(counts);

      var errChipHtml = state.lastError
        ? '<button type="button" class="s2p-aq-err-chip" data-s2p-action="retry">⚠ ' + escapeHtml(state.lastError) + ' · 点击重试</button>'
        : '';

      var opsBannerHtml = !opsEnabled
        ? '<div class="s2p-aq-ops-banner">' +
            '<span class="s2p-aq-ops-banner-icon">⚠</span>' +
            '<span>' + escapeHtml(state.dataCompleteness.warning || 'Sub2API 当前已关闭 Ops 监控，错误率数据暂缺（TTFT 延迟仍正常统计）。请前往「系统设置 → 运维监控」开启。') + '</span>' +
          '</div>'
        : '';

      var spinCls = state.isFetching ? ' s2p-aq-spin' : '';
      var dimModePillHtml = '';
      if (state.config && state.config.scoring && state.config.scoring.enabled) {
        var dimSum = getActiveDimensionsSummary(state.config.scoring.dimensions);
        if (!dimSum.isAll) {
          dimModePillHtml =
            '<button type="button" class="s2p-aq-dim-mode-pill" data-s2p-action="open-dim-settings" title="当前实时动态调度仅启用部分评分维度（硬护栏与每日充值评估仍保持全维），点击前往系统设置调整">' +
              '调度: ' + escapeHtml(dimSum.shortText) +
            '</button>';
        }
      }

      state.toolbarEl.innerHTML =
        '<div class="s2p-aq-toolbar-main">' +
          '<div class="s2p-aq-toolbar-left">' +
            '<span class="s2p-aq-brand"><span class="s2p-aq-brand-dot"></span><span>账号质量</span></span>' +
            '<div class="s2p-aq-seg" role="group" aria-label="统计时间窗口">' + winHtml + '</div>' +
            '<label class="s2p-aq-toggle" title="开启后将账号触发 Failover 切流后已恢复的失败也计入错误率，便于发现隐性故障账号">' +
              '<input type="checkbox" data-s2p-toggle="failover"' + (state.includeRecovered ? ' checked' : '') + ' />' +
              '<span>含切流失败</span>' +
            '</label>' +
          '</div>' +
          '<div class="s2p-aq-toolbar-right">' +
            errChipHtml +
            '<div class="s2p-aq-summary-group" data-s2p-summary-group="1">' +
              '<span class="s2p-aq-summary-label">本页:</span>' +
              pillsHtml +
            '</div>' +
            '<span class="s2p-aq-divider"></span>' +
            renderToolbarDiagPillHtml() +
            '<button type="button" class="s2p-aq-btn' + (state.popoverOpen ? ' s2p-aq-btn-active' : '') + '" data-s2p-action="ranking" title="查看本页账号质量排行">本页排行</button>' +
            dimModePillHtml +
            renderToolbarGroupCapacityPillHtml() +
            '<button type="button" class="s2p-aq-btn' + (sched.open ? ' s2p-aq-btn-active' : '') + '" data-s2p-action="sched-panel" title="打开智能动态评分调度与周期质量评估面板">智能调度 / 周期评估</button>' +
            '<button type="button" class="s2p-aq-btn s2p-aq-btn-icon" data-s2p-action="config" title="质量阈值与刷新设置">⚙</button>' +
            '<button type="button" class="s2p-aq-btn" data-s2p-action="refresh" data-s2p-refresh-btn="1" title="立即刷新本页账号质量">' +
              '<span class="s2p-aq-refresh-ico' + spinCls + '">↻</span>' +
              '<span data-s2p-refresh-label="1">' + escapeHtml(getRefreshLabelText()) + '</span>' +
            '</button>' +
          '</div>' +
        '</div>' +
        opsBannerHtml;
    }

    function renderSummaryPill(key, label, count, cls) {
      var active = state.focusGrade === key ? ' s2p-aq-pill-active' : '';
      var disabled = (count === 0 && state.focusGrade !== key) ? ' disabled' : '';
      return '<button type="button" class="s2p-aq-pill ' + cls + active + '" data-s2p-focus="' + key + '"' + disabled + '>' +
        escapeHtml(label + ' ' + count) +
      '</button>';
    }

    function updateToolbarSummaryPills() {
      if (!state.toolbarEl) return;
      var group = state.toolbarEl.querySelector('[data-s2p-summary-group="1"]');
      if (!group) return;
      var counts = computeVisibleSummary();
      var summaryKey = buildSummaryKey(counts);
      if (summaryKey === state.lastSummaryKey) return;
      state.lastSummaryKey = summaryKey;
      group.innerHTML =
        '<span class="s2p-aq-summary-label">本页:</span>' +
        renderSummaryPill('unhealthy', '异常', counts.unhealthy, 's2p-aq-pill-unhealthy') +
        renderSummaryPill('degraded', '降级', counts.degraded, 's2p-aq-pill-degraded') +
        renderSummaryPill('healthy', '健康', counts.healthy, 's2p-aq-pill-healthy') +
        renderSummaryPill('other', '空闲/样本不足', counts.other, 's2p-aq-pill-other') +
        renderTPSAvgPillHtml(counts) +
        renderCacheAvgPillHtml(counts);
    }

    function updateRefreshButtonUI() {
      if (!state.toolbarEl) return;
      var btn = state.toolbarEl.querySelector('[data-s2p-refresh-btn="1"]');
      if (!btn) return;
      var ico = btn.querySelector('.s2p-aq-refresh-ico');
      var lbl = btn.querySelector('[data-s2p-refresh-label="1"]');
      if (ico) ico.classList.toggle('s2p-aq-spin', !!state.isFetching);
      if (lbl) lbl.textContent = getRefreshLabelText();
    }

    /* -------------------- Portal Container -------------------- */

    function ensurePortal() {
      if (state.portalEl && state.portalEl.isConnected) return state.portalEl;
      var portal = document.createElement('div');
      portal.id = 's2p-aq-portal';
      portal.className = 's2p-aq-portal';
      portal.setAttribute('data-s2p-plugin', PLUGIN_ID);
      document.body.appendChild(portal);
      state.portalEl = portal;
      return portal;
    }

    /* -------------------- Hover Tooltip -------------------- */

    function showTooltipForCell(cellEl) {
      var accountId = cellEl.getAttribute('data-s2p-account-id');
      if (!accountId) return;
      var m = state.metricsCache.get(accountId);
      if (!m) return;

      var portal = ensurePortal();
      if (!state.tooltipEl || !state.tooltipEl.isConnected) {
        state.tooltipEl = document.createElement('div');
        state.tooltipEl.className = 's2p-aq-tooltip';
        state.tooltipEl.setAttribute('data-s2p-plugin', PLUGIN_ID);
        portal.appendChild(state.tooltipEl);
      }

      var opsEnabled = state.dataCompleteness.ops_monitoring_enabled !== false;
      var reasons = Array.isArray(m.health_reasons) ? m.health_reasons : [];
      var reasonsHtml = '';
      if (reasons.length > 0) {
        reasonsHtml = '<div class="s2p-aq-tt-section"><div class="s2p-aq-tt-reasons">' +
          reasons.map(function (code) {
            var r = describeReason(code, m, state.thresholds);
            var dotColor = r.level === 'unhealthy'
              ? 'var(--s2p-unhealthy-dot)'
              : (r.level === 'degraded' ? 'var(--s2p-degraded-dot)' : 'var(--s2p-neutral-fg)');
            return '<div class="s2p-aq-tt-reason">' +
              '<span class="s2p-aq-tt-reason-dot" style="background-color:' + dotColor + '"></span>' +
              '<span>' + escapeHtml(r.text) + '</span>' +
            '</div>';
          }).join('') +
        '</div></div>';
      }

      var streamNote = (m.success_count || 0) > 0
        ? ('流式样本 ' + (m.ttft_sample_count || 0) + ' / ' + m.success_count)
        : '无成功样本';

      var chipsHtml = renderMeceChipsHtml(m, 6);

      var lastErrHtml = '';
      if (m.last_error_at) {
        var age = m.last_error_age_sec != null
          ? formatRelativeAge(m.last_error_age_sec)
          : formatAgeFromIso(m.last_error_at, state.generatedAt);
        lastErrHtml =
          '<div class="s2p-aq-tt-section">' +
            '<div class="s2p-aq-tt-err-box">' +
              '<div class="s2p-aq-tt-row" style="margin-top:0">' +
                '<strong>最近异常 · ' + escapeHtml(age) + '</strong>' +
                '<span>' + escapeHtml((m.last_error_status ? 'HTTP ' + m.last_error_status : (m.last_error_type || '错误')) + (m.last_error_recovered ? ' (切流恢复)' : '')) + '</span>' +
              '</div>' +
              (m.last_error_summary ? '<div class="s2p-aq-tt-err-msg">' + escapeHtml(m.last_error_summary) + '</div>' : '') +
            '</div>' +
          '</div>';
      }

      var dynSectionHtml = '';
      if (m.dynamic_score != null || m.hysteresis_status === 'insufficient_data') {
        var latSrcText = formatLatencySource(m.latency_source);
        var latValText = m.latency_ms_latest != null
          ? (formatLatency(m.latency_ms_latest) + ' (' + latSrcText + (m.latency_ms_age_sec != null ? ' · ' + formatRelativeAge(m.latency_ms_age_sec) : '') + ')')
          : latSrcText;
        var bdHtml = '';
        if (m.score_breakdown) {
          var ttRows = extractDimBreakdownRows(m.score_breakdown, state.config && state.config.scoring);
          bdHtml =
            '<div class="s2p-aq-tt-grid s2p-aq-tt-dim-grid" style="margin-top:5px">' +
              ttRows.map(function (r) {
                if (!r.enabled) {
                  return '<div class="s2p-aq-tt-kv s2p-aq-tt-kv-disabled">' +
                    '<span class="s2p-aq-tt-k">' + escapeHtml(r.shortLabel) + '</span>' +
                    '<span class="s2p-aq-dim-off-txt">关闭</span>' +
                  '</div>';
                }
                if (!r.available) {
                  return '<div class="s2p-aq-tt-kv s2p-aq-tt-kv-nodata">' +
                    '<span class="s2p-aq-tt-k">' + escapeHtml(r.shortLabel) + '</span>' +
                    '<span class="s2p-aq-dim-nodata-txt">无数据</span>' +
                  '</div>';
                }
                var valStr = r.score != null ? String(Math.round(r.score)) : '—';
                var wTag = r.weightPct != null ? (' <span class="s2p-aq-tt-dim-w">' + r.weightPct + '%</span>') : '';
                return '<div class="s2p-aq-tt-kv">' +
                  '<span class="s2p-aq-tt-k">' + escapeHtml(r.shortLabel) + '</span>' +
                  '<span class="s2p-aq-tt-v">' + escapeHtml(valStr) + wTag + '</span>' +
                '</div>';
              }).join('') +
            '</div>';
        }
        var ttPrioHtml = m.hysteresis_status === 'insufficient_data'
          ? ('<span class="s2p-aq-chip s2p-aq-chip-missing">缺信号 · 保持' + (m.current_priority != null ? (' P' + escapeHtml(m.current_priority)) : '') + '</span>')
          : ('<span>优先级 ' + formatPriorityProjHtml(m.current_priority, m.projected_priority, m.priority_delta) + '</span>');
        var ttScoreHtml = m.hysteresis_status === 'insufficient_data'
          ? '<span>动态评分 <strong class="s2p-aq-val-muted">缺信号</strong></span>'
          : ('<span>动态评分 <strong>' + escapeHtml(Number(m.dynamic_score).toFixed(1)) + '</strong></span>');
        dynSectionHtml =
          '<div class="s2p-aq-tt-section">' +
            '<div class="s2p-aq-tt-row" style="margin-top:0">' +
              ttScoreHtml +
              ttPrioHtml +
            '</div>' +
            '<div class="s2p-aq-tt-row">' +
              '<span class="s2p-aq-tt-k">测速 LatencyMS: ' + escapeHtml(latValText) + '</span>' +
              (m.probe_recommended ? '<span class="s2p-aq-probe-pill"><span class="s2p-aq-probe-dot"></span>待复检</span>' : '') +
            '</div>' +
            bdHtml +
          '</div>';
      }

      var ttTpsSectionHtml = '';
      var ttTpsTh = getTPSThresholds();
      var ttTpsN = Number(m.tps_sample_count) || 0;
      var ttTpsEff = m.tps_effective;
      var ttTpsPen = getEffectiveMetricTPSPenalty(m);
      if (ttTpsN > 0 && ttTpsEff != null && isFinite(Number(ttTpsEff))) {
        var ttTpsTier = getTPSVisualTier(ttTpsEff, ttTpsN, ttTpsTh);
        var ttTpsBadge = ttTpsTier.badgeText
          ? ' <span class="s2p-aq-cgrade ' + ttTpsTier.badgeCls + '">' + escapeHtml(ttTpsTier.badgeText) + '</span>'
          : '';
        var ttTpsPenHtml = (ttTpsTh.enabled && ttTpsPen > 0)
          ? '<div class="s2p-aq-tt-row"><span class="s2p-aq-val-unhealthy" style="font-weight:600">低速扣分: -' + escapeHtml(ttTpsPen.toFixed(1)) + ' 分</span><span class="s2p-aq-tt-k">扣分线 &lt; ' + escapeHtml(ttTpsTh.warn_tps) + ' TPS</span></div>'
          : '';
        ttTpsSectionHtml =
          '<div class="s2p-aq-tt-section">' +
            '<div class="s2p-aq-tt-row" style="margin-top:0">' +
              '<span>输出速度 (TPS) <span class="s2p-aq-tt-dim-w">正常 ≥' + escapeHtml(ttTpsTh.good_tps) + ' · 扣分 &lt;' + escapeHtml(ttTpsTh.warn_tps) + '</span></span>' +
              '<span><strong class="' + ttTpsTier.valCls + '">' + escapeHtml(formatTPS(ttTpsEff)) + '</strong>' + ttTpsBadge + '</span>' +
            '</div>' +
            '<div class="s2p-aq-tt-grid s2p-aq-tt-grid-3" style="margin-top:4px">' +
              '<div class="s2p-aq-tt-kv"><span class="s2p-aq-tt-k">P50</span><span class="s2p-aq-tt-v">' + escapeHtml(formatTPS(m.tps_p50, false)) + '</span></div>' +
              '<div class="s2p-aq-tt-kv"><span class="s2p-aq-tt-k">加权均值</span><span class="s2p-aq-tt-v">' + escapeHtml(formatTPS(m.tps_avg, false)) + '</span></div>' +
              '<div class="s2p-aq-tt-kv"><span class="s2p-aq-tt-k">样本/输出</span><span class="s2p-aq-tt-v">' + escapeHtml(ttTpsN + ' · ' + formatCompactTokens(m.output_tokens || 0)) + '</span></div>' +
            '</div>' +
            '<div class="s2p-aq-tt-row"><span class="s2p-aq-tt-k">统计口径: ' + escapeHtml(formatTPSSource(m.tps_source)) + '</span></div>' +
            ttTpsPenHtml +
          '</div>';
      }

      var ttCacheSectionHtml = '';
      var ttCacheTh = getCacheThresholds();
      var ttCacheTot = Number(m.cache_total_input_tokens) || 0;
      var ttCacheRead = Number(m.cache_read_tokens) || 0;
      var ttCacheCreate = Number(m.cache_creation_tokens) || 0;
      var ttCacheUncached = Number(m.input_tokens) || Math.max(0, ttCacheTot - ttCacheRead - ttCacheCreate);
      if (ttCacheTot > 0 && m.cache_hit_rate_pct != null && isFinite(Number(m.cache_hit_rate_pct))) {
        var ttReadPct = (ttCacheRead * 100 / ttCacheTot);
        var ttCreatePct = (ttCacheCreate * 100 / ttCacheTot);
        var ttUncachedPct = Math.max(0, 100 - ttReadPct - ttCreatePct);
        var ttCacheTier = getCacheVisualTier(m.cache_hit_rate_pct, ttCacheTot, ttCacheTh);
        var ttGradeBadge = ttCacheTier.badgeText
          ? ' <span class="s2p-aq-cgrade ' + ttCacheTier.badgeCls + '">' + escapeHtml(ttCacheTier.badgeText) + '</span>'
          : '';
        var ttHasElig = m.cache_eligible_hit_rate_pct != null && isFinite(Number(m.cache_eligible_hit_rate_pct));
        var ttEligRowHtml = ttHasElig
          ? '<div class="s2p-aq-tt-row">' +
              '<span class="s2p-aq-tt-k">全量口径 ' + escapeHtml(Number(m.cache_hit_rate_pct).toFixed(2) + '%') + ' · 可缓存口径 (评分基准) <strong class="' + getCacheRateColorClassRaw(m.cache_eligible_hit_rate_pct, m.cache_eligible_input_tokens || ttCacheTot, ttCacheTh) + '">' + escapeHtml(Number(m.cache_eligible_hit_rate_pct).toFixed(2) + '%') + '</strong></span>' +
            '</div>'
          : '';
        var ttDiagHint = buildCacheDiagnosticHint(m.cache_hit_rate_pct, ttCacheCreate, ttCacheTot, ttCacheTh);
        var ttDiagHtml = ttDiagHint ? '<div class="s2p-aq-cache-diag-hint">' + escapeHtml(ttDiagHint) + '</div>' : '';
        ttCacheSectionHtml =
          '<div class="s2p-aq-tt-section">' +
            '<div class="s2p-aq-tt-row" style="margin-top:0">' +
              '<span>缓存命中率 <span class="s2p-aq-tt-dim-w">阈值 ' + escapeHtml(ttCacheTh.good_pct + '% / ' + ttCacheTh.warn_pct + '%') + '</span></span>' +
              '<span><strong class="' + ttCacheTier.valCls + '">' + escapeHtml(Number(m.cache_hit_rate_pct).toFixed(2) + '%') + '</strong>' + ttGradeBadge + '</span>' +
            '</div>' +
            ttEligRowHtml +
            renderCacheStackBarHtml(ttCacheRead, ttCacheCreate, ttCacheUncached, ttCacheTot, 's2p-aq-tt-cache-bar') +
            '<div class="s2p-aq-tt-grid s2p-aq-tt-grid-3" style="margin-top:5px">' +
              '<div class="s2p-aq-tt-kv"><span class="s2p-aq-tt-k"><span class="s2p-aq-cache-dot" style="background:#10b981"></span>缓存读</span><span class="s2p-aq-tt-v">' + escapeHtml(formatCompactTokens(ttCacheRead)) + ' <span class="s2p-aq-tt-dim-w">' + ttReadPct.toFixed(0) + '%</span></span></div>' +
              '<div class="s2p-aq-tt-kv"><span class="s2p-aq-tt-k"><span class="s2p-aq-cache-dot" style="background:#0ea5e9"></span>缓存写</span><span class="s2p-aq-tt-v">' + escapeHtml(formatCompactTokens(ttCacheCreate)) + ' <span class="s2p-aq-tt-dim-w">' + ttCreatePct.toFixed(0) + '%</span></span></div>' +
              '<div class="s2p-aq-tt-kv"><span class="s2p-aq-tt-k"><span class="s2p-aq-cache-dot" style="background:#94a3b8"></span>未命中输入</span><span class="s2p-aq-tt-v">' + escapeHtml(formatCompactTokens(ttCacheUncached)) + ' <span class="s2p-aq-tt-dim-w">' + ttUncachedPct.toFixed(0) + '%</span></span></div>' +
            '</div>' +
            '<div class="s2p-aq-tt-row"><span class="s2p-aq-tt-k">口径说明: 分母含写缓存 cache_creation（真实节省率口径）</span></div>' +
            ttDiagHtml +
          '</div>';
      } else {
        ttCacheSectionHtml =
          '<div class="s2p-aq-tt-section">' +
            '<div class="s2p-aq-tt-row" style="margin-top:0">' +
              '<span>缓存命中率</span>' +
              '<span class="s2p-aq-val-muted">无缓存数据</span>' +
            '</div>' +
          '</div>';
      }

      state.tooltipEl.innerHTML =
        '<div class="s2p-aq-tt-head">' +
          '<div class="s2p-aq-tt-head-left">' +
            renderHealthBadgeHtml(m.health_grade) +
            (m.health_score != null ? '<span class="s2p-aq-tt-score">' + m.health_score + ' 分</span>' : '') +
          '</div>' +
          '<span class="s2p-aq-tt-win">' + escapeHtml(WINDOW_LABELS[state.window] || state.window) + '</span>' +
        '</div>' +
        reasonsHtml +
        dynSectionHtml +
        '<div class="s2p-aq-tt-section">' +
          '<div class="s2p-aq-tt-grid">' +
            '<div class="s2p-aq-tt-kv"><span class="s2p-aq-tt-k">TTFT Avg</span><span class="s2p-aq-tt-v">' + escapeHtml(formatLatency(m.ttft_avg_ms)) + '</span></div>' +
            '<div class="s2p-aq-tt-kv"><span class="s2p-aq-tt-k">TTFT P50</span><span class="s2p-aq-tt-v">' + escapeHtml(formatLatency(m.ttft_p50_ms)) + '</span></div>' +
            '<div class="s2p-aq-tt-kv"><span class="s2p-aq-tt-k">TTFT P95</span><span class="s2p-aq-tt-v ' + getTtftColorClass(m) + '">' + escapeHtml(formatLatency(m.ttft_p95_ms)) + '</span></div>' +
            '<div class="s2p-aq-tt-kv"><span class="s2p-aq-tt-k">TTFT P99</span><span class="s2p-aq-tt-v">' + escapeHtml(formatLatency(m.ttft_p99_ms)) + '</span></div>' +
          '</div>' +
          '<div class="s2p-aq-tt-row">' +
            '<span class="s2p-aq-tt-k">总耗时 P50 / P95: ' + escapeHtml(formatLatency(m.duration_p50_ms) + ' / ' + formatLatency(m.duration_p95_ms)) + '</span>' +
            '<span class="s2p-aq-tt-k">' + escapeHtml(streamNote) + '</span>' +
          '</div>' +
        '</div>' +
        ttTpsSectionHtml +
        ttCacheSectionHtml +
        '<div class="s2p-aq-tt-section">' +
          '<div class="s2p-aq-tt-row" style="margin-top:0">' +
            '<span>总尝试 <strong>' + (m.total_requests || 0) + '</strong> · 成功 <strong>' + (m.success_count || 0) + '</strong></span>' +
            '<span>错误率 <strong class="' + (opsEnabled ? getErrorRateColorClass(m) : 's2p-aq-val-degraded') + '">' +
              escapeHtml(opsEnabled ? formatRate(m.error_rate_pct, true) : '监控未开') + '</strong></span>' +
          '</div>' +
          '<div class="s2p-aq-tt-row">' +
            '<span class="s2p-aq-tt-k">客户端可见错误: ' + (m.client_visible_error_count || 0) + '</span>' +
            '<span class="s2p-aq-tt-k">已恢复 Failover: ' + (m.recovered_failover_count || 0) + '</span>' +
          '</div>' +
          (chipsHtml ? '<div class="s2p-aq-tt-chips">' + chipsHtml + '</div>' : '') +
        '</div>' +
        lastErrHtml +
        '<div class="s2p-aq-tt-foot">点击单元格查看完整趋势、模型拆分与错误日志 →</div>';

      // Position with Smart Flip
      state.tooltipEl.classList.remove('s2p-aq-visible');
      state.tooltipEl.style.left = '-9999px';
      state.tooltipEl.style.top = '-9999px';
      var rect = cellEl.getBoundingClientRect();
      var ttRect = state.tooltipEl.getBoundingClientRect();
      var vw = window.innerWidth;
      var vh = window.innerHeight;
      var margin = 10;

      var left = rect.right + margin;
      if (left + ttRect.width > vw - margin) {
        left = rect.left - ttRect.width - margin;
      }
      if (left < margin) {
        left = Math.max(margin, vw - ttRect.width - margin);
      }

      var top = rect.top - 8;
      if (top + ttRect.height > vh - margin) {
        top = vh - ttRect.height - margin;
      }
      if (top < margin) top = margin;

      state.tooltipEl.style.left = Math.round(left) + 'px';
      state.tooltipEl.style.top = Math.round(top) + 'px';
      state.tooltipEl.classList.add('s2p-aq-visible');
    }

    function hideTooltip() {
      if (state.tooltipShowTimer) {
        window.clearTimeout(state.tooltipShowTimer);
        state.tooltipShowTimer = null;
      }
      if (state.tooltipHideTimer) {
        window.clearTimeout(state.tooltipHideTimer);
        state.tooltipHideTimer = null;
      }
      state.tooltipTarget = null;
      if (state.tooltipEl) {
        state.tooltipEl.classList.remove('s2p-aq-visible');
        state.tooltipEl.style.left = '-9999px';
      }
    }

    /* -------------------- R5 Toolbar Degraded Health Pill & Diagnostic Popover -------------------- */

    function loadDiagnosticsSilent(force) {
      if (!state.mounted || state.authPaused) return;
      if (!force && typeof document !== 'undefined' && document.hidden) return;
      var now = Date.now();
      if (!force && state.diagLastFetchAt > 0 && (now - state.diagLastFetchAt) < DIAGNOSTICS_MIN_INTERVAL_MS) {
        return;
      }
      var seq = ++state.diagReqSeq;
      if (state.diagController) {
        try { state.diagController.abort(); } catch (_) {}
      }
      var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
      state.diagController = controller;
      state.diagLastFetchAt = now;
      state.diagLoading = true;
      if (state.diagPopoverOpen) renderDiagPopover();

      apiFetchRaw('/api/plugins/diagnostics', {
        signal: controller ? controller.signal : undefined,
        ignore404: true,
        ignoreAuthError: true
      }).then(function (data) {
        if (!state.mounted || seq !== state.diagReqSeq) return;
        state.diagLoading = false;
        if (!isValidDiagnosticsPayload(data)) {
          if (state.diagPopoverOpen) renderDiagPopover();
          return;
        }
        if (data.scheduler && data.scheduler.plugin_enabled === false) {
          handlePluginDisabledExit('external');
          return;
        }
        state.diagnostics = data;
        state.diagnosticsError = null;
        state.diagnosticsUpdatedAt = Date.now();
        var sum = evaluateDiagnosticsSummary(data);
        if (sum && !sum.pill && state.diagPopoverOpen) {
          closeDiagPopover(false);
          return;
        }
        renderToolbar();
        if (state.diagPopoverOpen) renderDiagPopover();
      }).catch(function () {
        if (!state.mounted || seq !== state.diagReqSeq) return;
        state.diagLoading = false;
        if (state.diagPopoverOpen) renderDiagPopover();
      });
    }

    function renderToolbarDiagPillHtml() {
      var sum = evaluateDiagnosticsSummary(state.diagnostics);
      if (!sum || !sum.pill) return '';
      var pill = sum.pill;
      var levelCls = pill.level === 'crit' ? 's2p-aq-diag-pill-crit' : 's2p-aq-diag-pill-warn';
      var openCls = state.diagPopoverOpen ? ' s2p-aq-diag-pill-open' : '';
      var icoHtml = pill.level === 'crit'
        ? '<svg width="12" height="12" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="8" cy="8" r="6.5"></circle><line x1="8" y1="4.8" x2="8" y2="8.4"></line><circle cx="8" cy="11.2" r="0.6" fill="currentColor"></circle></svg>'
        : '<span class="s2p-aq-diag-pill-dot" aria-hidden="true"></span>';
      return '<button type="button" id="s2p-diag-pill-btn" class="s2p-aq-diag-pill ' + levelCls + openCls + '"' +
        ' data-s2p-action="diag-popover"' +
        ' aria-haspopup="dialog"' +
        ' aria-expanded="' + (state.diagPopoverOpen ? 'true' : 'false') + '"' +
        ' aria-controls="s2p-diag-popover"' +
        ' aria-label="' + escapeHtml(pill.ariaLabel) + '">' +
        '<span class="s2p-aq-diag-pill-ico" aria-hidden="true">' + icoHtml + '</span>' +
        '<span class="s2p-aq-diag-pill-text">' + escapeHtml(pill.text) + '</span>' +
        '<span class="s2p-aq-diag-pill-caret" aria-hidden="true">▾</span>' +
      '</button>';
    }

    function toggleDiagPopover(anchorBtn) {
      if (state.diagPopoverOpen) {
        closeDiagPopover(false);
        return;
      }
      if (state.popoverOpen) {
        closePopover();
      }
      state.diagPopoverOpen = true;
      renderToolbar();
      renderDiagPopover(anchorBtn, true);
    }

    function closeDiagPopover(restoreFocus) {
      state.diagPopoverOpen = false;
      if (state.diagPopoverEl) {
        state.diagPopoverEl.remove();
        state.diagPopoverEl = null;
      }
      renderToolbar();
      if (restoreFocus) {
        var pillBtn = document.querySelector('#s2p-diag-pill-btn');
        if (pillBtn && typeof pillBtn.focus === 'function') {
          try { pillBtn.focus(); } catch (_) {}
        }
      }
    }

    function renderDiagPopover(anchorBtn, focusOnOpen) {
      var sum = evaluateDiagnosticsSummary(state.diagnostics);
      if (!sum) {
        closeDiagPopover(false);
        return;
      }
      var portal = ensurePortal();
      if (!state.diagPopoverEl || !state.diagPopoverEl.isConnected) {
        state.diagPopoverEl = document.createElement('div');
        state.diagPopoverEl.id = 's2p-diag-popover';
        state.diagPopoverEl.className = 's2p-aq-diag-popover';
        state.diagPopoverEl.setAttribute('data-s2p-plugin', PLUGIN_ID);
        state.diagPopoverEl.setAttribute('role', 'dialog');
        state.diagPopoverEl.setAttribute('aria-modal', 'false');
        state.diagPopoverEl.setAttribute('aria-labelledby', 's2p-diag-pop-title');
        state.diagPopoverEl.setAttribute('tabindex', '-1');
        state.diagPopoverEl.addEventListener('click', function (e) {
          var t = e.target;
          if (!t || typeof t.closest !== 'function') return;
          if (t.closest('[data-s2p-diag-close]')) {
            closeDiagPopover(true);
            return;
          }
          if (t.closest('[data-s2p-diag-refresh]')) {
            loadDiagnosticsSilent(true);
            return;
          }
          if (t.closest('[data-s2p-diag-goto-settings]')) {
            closeDiagPopover(false);
            navigateToRoute(HOST_DOM.routes.settings, SETTINGS_HASH);
          }
        });
        portal.appendChild(state.diagPopoverEl);
      }

      var sc = sum.sc;
      var pe = sum.pe;
      var db = sum.db;
      var al = sum.al;

      var overallBadgeCls = sum.isCrit ? 's2p-aq-diag-pop-level-crit' : 's2p-aq-diag-pop-level-warn';
      var overallBadgeText = sum.isCrit ? '严重异常' : '降级运行';

      // Row 1: 调度引擎
      var scStateCls = 's2p-aq-diag-state-ok';
      var scStateText = '正常';
      var scHint = '';
      var scHintCls = 's2p-aq-diag-row-hint-warn';
      if (sc.plugin_enabled === false || sc.mode === 'disabled') {
        scStateCls = 's2p-aq-diag-state-neutral';
        scStateText = '已停用';
      } else if (sum.schedFails > 0 || sum.schedMissingCred) {
        scStateCls = sum.schedFails >= 3 ? 's2p-aq-diag-state-crit' : 's2p-aq-diag-state-warn';
        scStateText = '异常';
        scHintCls = sum.schedFails >= 3 ? 's2p-aq-diag-row-hint-crit' : 's2p-aq-diag-row-hint-warn';
        scHint = mapSchedulerErrorCode(sc.last_error_code || (sum.schedMissingCred ? 'admin_credential_required' : ''));
      } else if (sc.mode === 'dry_run') {
        scStateCls = 's2p-aq-diag-state-neutral';
        scStateText = '观察模式';
      }
      var scModeStr = sc.mode || 'dry_run';
      var scTickAge = sc.last_tick_at ? formatAgeFromIso(sc.last_tick_at) : '—';
      var scMeta = '模式: ' + scModeStr + ' · 连续失败: ' + sum.schedFails + ' · 心跳: ' + scTickAge;

      // Row 2: 本地持久化
      var peStateCls = 's2p-aq-diag-state-ok';
      var peStateText = '正常';
      var peHint = '';
      var stateOkTxt = pe.state_healthy === false ? '异常' : '正常';
      var auditOkTxt = pe.audit_healthy === false ? '异常' : '正常';
      var peMeta = '状态文件: ' + stateOkTxt + ' · 审计日志: ' + auditOkTxt;
      if (sum.safeGuard) {
        peStateCls = 's2p-aq-diag-state-crit';
        peStateText = '保护中';
        peMeta += ' · 自动熔断已暂停';
        peHint = '已暂停自动熔断写入以防孤儿状态，请检查宿主机磁盘剩余空间与数据目录写权限';
        if (pe.last_error_code) {
          peHint = mapPersistenceErrorCode(pe.last_error_code) + '：' + peHint;
        }
      } else if (sum.persistErr) {
        peStateCls = 's2p-aq-diag-state-crit';
        peStateText = '异常';
        peHint = '已暂停自动熔断写入以防孤儿状态，请检查宿主机磁盘剩余空间与数据目录写权限';
        if (pe.last_error_code) {
          peHint = mapPersistenceErrorCode(pe.last_error_code) + '：' + peHint;
        }
      }

      // Row 3: 只读数据库与舱壁
      var dbStateCls = 's2p-aq-diag-state-ok';
      var dbStateText = '正常';
      var dbHint = '';
      var dbHintCls = 's2p-aq-diag-row-hint-warn';
      if (db.status === 'disabled') {
        dbStateCls = 's2p-aq-diag-state-neutral';
        dbStateText = '未启用';
      } else if (sum.dbErr) {
        dbStateCls = 's2p-aq-diag-state-crit';
        dbStateText = '连接异常';
        dbHintCls = 's2p-aq-diag-row-hint-crit';
        dbHint = '只读数据库连接失败，请检查数据库连通性与只读账号配置';
      } else if (sum.dbTimeouts > 0 || db.status === 'degraded') {
        dbStateCls = 's2p-aq-diag-state-warn';
        dbStateText = '超时降级';
        dbHint = '近期出现查询超时，请减少并发长周期导出并关注数据库 I/O 负载';
      }
      var poolAcq = db.pool_acquired != null ? db.pool_acquired : '—';
      var poolMax = db.pool_max != null ? db.pool_max : '—';
      var olapIn = db.olap_inflight != null ? db.olap_inflight : '—';
      var olapMax = db.olap_max != null ? db.olap_max : '—';
      var dbMeta = '连接池: ' + poolAcq + '/' + poolMax + ' · 报表舱壁: ' + olapIn + '/' + olapMax + ' · 1h超时: ' + sum.dbTimeouts;

      // Row 4: 主动告警
      var alStateCls = 's2p-aq-diag-state-ok';
      var alStateText = '正常';
      var alHint = '';
      var firingCnt = Number(al.firing_count) || 0;
      if (al.enabled === false) {
        alStateCls = 's2p-aq-diag-state-neutral';
        alStateText = '已关闭';
      } else if (sum.alertDelivFail > 0 || sum.alertDropped > 0) {
        alStateCls = 's2p-aq-diag-state-warn';
        alStateText = '投递异常';
        if (sum.alertDelivFail > 0) {
          alHint = '存在告警投递失败，请前往系统设置测试通知渠道连通性';
        } else {
          alHint = '告警队列曾满载丢弃，请检查通知下游响应延迟';
        }
      } else if (firingCnt > 0) {
        alStateCls = 's2p-aq-diag-state-warn';
        alStateText = '触发中 ×' + firingCnt;
      }
      var alMeta = '触发中: ' + firingCnt + ' · 24h投递失败: ' + sum.alertDelivFail + ' · 队列丢弃: ' + sum.alertDropped;

      var rowsData = [
        { name: '调度引擎', stateCls: scStateCls, stateText: scStateText, meta: scMeta, hint: scHint, hintCls: scHintCls },
        { name: '本地持久化', stateCls: peStateCls, stateText: peStateText, meta: peMeta, hint: peHint, hintCls: 's2p-aq-diag-row-hint-crit' },
        { name: '只读数据库与舱壁', stateCls: dbStateCls, stateText: dbStateText, meta: dbMeta, hint: dbHint, hintCls: dbHintCls },
        { name: '主动告警', stateCls: alStateCls, stateText: alStateText, meta: alMeta, hint: alHint, hintCls: 's2p-aq-diag-row-hint-warn' }
      ];

      var rowsHtml = rowsData.map(function (row) {
        return '<div class="s2p-aq-diag-row">' +
          '<div class="s2p-aq-diag-row-top">' +
            '<span class="s2p-aq-diag-row-name">' + escapeHtml(row.name) + '</span>' +
            '<span class="s2p-aq-diag-state ' + row.stateCls + '">' + escapeHtml(row.stateText) + '</span>' +
          '</div>' +
          '<div class="s2p-aq-diag-row-meta">' + escapeHtml(row.meta) + '</div>' +
          (row.hint ? ('<div class="s2p-aq-diag-row-hint ' + row.hintCls + '">' + escapeHtml(row.hint) + '</div>') : '') +
        '</div>';
      }).join('');

      var checkedAtStr = formatClockHms(state.diagnosticsUpdatedAt || Date.now());
      var spinCls = state.diagLoading ? ' s2p-aq-spin' : '';

      state.diagPopoverEl.innerHTML =
        '<div class="s2p-aq-diag-pop-head">' +
          '<div class="s2p-aq-diag-pop-title-wrap">' +
            '<h3 id="s2p-diag-pop-title" class="s2p-aq-diag-pop-title">运行时健康诊断</h3>' +
            '<span class="s2p-aq-diag-pop-level ' + overallBadgeCls + '">' + escapeHtml(overallBadgeText) + '</span>' +
          '</div>' +
          '<div class="s2p-aq-diag-pop-actions">' +
            '<button type="button" class="s2p-aq-diag-icon-btn" data-s2p-diag-refresh="1" aria-label="重新检测运行状态"' + (state.diagLoading ? ' disabled' : '') + '>' +
              '<span class="' + spinCls + '" aria-hidden="true">↻</span>' +
            '</button>' +
            '<button type="button" class="s2p-aq-diag-icon-btn" data-s2p-diag-close="1" aria-label="关闭诊断弹层">×</button>' +
          '</div>' +
        '</div>' +
        '<div class="s2p-aq-diag-rows">' + rowsHtml + '</div>' +
        '<div class="s2p-aq-diag-pop-foot">' +
          '<span class="s2p-aq-diag-pop-time">检测于 ' + escapeHtml(checkedAtStr) + '</span>' +
          '<button type="button" class="s2p-aq-diag-link-btn" data-s2p-diag-goto-settings="1">前往系统设置 →</button>' +
        '</div>';

      // Position desktop popover anchored to pill button (<= 639px uses CSS fixed bottom card)
      var winW = window.innerWidth || 1280;
      var winH = window.innerHeight || 800;
      if (winW > 639) {
        var btn = (anchorBtn && anchorBtn.isConnected) ? anchorBtn : document.querySelector('#s2p-diag-pill-btn');
        if (btn && typeof btn.getBoundingClientRect === 'function') {
          var rect = btn.getBoundingClientRect();
          var popW = state.diagPopoverEl.offsetWidth || 400;
          var popH = state.diagPopoverEl.offsetHeight || 380;
          var left = Math.max(12, Math.min(Math.round(rect.right - popW), winW - popW - 12));
          var top = Math.round(rect.bottom + 6);
          if (winH - rect.bottom < popH + 12 && rect.top > (winH - rect.bottom)) {
            top = Math.max(12, Math.round(rect.top - popH - 6));
          }
          state.diagPopoverEl.style.left = left + 'px';
          state.diagPopoverEl.style.top = top + 'px';
        }
      }

      if (focusOnOpen) {
        try {
          var closeBtnEl = state.diagPopoverEl.querySelector('[data-s2p-diag-close="1"]');
          if (closeBtnEl && typeof closeBtnEl.focus === 'function') {
            closeBtnEl.focus();
          } else if (typeof state.diagPopoverEl.focus === 'function') {
            state.diagPopoverEl.focus();
          }
        } catch (_) {}
      }
    }

    /* -------------------- Page Ranking Popover -------------------- */

    function toggleRankingPopover(anchorBtn) {
      if (state.diagPopoverOpen) {
        closeDiagPopover(false);
      }
      if (state.popoverOpen) {
        closePopover();
        return;
      }
      state.popoverOpen = true;
      renderToolbar();
      renderPopover(anchorBtn);
    }

    function closePopover() {
      state.popoverOpen = false;
      if (state.popoverEl) {
        state.popoverEl.remove();
        state.popoverEl = null;
      }
      renderToolbar();
    }

    function renderPopover(anchorBtn) {
      var portal = ensurePortal();
      if (!state.popoverEl || !state.popoverEl.isConnected) {
        state.popoverEl = document.createElement('div');
        state.popoverEl.className = 's2p-aq-popover';
        state.popoverEl.setAttribute('data-s2p-plugin', PLUGIN_ID);
        state.popoverEl.addEventListener('click', function (e) {
          var tab = e.target.closest('[data-s2p-pop-tab]');
          if (tab) {
            state.popoverTab = tab.getAttribute('data-s2p-pop-tab');
            renderToolbar();
            renderPopover();
            return;
          }
          var orderBtn = e.target.closest('[data-s2p-pop-cache-order]');
          if (orderBtn) {
            state.popoverCacheOrder = state.popoverCacheOrder === 'asc' ? 'desc' : 'asc';
            renderPopover();
            return;
          }
          var tpsOrderBtn = e.target.closest('[data-s2p-pop-tps-order]');
          if (tpsOrderBtn) {
            state.popoverTpsOrder = state.popoverTpsOrder === 'asc' ? 'desc' : 'asc';
            renderPopover();
            return;
          }
          if (e.target.closest('[data-s2p-pop-close]')) {
            closePopover();
            return;
          }
          var item = e.target.closest('[data-s2p-pop-id]');
          if (item) {
            var id = item.getAttribute('data-s2p-pop-id');
            closePopover();
            focusAccountRow(id);
            openDiagnosticDrawer(id);
          }
        });
        portal.appendChild(state.popoverEl);
      }

      var rows = [];
      for (var i = 0; i < state.visibleIds.length; i++) {
        var id = state.visibleIds[i];
        var m = state.metricsCache.get(id);
        if (!m) continue;
        rows.push({ id: id, name: state.accountNames.get(id) || ('账号 #' + id), m: m });
      }

      var popCacheTh = getCacheThresholds();
      var popTpsTh = getTPSThresholds();
      function getCacheSortTier(mObj) {
        var tot = Number(mObj.cache_total_input_tokens) || 0;
        if (tot <= 0 || mObj.cache_hit_rate_pct === null || mObj.cache_hit_rate_pct === undefined || !isFinite(Number(mObj.cache_hit_rate_pct))) {
          return 2;
        }
        return tot >= popCacheTh.min_input_tokens ? 0 : 1;
      }
      function getTpsSortTier(mObj) {
        var n = Number(mObj.tps_sample_count) || 0;
        if (n <= 0 || mObj.tps_effective === null || mObj.tps_effective === undefined || !isFinite(Number(mObj.tps_effective))) {
          return 2;
        }
        return n >= popTpsTh.min_samples ? 0 : 1;
      }

      rows.sort(function (a, b) {
        if (state.popoverTab === 'tps') {
          var tTierA = getTpsSortTier(a.m);
          var tTierB = getTpsSortTier(b.m);
          if (tTierA !== tTierB) return tTierA - tTierB;
          if (tTierA < 2) {
            var va = Number(a.m.tps_effective);
            var vb = Number(b.m.tps_effective);
            if (va !== vb) {
              return state.popoverTpsOrder === 'asc' ? (va - vb) : (vb - va);
            }
          }
          var snA = Number(a.m.tps_sample_count) || 0;
          var snB = Number(b.m.tps_sample_count) || 0;
          if (snB !== snA) return snB - snA;
          return Number(a.id) - Number(b.id);
        }
        if (state.popoverTab === 'cache') {
          var tierA = getCacheSortTier(a.m);
          var tierB = getCacheSortTier(b.m);
          if (tierA !== tierB) return tierA - tierB;
          if (tierA < 2) {
            var ra = Number(a.m.cache_hit_rate_pct);
            var rb = Number(b.m.cache_hit_rate_pct);
            if (ra !== rb) {
              return state.popoverCacheOrder === 'asc' ? (ra - rb) : (rb - ra);
            }
          }
          var tokA = Number(a.m.cache_total_input_tokens) || 0;
          var tokB = Number(b.m.cache_total_input_tokens) || 0;
          if (tokB !== tokA) return tokB - tokA;
          return Number(a.id) - Number(b.id);
        }
        if (state.popoverTab === 'ttft') {
          var ta = a.m.ttft_p95_ms != null ? a.m.ttft_p95_ms : -1;
          var tb = b.m.ttft_p95_ms != null ? b.m.ttft_p95_ms : -1;
          if (tb !== ta) return tb - ta;
          var ea1 = a.m.error_rate_pct != null ? a.m.error_rate_pct : -1;
          var eb1 = b.m.error_rate_pct != null ? b.m.error_rate_pct : -1;
          return eb1 - ea1;
        }
        var sa = getGradeSeverity(a.m.health_grade);
        var sb = getGradeSeverity(b.m.health_grade);
        if (sa !== sb) return sa - sb;
        var ea = a.m.error_rate_pct != null ? a.m.error_rate_pct : -1;
        var eb = b.m.error_rate_pct != null ? b.m.error_rate_pct : -1;
        if (eb !== ea) return eb - ea;
        var pa = a.m.ttft_p95_ms != null ? a.m.ttft_p95_ms : -1;
        var pb = b.m.ttft_p95_ms != null ? b.m.ttft_p95_ms : -1;
        return pb - pa;
      });

      var listHtml = rows.length === 0
        ? '<div class="s2p-aq-pop-empty">当前页暂无可排行数据</div>'
        : rows.map(function (r) {
            var meta = getHealthMeta(r.m.health_grade);
            var dot = meta.hollow
              ? '<span class="s2p-aq-dot-hollow" style="color:' + meta.dotColor + '"></span>'
              : '<span class="s2p-aq-dot" style="background-color:' + meta.dotColor + '"></span>';
            var metricsHtml = '';
            if (state.popoverTab === 'tps') {
              var pTpsN = Number(r.m.tps_sample_count) || 0;
              var pHasTps = pTpsN > 0 && r.m.tps_effective != null && isFinite(Number(r.m.tps_effective));
              var pTpsTier = getTPSVisualTier(r.m.tps_effective, pTpsN, popTpsTh);
              var pTpsPen = getEffectiveMetricTPSPenalty(r.m);
              var pTpsStr = pHasTps ? formatTPS(r.m.tps_effective) : '—';
              var pTpsSub = pHasTps
                ? (pTpsN + '样本' + (pTpsTier.lowSample ? '·低量' : (popTpsTh.enabled && pTpsPen > 0 ? (' · -' + pTpsPen.toFixed(1) + '分') : '')))
                : '无样本';
              metricsHtml =
                '<span class="' + pTpsTier.valCls + '">' + escapeHtml(pTpsStr) + '</span>' +
                '<span class="s2p-aq-pop-sub-metric">' + escapeHtml(pTpsSub) + '</span>';
            } else if (state.popoverTab === 'cache') {
              var cTot = Number(r.m.cache_total_input_tokens) || 0;
              var cRead = Number(r.m.cache_read_tokens) || 0;
              var hasCache = cTot > 0 && r.m.cache_hit_rate_pct != null && isFinite(Number(r.m.cache_hit_rate_pct));
              var cRateStr = hasCache ? (Number(r.m.cache_hit_rate_pct).toFixed(1) + '%') : '—';
              var cVolStr = hasCache
                ? (formatCompactTokens(cRead) + '/' + formatCompactTokens(cTot) + (cTot < popCacheTh.min_input_tokens ? '·低量' : ''))
                : '无数据';
              metricsHtml =
                '<span class="' + getCacheRateColorClass(r.m) + '">' + escapeHtml(cRateStr) + '</span>' +
                '<span class="s2p-aq-pop-sub-metric">' + escapeHtml(cVolStr) + '</span>';
            } else {
              metricsHtml =
                '<span class="' + getErrorRateColorClass(r.m) + '">' + escapeHtml(formatRate(r.m.error_rate_pct, false)) + '</span>' +
                '<span class="' + getTtftColorClass(r.m) + '">' + escapeHtml(formatLatency(r.m.ttft_p95_ms)) + '</span>';
            }
            return '<button type="button" class="s2p-aq-pop-item" data-s2p-pop-id="' + escapeHtml(r.id) + '">' +
              '<span class="s2p-aq-pop-item-left">' +
                dot +
                '<span class="s2p-aq-pop-name">' + escapeHtml(r.name) + '</span>' +
                '<span class="s2p-aq-pop-id">#' + escapeHtml(r.id) + '</span>' +
              '</span>' +
              '<span class="s2p-aq-pop-metrics">' + metricsHtml + '</span>' +
            '</button>';
          }).join('');

      var cacheOrderBtnHtml = state.popoverTab === 'cache'
        ? '<button type="button" class="s2p-aq-pop-order-btn" data-s2p-pop-cache-order="1" title="切换缓存命中率排序方向">' +
            (state.popoverCacheOrder === 'asc' ? '低→高' : '高→低') +
          '</button>'
        : (state.popoverTab === 'tps'
            ? '<button type="button" class="s2p-aq-pop-order-btn" data-s2p-pop-tps-order="1" title="切换 TPS 速度排序方向">' +
                (state.popoverTpsOrder === 'asc' ? '慢→快' : '快→慢') +
              '</button>'
            : '');

      state.popoverEl.innerHTML =
        '<div class="s2p-aq-pop-head">' +
          '<span class="s2p-aq-pop-title">本页账号质量排行 (' + rows.length + ')</span>' +
          '<button type="button" class="s2p-aq-close-btn" data-s2p-pop-close="1" aria-label="关闭">×</button>' +
        '</div>' +
        '<div class="s2p-aq-pop-tabs">' +
          '<button type="button" class="s2p-aq-pop-tab' + (state.popoverTab === 'severity' ? ' s2p-aq-active' : '') + '" data-s2p-pop-tab="severity">按异常</button>' +
          '<button type="button" class="s2p-aq-pop-tab' + (state.popoverTab === 'ttft' ? ' s2p-aq-active' : '') + '" data-s2p-pop-tab="ttft">按 TTFT</button>' +
          '<button type="button" class="s2p-aq-pop-tab' + (state.popoverTab === 'tps' ? ' s2p-aq-active' : '') + '" data-s2p-pop-tab="tps">按 TPS</button>' +
          '<button type="button" class="s2p-aq-pop-tab' + (state.popoverTab === 'cache' ? ' s2p-aq-active' : '') + '" data-s2p-pop-tab="cache">按缓存率</button>' +
          cacheOrderBtnHtml +
        '</div>' +
        '<div class="s2p-aq-pop-list">' + listHtml + '</div>';

      // Position near ranking button
      var btn = anchorBtn || (state.toolbarEl && state.toolbarEl.querySelector('[data-s2p-action="ranking"]'));
      if (btn) {
        var rect = btn.getBoundingClientRect();
        var pw = state.popoverEl.offsetWidth || 404;
        var left = Math.min(window.innerWidth - pw - 12, Math.max(12, rect.right - pw));
        var top = Math.min(window.innerHeight - 120, rect.bottom + 6);
        state.popoverEl.style.left = Math.round(left) + 'px';
        state.popoverEl.style.top = Math.round(top) + 'px';
      }
    }

    function focusAccountRow(accountId, flashOnly) {
      var tr = document.querySelector(HOST_DOM.rowByIdSelector(accountId));
      if (tr) {
        if (!flashOnly) {
          try { tr.scrollIntoView({ behavior: 'smooth', block: 'center' }); } catch (_) {}
        }
        var previous = document.querySelector('tr.s2p-aq-row-flash');
        if (previous) previous.classList.remove('s2p-aq-row-flash');
        tr.classList.add('s2p-aq-row-flash');
        if (state.rowFlashTimer) {
          window.clearTimeout(state.rowFlashTimer);
          state.rowFlashTimer = null;
        }
        state.rowFlashTimer = window.setTimeout(function () {
          state.rowFlashTimer = null;
          if (tr.isConnected) tr.classList.remove('s2p-aq-row-flash');
        }, 1600);
      }
    }

    /* R6 Single-account interventions */
    var itvActions = {
      clear_auth_lock: ['清认证锁并放行', '清认证锁', 'auth', ['已更换新 API Key，放行金丝雀验证', '账号鉴权已恢复，解除 8h 死锁', '上游误报 401/403 已排除']],
      force_unbreak_cb: ['强解熔断', '强解熔断', 'cb', ['上游延迟已恢复，提前放行验证', '主力号应急复产，清零退避计数', '网络抖动已结束，恢复低优探测']],
      manual_drain: ['安全 Drain 摘流', '手动 Drain', 'drain', ['临时维护摘流排查异常', '计划内更换 API Key 摘流', '限流/报错频发，人工主动避让']],
      manual_undrain: ['一键恢复 Undrain', '恢复 Undrain', 'pin', ['排查维护完成，恢复原档位调度', '新 Key 验证通过，重新入池', '峰期容量需求，解除摘流保护']]
    };

    function itvAction(a) {
      if (a.auth_locked) return 'clear_auth_lock';
      if (a.circuit_broken_by_plugin) return 'force_unbreak_cb';
      if (a.manual_drained || a.schedulable === false) return 'manual_undrain';
      return a.schedulable === true ? 'manual_drain' : '';
    }

    function itvBlocked(a) {
      return [a.status, a.runtime_status, a.account_runtime_status].filter(function (s) {
        return s === 'error' || s === 'disabled';
      })[0];
    }

    function itvButton(key, label, cls, value, disabled) {
      return '<button type="button" class="' + escapeHtml(cls || 's2p-aq-itv-chip') + '" data-s2p-itv-' + key +
        '="' + escapeHtml(value == null ? 1 : value) + '"' + (disabled ? ' disabled' : '') + '>' + escapeHtml(label) + '</button>';
    }

    function itvTag(tone, text, cls, tip) {
      return '<span class="s2p-aq-itv-tag s2p-aq-itv-chip-' + tone + ' ' + (cls || '') + '" title="' +
        escapeHtml(tip || text) + '">' + escapeHtml(text) + '</span>';
    }

    function itvDuration(sec) {
      if (!isFinite(sec)) return '—';
      var m = Math.floor(sec / 60);
      return m >= 60 ? Math.floor(m / 60) + 'h ' + m % 60 + 'm' : m > 0 ? m + 'm' : '<1m';
    }

    function itvChars(text) {
      return String(text || '').match(/[\ud800-\udbff][\udc00-\udfff]|[\s\S]/g) || [];
    }

    function itvPinIcon(badge) {
      var attrs = badge ? 'class="s2p-aq-itv-pin-ico" width="11" height="11"' : 'class="s2p-aq-grp-pin-ico"';
      return '<svg ' + attrs + ' viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="' + (badge ? '1.6' : '1.4') +
        '" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M9.8 2.2 13.8 6.2 12.6 7.4 11.4 7 8.8 9.6 9.3 11.4 8.2 12.5 5.8 10.1 2.4 13.6 5.9 10.2 3.5 7.8 4.6 6.7 6.4 7.2 9 4.6 8.6 3.4 9.8 2.2Z"/></svg>';
    }

    function itvBadges(a, mode) {
      var tags = [], tips = [], col = '';
      function badge(tone, label, short, sub, tip, micro) {
        tips.push(tip);
        if (mode === 'column') {
          if (!col && micro) col = [tone, micro];
        } else if (mode === 'overview') {
          if (tone !== 'pin') tags.push(itvTag(tone, short, 's2p-aq-chip', tip));
        } else {
          tags.push('<span class="s2p-aq-itv-badge s2p-aq-itv-chip-' + tone + '" title="' + escapeHtml(tip) + '">' +
            (tone === 'pin' ? itvPinIcon(true) : '<i class="s2p-aq-itv-dot"></i>') + escapeHtml(label) +
            (sub ? '<span class="s2p-aq-itv-badge-sub">' + escapeHtml(sub) + '</span>' : '') + '</span>');
        }
      }
      if (a.auth_locked) {
        var remaining = itvDuration(a.auth_lock_remaining_sec);
        badge('auth', '认证锁死 · 剩余 ' + remaining, '认证锁 ' + remaining, a.auth_reset_at ? '水位线 ' + formatClockTime(a.auth_reset_at) : '',
          '认证锁死至 ' + (a.auth_lock_until || '—') + '（最近鉴权错 ' + (a.last_auth_error_at || '—') + '）清锁水位线 ' + (a.auth_reset_at || '无'), '锁死');
      }
      if (a.circuit_broken_by_plugin) {
        var cb = itvDuration((Date.parse(a.circuit_break_resume_at) - Date.now()) / 1000) +
          (a.circuit_break_fail_count > 0 ? ' · #' + a.circuit_break_fail_count : '');
        badge('cb', 'TTFT 熔断隔离 · 剩余 ' + cb, '熔断 ' + cb, '', '插件 TTFT 熔断隔离，预计自动恢复 ' + (a.circuit_break_resume_at || '—') + ' · ' + cb);
      }
      if (a.manual_drained) {
        badge('drain', '手动 Drain 摘流中', '手动 Drain', formatClockTime(a.manual_drained_at) + ' · ' + itvChars(a.manual_drain_reason).slice(0, 20).join(''),
          '摘流时间 ' + (a.manual_drained_at || '—') + '｜摘流前 P' + (a.pre_drain_priority || '—') + '｜完整原因 ' + (a.manual_drain_reason || '—'), 'Drain');
      }
      if (a.pinned) badge('pin', '已 Pin 固定', '', '', '该账号已固定（Pinned），自动调度不会调整其优先级', 'Pin');
      return col ? itvTag(col[0], col[1], 's2p-aq-itv-col5-tag s2p-aq-itv-col5-' + col[0], tips.join(' · ')) : tags.join('');
    }

    function drawerAccount() {
      var d = state.drawerData || {}, meta = d.account_meta || {}, a = d.summary || {};
      return {
        account_id: state.drawerAccountId, name: meta.name || state.accountNames.get(state.drawerAccountId),
        platform: meta.platform, status: meta.status, runtime_status: a.runtime_status || meta.runtime_status, account_runtime_status: a.account_runtime_status,
        schedulable: typeof meta.schedulable === 'boolean' ? meta.schedulable : a.schedulable,
        auth_locked: a.auth_locked, circuit_broken_by_plugin: a.circuit_broken_by_plugin,
        manual_drained: a.manual_drained, pinned: a.pinned, pre_drain_priority: a.pre_drain_priority
      };
    }

    function renderDrawerControlSlot() {
      var slot = state.drawerEl && state.drawerEl.querySelector('[data-s2p-itv-slot="drawer-control"]');
      if (!slot) return;
      if (!state.drawerData) {
        slot.innerHTML = state.drawerLoading ? '<div class="s2p-aq-itv-action-bar"><i class="s2p-aq-skeleton"></i><i class="s2p-aq-skeleton"></i></div>' : '';
        return;
      }
      var focused = document.activeElement;
      var restore = focused && focused.closest && focused.closest('[data-s2p-itv-slot="drawer-control"]') === slot;
      var runtime = state.drawerEl.querySelector('[data-s2p-itv-runtime="1"]');
      var meta = state.drawerData.account_meta;
      if (runtime && meta) runtime.textContent = (meta.status || 'active') + ' · ' + (meta.schedulable ? '可调度' : '已暂停调度');
      var a = drawerAccount(), blocked = itvBlocked(a), action = itvAction(a);
      var badges = itvBadges(state.drawerData.summary || {}, 'drawer');
      function button(key, style) {
        return itvButton('action', itvActions[key][0], 's2p-aq-itv-btn s2p-aq-itv-btn-' + style, key, blocked || state.authPaused);
      }
      var buttons = action && action !== 'manual_drain' ? button(action, 'primary-' + itvActions[action][2]) : '';
      if (blocked) {
        buttons += '<span class="s2p-aq-itv-blocked-hint">账号在 Sub2API 中为 ' + escapeHtml(blocked) + '，请先在原后台启用</span>';
      } else {
        if (a.auth_locked && a.circuit_broken_by_plugin) buttons += button('force_unbreak_cb', 'secondary');
        if (a.schedulable || action === 'force_unbreak_cb') buttons += button('manual_drain', 'danger-outline');
      }
      slot.innerHTML = (badges ? '<div class="s2p-aq-itv-strip">' + badges + '</div>' : '') +
        '<div class="s2p-aq-itv-action-bar"><div class="s2p-aq-itv-action-left">' + buttons + '</div>' +
        '<div class="s2p-aq-itv-action-right">' + renderAccountPinButtonHtml(a, false) + '</div></div>';
      if (restore) {
        var next = slot.querySelector(focused.hasAttribute('data-s2p-grp-pin-id') ? '[data-s2p-grp-pin-id]' : '[data-s2p-itv-action]');
        if (next && next.focus) next.focus({ preventScroll: true });
      }
    }

    function itvAuditTags(entry) {
      var action = itvActions[entry.intervention_action], marks = entry.watermarks_set || [];
      var tags = entry.trigger === 'intervention' && Array.isArray(action) ? itvTag(action[2], action[1]) : '';
      if (entry.trigger === 'pin') tags += itvTag('pin', entry.pinned_state ? '已 Pin' : '取消 Pin');
      if (!Array.isArray(marks)) marks = [];
      if (marks.indexOf('auth') >= 0) tags += itvTag('pin', 'Auth 水位线', 's2p-aq-itv-wm-pill');
      if (marks.indexOf('ttft_cb') >= 0) tags += itvTag('pin', 'TTFT 水位线', 's2p-aq-itv-wm-pill');
      if (entry.forced_blackout_override) tags += itvTag('blackout', '⚠ 强绕过防全灭', 's2p-aq-itv-override-pill');
      return tags;
    }

    function itvSched(value) {
      return value === true ? '启用' : value === false ? '停用' : '—';
    }

    function drawerAuditRow(entry) {
      var ch = (entry.changes || []).filter(function (c) { return String(c.account_id) === state.drawerAccountId; })[0] || {};
      var reason = entry.reason || entry.manual_drain_reason || ch.reason;
      var tags = itvAuditTags(entry);
      if (entry.trigger === 'auto') tags += itvTag('pin', '自动调度');
      if (entry.trigger === 'manual') tags += itvTag('drain', '手动应用');
      if (entry.trigger === 'rollback') tags += itvTag('warn', '回滚');
      if (entry.dry_run) tags += itvTag('warn', '仅预演');
      if (ch.status === 'partial_failed' || ch.status === 'failed') tags += itvTag('auth', ch.status === 'failed' ? '失败' : '部分失败');
      if (entry.trigger !== 'pin' && ch.old_priority !== ch.new_priority && ch.priority_applied !== false) tags += itvTag('neutral', 'P' + ch.old_priority + ' → P' + ch.new_priority);
      if (entry.trigger !== 'pin' && hasAuditSchedChange(ch) && ch.schedulable_applied !== false) tags += itvTag(ch.new_schedulable ? 'ok' : 'auth', itvSched(ch.old_schedulable) + ' → ' + itvSched(ch.new_schedulable));
      return '<div class="s2p-aq-itv-audit-row"><div class="s2p-aq-itv-line"><time title="' + escapeHtml(entry.executed_at) + '">' +
        escapeHtml(formatAlertRelativeTime(entry.executed_at)) + '</time>' + tags + '</div>' +
        (reason ? '<div class="s2p-aq-itv-ellipsis" title="' + escapeHtml(reason) + '">' + escapeHtml(reason) + '</div>' : '') + '</div>';
    }

    function renderDrawerAuditSlot() {
      var slot = state.drawerEl && state.drawerEl.querySelector('[data-s2p-itv-slot="drawer-audit"]');
      var audit = state.drawerAudit;
      if (!slot || !audit) return;
      var body = audit.entries.map(drawerAuditRow).join('') || '<div class="s2p-aq-itv-audit-row">该账号暂无调度或应急处置记录</div>';
      if (audit.loading) body = '<i class="s2p-aq-skeleton"></i><i class="s2p-aq-skeleton"></i><i class="s2p-aq-skeleton"></i>';
      if (audit.error) body = '<div class="s2p-aq-itv-audit-row">' + escapeHtml(audit.error) + itvButton('retry-audit', '重试') + '</div>';
      slot.innerHTML = '<div class="s2p-aq-itv-audit-card"><div class="s2p-aq-itv-audit-head">' +
        '<button type="button" data-s2p-itv-toggle-drawer-audit="1" aria-expanded="' + (!audit.collapsed) + '">' +
        (audit.collapsed ? '▸ ' : '▾ ') + '近期处置与调度审计 · 近 ' + escapeHtml(audit.entries.length) + ' 条</button>' +
        itvButton('open-audit', '查看完整审计 →', 's2p-aq-itv-link', state.drawerAccountId) + '</div>' + (audit.collapsed ? '' : body) + '</div>';
    }

    function nextItvRequest(scope) {
      scope.reqSeq++;
      if (scope.abortCtrl) scope.abortCtrl.abort();
      scope.abortCtrl = typeof AbortController !== 'undefined' ? new AbortController() : null;
      return scope.reqSeq;
    }

    function loadDrawerAudit() {
      var audit = state.drawerAudit;
      if (!audit || !state.drawerEl) return;
      var seq = nextItvRequest(audit);
      audit.loading = true;
      audit.error = '';
      renderDrawerAuditSlot();
      apiFetch('/scheduling/audit?account_id=' + encodeURIComponent(state.drawerAccountId) + '&limit=5', {
        signal: audit.abortCtrl && audit.abortCtrl.signal, ignore404: true
      }).then(function (data) {
        if (state.drawerAudit !== audit || seq !== audit.reqSeq) return;
        audit.entries = data && Array.isArray(data.entries) ? data.entries.filter(Boolean).slice(0, 5) : [];
        audit.loading = false;
        renderDrawerAuditSlot();
      }).catch(function (err) {
        if (state.drawerAudit !== audit || seq !== audit.reqSeq) return;
        audit.error = (err && err.message) || '审计加载失败';
        audit.loading = false;
        renderDrawerAuditSlot();
      });
    }

    function itvToast(id, text, warning) {
      if (state.drawerEl && state.drawerAudit && state.drawerAccountId === String(id)) {
        var audit = state.drawerAudit;
        var host = state.drawerEl.querySelector('[data-s2p-itv-slot="drawer-toast"]');
        if (!host) return;
        window.clearTimeout(audit.timer);
        host.innerHTML = '<div role="status" class="s2p-aq-itv-toast' + (warning ? ' s2p-aq-itv-chip-warn' : '') + '">' + escapeHtml(text) + '</div>';
        audit.timer = window.setTimeout(function () { host.innerHTML = ''; }, warning ? 5500 : 3500);
      } else if (sched.open) {
        showGroupPinToast(warning ? 'err' : 'ok', text, warning ? 5500 : 3500);
        renderSchedPanel();
      }
    }

    function syncIntervention(id, result) {
      var key = String(id), after = result && result.after;
      function merge(a) {
        if (!a || !after) return;
        a.current_priority = after.priority;
        a.schedulable = after.schedulable;
        if (result.status !== 'applied') return;
        if (result.action === 'clear_auth_lock') a.auth_locked = false;
        if (result.action === 'manual_drain') {
          a.manual_drain_reason = result.reason || '';
          a.pre_drain_priority = result.before && result.before.priority;
        }
        if (result.action !== 'clear_auth_lock' || after.schedulable) a.circuit_broken_by_plugin = false;
        a.manual_drained = !!after.manual_drained;
        if (after.auth_reset_at) a.auth_reset_at = after.auth_reset_at;
        if (after.ttft_cb_reset_at) a.ttft_cb_reset_at = after.ttft_cb_reset_at;
      }
      merge(state.metricsCache.get(key));
      if (sched.overviewData) (sched.overviewData.accounts || []).forEach(function (a) {
        if (String(a.account_id) === key) merge(a);
      });
      if (state.drawerAccountId === key) {
        if (state.drawerData) {
          merge(state.drawerData.summary);
          if (after && state.drawerData.account_meta) state.drawerData.account_meta.schedulable = after.schedulable;
          renderDrawerControlSlot();
        }
        loadDrawerAudit();
        fetchDrawerDetail(key, true);
      }
      scheduleSync();
      focusAccountRow(key, true);
      triggerBatchFetch(true);
      if (sched.open) {
        loadScoringOverview(true, { silentRefresh: true });
        loadAuditList(true, false);
      } else {
        sched.auditData = null;
        loadToolbarOverviewSilent(true);
      }
    }

    function itvRisk(s, data) {
      return s.action === 'manual_drain' && (!!data.blackout_risk || !!data.floor_breach_risk ||
        (data.group_impacts || []).some(function (g) { return g.blackout_risk || g.floor_breach_risk; }));
    }

    function itvImpact(s, data) {
      var groups = data.group_impacts || [], warn = [], blocked = [], min = Infinity;
      var rows = groups.map(function (g) {
        var name = g.group_name || g.group_key || ('#' + g.group_id);
        var risk = s.action === 'manual_drain' && (g.blackout_risk || g.floor_breach_risk), drop = g.concurrency_known && g.concurrency_drop_pct >= 50;
        var pct = Number(g.concurrency_drop_pct).toFixed(1) + '%';
        min = Math.min(min, g.available_after);
        var floor = g.floor_breach_risk ? '跌穿护底 · 账号 ≥ '+g.effective_min_available_accounts_floor+' · 并发 ≥ '+g.effective_min_available_concurrency_floor+' / '+g.effective_min_available_concurrency_ratio_pct+'%' : '';
        var thresholds = [];
        if (g.available_after < g.effective_min_available_accounts_floor) thresholds.push('账号≥' + g.effective_min_available_accounts_floor);
        if (g.concurrency_known && g.available_concurrency_after < g.effective_min_available_concurrency_floor) thresholds.push('并发≥' + g.effective_min_available_concurrency_floor);
        if (g.concurrency_known && g.available_concurrency_ratio_after < g.effective_min_available_concurrency_ratio_pct) thresholds.push((thresholds.length ? '' : '并发≥') + g.effective_min_available_concurrency_ratio_pct + '%');
        if (risk) blocked.push(name+(floor?' '+(g.concurrency_known?g.available_concurrency_before+' → '+g.available_concurrency_after+' ('+g.available_concurrency_ratio_after+'%) ':'')+floor:''));
        else if (drop) warn.push('分组 ' + name + ' 可用并发将由 ' + g.available_concurrency_before + ' 降至 ' + g.available_concurrency_after + '（骤降 ' + pct + '）');
        var concurrency = g.concurrency_known ? escapeHtml(g.available_concurrency_before + ' → ' + g.available_concurrency_after) +
          (drop ? itvTag(risk ? 'auth' : 'warn', '-' + pct) : '') : '—';
        return '<tr class="' + (risk ? 's2p-aq-itv-critical' : drop ? 's2p-aq-itv-warning' : '') + '">' +
          '<td><div class="s2p-aq-itv-ellipsis" title="' + escapeHtml(name) + '">' + escapeHtml(name) + '</div><small>' + escapeHtml(g.platform) + '</small></td>' +
          '<td>' + escapeHtml(g.available_before) + ' → ' + (g.available_after < 1 ? itvTag('auth', '0 归零') :
            g.available_after > g.available_before ? itvTag('ok', g.available_after) : escapeHtml(g.available_after)) + '</td><td>' + concurrency + (floor?'<small>'+escapeHtml(thresholds.length ? '护底：' + thresholds.join(' / ') : '跌穿护底')+'</small>':'') + '</td><td>' +
          (risk ? itvTag('auth', g.blackout_risk?'全灭阻断':'护底阻断') : drop ? itvTag('warn', '并发骤降') : itvTag('ok', '安全')) + '</td></tr>';
      }).join('');
      var matrix = rows ? '<div class="s2p-aq-itv-impact-table-wrap"><table><thead><tr><th>受影响分组</th><th>可用账号</th><th>可用并发</th><th>风险判定</th></tr></thead><tbody>' +
        rows + '</tbody></table></div>' : '<small>该账号当前未绑定任何业务分组</small>';
      var guard = '';
      if (itvRisk(s, data)) {
        guard = '<div class="s2p-aq-itv-guard-blackout s2p-aq-itv-chip-blackout" role="alert"><strong><svg width="13" height="13" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" aria-hidden="true"><circle cx="8" cy="8" r="6.5"/><path d="M3.5 3.5 12.5 12.5"/></svg>' + (data.floor_breach_risk&&!data.blackout_risk?'触发分组 SLA 护底硬阻断（跌穿分组并发 / 账号底线）':'触发跨分组防全灭硬阻断（剩余真可用账号 = 0）') + '</strong>' +
          '<div>' + escapeHtml(blocked.join('、')) + ' · 默认已禁止执行本次摘流，防止线上业务立即中断。</div>' +
          '<button type="button" data-s2p-itv-toggle-bypass="1" aria-expanded="' + s.expanded + '">' + (s.expanded ? '▾' : '▸') + ' 应急强行绕过（极高风险）</button>' +
          (s.expanded ? '<div class="s2p-aq-itv-bypass-panel"><label><input type="checkbox" data-s2p-itv-bypass-check="1"' + (s.ack ? ' checked' : '') +
            '> 我确认上述分组将跌穿 SLA 护底或无可用账号，知晓会导致业务降级或中断，同意强制放行并写入高危审计与告警</label><div>勾选后须在下方填写至少 4 字应急原因方可解锁确认按钮</div></div>' : '') + '</div>';
      } else if (warn.length) {
        guard = '<div class="s2p-aq-itv-guard-warn s2p-aq-itv-chip-warn"><strong>⚠ 高并发容量骤降预警</strong><div>' +
          escapeHtml(warn.join('；')) + '，剩余账号可能无法承载当前峰值流量，请确认后继续。</div></div>';
      } else if (groups.length) {
        guard = '<div class="s2p-aq-itv-guard-ok s2p-aq-itv-chip-ok">✓ 已通过跨全分组真可用校验，操作后至少保留 ' + escapeHtml(min) + ' 个真可用账号</div>';
      }
      return '<section class="s2p-aq-itv-section"><div class="s2p-aq-itv-line"><strong>B · 跨全分组 SLA 与防全灭影响矩阵</strong><small>影响 ' +
        escapeHtml(groups.length) + ' 个分组</small></div>' + matrix + guard + '</section>';
    }

    function itvValidPriority(value) {
      return /^[1-9][0-9]{0,3}$/.test(String(value)) && Number(value) <= 1000;
    }

    function itvDiff(s, data) {
      var before = data.before, after = data.after, opts = '', chips = '', tags = '';
      var rec = data.recommended_priority;
      function chip(label, p) {
        if (itvValidPriority(p)) chips += itvButton('priority', label + ' P' + p, '', p);
      }
      if (s.action === 'manual_drain') {
        chip('保持原值', before.priority);
        chip('降位 T5', 600);
      } else if (s.action === 'manual_undrain') {
        chip('原摘流前', before.pre_drain_priority || s.account.pre_drain_priority);
        chip('T3 待命', 50);
        chip('金丝雀', 150);
        opts = '<label><input type="checkbox" data-s2p-itv-reset-watermarks="1"' + (s.reset ? ' checked' : '') +
          '> 同步刷新 Auth/TTFT 历史水位线</label><small>仅确认旧故障已清时勾选</small>';
      } else {
        chip('推荐金丝雀', rec);
        chip('T3 待命', 50);
        chip('保持', before.priority);
        if (s.action === 'clear_auth_lock' && before.schedulable === false) {
          opts = '<label><input type="checkbox" data-s2p-itv-enable-schedulable="1"' + (s.enable ? ' checked' : '') + '> 同步恢复可调度</label>';
        }
      }
      var labels = {
        last_auth_error_at: '清认证死锁时间', circuit_broken_by_plugin: '清插件熔断标记', circuit_break_fail_count: '退避计数归零',
        manual_drained_at: '解除手动 Drain 保护', pending_dwell: '清停留缓冲', pending_dwell_ticks: '清停留缓冲',
        pending_ttft_circuit_break_ticks: '清熔断确认计数', demoted_since: '清降权时间', has_ema: '重置 EMA'
      };
      if (after.auth_reset_at && (s.action === 'clear_auth_lock' || s.reset)) tags += itvTag('pin', '写入 Auth 水位线');
      if (after.ttft_cb_reset_at && (s.action === 'force_unbreak_cb' || s.reset)) tags += itvTag('pin', '写入 TTFT 熔断水位线');
      (after.cleared_fields || []).forEach(function (key) {
        tags += itvTag('neutral', /^canary/.test(key) ? '清金丝雀冷却' : Object.prototype.hasOwnProperty.call(labels, key) ? labels[key] : key, '', key);
      });
      return '<section class="s2p-aq-itv-section"><div class="s2p-aq-itv-line"><strong>A · 目标状态变更预览</strong><small>仅单账号写入 · 复用官方 Admin API</small></div>' +
        '<div class="s2p-aq-itv-diff-grid"><div><small>Priority（数值越小优先级越高）</small><div class="s2p-aq-itv-diff">P' +
        escapeHtml(before.priority) + ' ' + (before.assigned_tier ? itvTag('neutral', before.assigned_tier) : '') + ' → <input type="number" min="1" max="1000" step="1" aria-label="目标优先级" class="s2p-aq-itv-prio-input" data-s2p-itv-prio-input="1" value="' +
        escapeHtml(s.priority) + '"></div><div data-s2p-itv-invalid="1" hidden>请输入 1–1000 的整数</div><div class="s2p-aq-itv-line">' + chips +
        '</div></div><div><small>Schedulable（调度放行状态）</small><div class="s2p-aq-itv-diff">' + itvTag('neutral', itvSched(before.schedulable)) +
        ' → ' + itvTag(after.schedulable ? 'ok' : 'drain', itvSched(after.schedulable)) + '</div>' + opts + '</div></div>' +
        (tags ? '<div class="s2p-aq-itv-line s2p-aq-itv-mutations">' + tags + '</div>' : '') +
        (before.schedulable !== after.schedulable ? '<small data-s2p-itv-order="1">安全写序：先调整 Priority → 成功后再切换 Schedulable（Step 2 失败自动补偿回滚）</small>' : '') +
        '</section>';
    }

    function itvReason(s) {
      return '<section class="s2p-aq-itv-section"><div class="s2p-aq-itv-line"><strong>C · 处置原因（写入审计日志）</strong>' +
        (s.risk ? itvTag('auth', '必填 · 至少 4 字') : '<small>选填</small>') + '</div><div class="s2p-aq-itv-line">' +
        itvActions[s.action][3].map(function (t) { return itvButton('template', t, '', t); }).join('') +
        '</div><textarea class="s2p-aq-itv-reason-input" rows="2" maxlength="200" aria-label="处置原因" data-s2p-itv-reason-input="1" placeholder="说明本次处置背景，将脱敏记入变更审计...">' +
        escapeHtml(s.reason) + '</textarea><small>自动剥离控制字符与敏感凭据 <span data-s2p-itv-reason-count="1"></span></small></section>';
    }

    function itvFeedback(s) {
      var err = s.errorData || {}, d = err.data || {}, after = d.after;
      var title = err.reason || '预演失败', extra = '';
      if (d.status === 'partial_failed') title = '⚠ 上游两步写入部分失败 · 请核对真实落态';
      else if (d.status === 'applied') title = '上游已生效 · 持久层存在降级告警';
      else if (err.reason === 'PERSISTENCE_UNAVAILABLE' || err.reason === 'STATE_LOAD_DEGRADED') {
        title = '持久层只读或受损 · 已安全中止';
        extra = '未执行任何上游写操作，请核查磁盘空间与设置页运行态诊断。';
      } else if (s.stage === 'retry') {
        title = '执行失败或网络异常';
        extra = '重试将自动沿用同一幂等键。';
      }
      if (after && (d.status === 'partial_failed' || (d.status === 'failed' && err.code === 502) || d.status === 'applied')) {
        extra += '<div>Priority · ' + (d.compensation_succeeded ? '已自动补偿回 ' : '真实落态 ') + 'P' + escapeHtml(after.priority) +
          '</div><div>Schedulable · ' + (d.status === 'partial_failed' ? '切换失败，仍为' : '') + itvSched(after.schedulable) + '</div>';
      }
      return '<div role="alert" class="s2p-aq-itv-err-card ' + (d.status === 'partial_failed' ? 's2p-aq-itv-partial-card ' : '') +
        (d.status === 'applied' ? 's2p-aq-itv-chip-warn' : 's2p-aq-itv-chip-blackout') + '"><strong>' + escapeHtml(title) + '</strong><div>' +
        escapeHtml([err.code, err.reason, err.message, d.error_code, d.error_message].filter(Boolean).join(' · ')) + '</div>' +
        escapeHtml((d.persistence_warnings || []).join(' · ')) + extra + (d.run_id ?
          '<div class="s2p-aq-itv-line s2p-aq-itv-run"><span>批次号：</span><button type="button" class="s2p-aq-itv-chip" data-s2p-itv-copy="1" title="点击复制批次号">' +
          escapeHtml(d.run_id) + ' · 复制</button></div>' : '') + '</div>';
    }

    // Keep pasted credentials separated from the preceding word before redaction.
    var itvSecrets = /\bbearer\s+[^\s&;,"']+|[a-z0-9_-]*(?:api[_-]?key|token|secret|password|passwd)["']?\s*[:=]\s*["']?[^\s&;,"']+|\bsk-[a-z0-9_-]{8,}|(?:\/bot|\b(?:bot)?)\d{6,}:[a-z0-9_-]{16,}|\beyJ[a-z0-9_-]+\.[a-z0-9_-]+\.[a-z0-9_-]+/gi;
    var itvSecretStart = new RegExp('^(?:' + itvSecrets.source + ')', 'i');
    var itvInvisible = /[\x00-\x1f\x7f-\x9f\u00ad\u061c\u180e\u200b-\u200f\u202a-\u202e\u2060-\u206f\ufeff]/g;
    var itvGraphic = /[^\s]/;
    try {
      itvInvisible = new RegExp('[\\p{Cc}\\p{Cf}]', 'gu');
      itvGraphic = new RegExp('[\\p{L}\\p{M}\\p{N}\\p{P}\\p{S}]', 'u');
    } catch (_) { /* Older engines use the ES5 ranges above. */ }

    function itvCleanReason(s) {
      // Join split keys and values before masking. Preserve a boundary only
      // where removing an invisible separator would hide a credential.
      var parts = s.reason.replace(/[\r\n\t\u0085]+/g, ' ').split(itvInvisible);
      var clean = parts.pop();
      while (parts.length) {
        var left = parts.pop();
        var boundary = itvSecretStart.test(clean) || /bearer$/i.test(parts.join('') + left);
        clean = left + (boundary ? ' ' : '') + clean;
      }
      clean = clean.replace(/\s+/g, ' ').trim().replace(itvSecrets, '***REDACTED***');
      // Redaction may expand short secrets. Keep whole markers within the wire limit.
      var chars = itvChars(clean);
      if (chars.length <= 200) return clean;
      var cut = chars.slice(0, 200).join('');
      var marker = clean.lastIndexOf('***REDACTED***', cut.length);
      return marker >= 0 && marker + 14 > cut.length ? clean.slice(0, marker).trim() : cut;
    }

    function itvReasonLength(s) {
      return itvChars(itvCleanReason(s).replace(/\*\*\*REDACTED\*\*\*/g, '')).filter(function (c) {
        return itvGraphic.test(c);
      }).length;
    }

    function itvReady(s) {
      return (s.stage === 'preview' || s.stage === 'retry') && !state.authPaused && itvValidPriority(s.priority) &&
        itvChars(s.reason).length <= 200 && (!s.risk || (s.action === 'manual_drain' && s.expanded && s.ack && itvReasonLength(s) >= 4));
    }

    function updateItvInputs(s) {
      var submit = s.el.querySelector('[data-s2p-itv-submit]');
      if (!submit || s.stage === 'submitting') return;
      var valid = itvValidPriority(s.priority);
      var count = s.el.querySelector('[data-s2p-itv-reason-count]');
      var need = s.risk ? 4 - itvReasonLength(s) : 0;
      if (count) {
        count.textContent = (need > 0 ? '还需 ' + need + ' 字 · ' : '') + itvChars(s.reason).length + ' / 200';
        count.classList.toggle('s2p-aq-itv-invalid', need > 0);
      }
      var input = s.el.querySelector('[data-s2p-itv-prio-input]');
      if (input) input.setAttribute('aria-invalid', String(!valid));
      var invalid = s.el.querySelector('[data-s2p-itv-invalid]');
      if (invalid) invalid.hidden = valid;
      var order = s.el.querySelector('[data-s2p-itv-order]');
      if (order) order.hidden = !valid || Number(s.priority) === s.previewData.before.priority;
      submit.disabled = !itvReady(s);
      submit.textContent = s.risk && submit.disabled ? (s.previewData && s.previewData.floor_breach_risk && !s.previewData.blackout_risk ? '已触发护底阻断' : '已触发防全灭阻断') : s.stage === 'retry' ? '原幂等键重试' :
        s.risk ? '强行绕过并执行 Drain' : '确认执行';
    }

    function renderIntervention(s) {
      var busy = s.stage === 'submitting', loading = s.stage === 'preview_loading';
      var d = s.previewData || {}, error = s.errorData && s.errorData.data || {};
      var meta = itvActions[s.action], oldBody = s.el.querySelector('.s2p-aq-itv-modal-body');
      var scroll = oldBody && oldBody.scrollTop;
      var body = s.errorData ? itvFeedback(s) : '';
      var foot = itvButton('close', s.errorData ? '关闭' : '取消', 's2p-aq-btn', 1, busy);
      if (loading) {
        body += '<i class="s2p-aq-skeleton"></i><i class="s2p-aq-skeleton"></i><i class="s2p-aq-skeleton"></i>正在计算跨全分组防全灭影响与安全槽位...';
        foot += itvButton('loading', '预演中...', 's2p-aq-btn', 1, true);
      } else if (s.stage === 'terminal') {
        if (error.run_id && (error.status === 'partial_failed' || (error.before && error.after &&
          (error.before.priority !== error.after.priority || error.before.schedulable !== error.after.schedulable)))) foot += itvButton('rollback', '回滚此批次', 's2p-aq-btn');
        foot += itvButton('refresh', '刷新抽屉真实状态', 's2p-aq-btn s2p-aq-btn-primary');
      } else if (s.stage === 'preview_error') {
        foot += itvButton('preview', '重新预演刷新状态', 's2p-aq-btn');
      } else {
        body += itvDiff(s, d) + itvImpact(s, d) + itvReason(s);
        if (d.warnings && d.warnings.length) body += '<small>' + escapeHtml(d.warnings.join(' · ')) + '</small>';
        if (s.errorData) foot += itvButton('preview', '重新预演刷新状态', 's2p-aq-btn');
        foot += '<button type="button" data-s2p-itv-submit="1" class="s2p-aq-btn ' +
          (s.risk || s.action === 'manual_drain' ? 's2p-aq-btn-danger-solid' : 's2p-aq-btn-primary') + '" disabled>' +
          (busy ? '<span class="s2p-aq-spin">↻</span> 执行中...' : '确认执行') + '</button>';
      }
      s.el.innerHTML = '<div role="dialog" aria-modal="true" aria-label="单账号应急处置确认" class="s2p-aq-itv-modal" data-s2p-plugin="account-quality">' +
        '<div class="s2p-aq-itv-modal-head"><div><div class="s2p-aq-itv-line">' + itvTag(meta[2], meta[0]) + ' 单账号应急处置确认</div><div class="s2p-aq-itv-ellipsis">' +
        escapeHtml((d.account_name || s.account.name || '') + ' #' + s.accountId + ' · ' + (d.platform || s.account.platform || '—') + ' · ' + (d.runtime_status || s.account.status || '—')) +
        '</div></div>' + itvButton('close', '×', 's2p-aq-close-btn', 1, busy) + '</div><div class="s2p-aq-itv-modal-body">' + body +
        '</div><div class="s2p-aq-itv-modal-foot"><small>' + (loading ? '仅预演' : s.stage === 'terminal' ? '已保留现场 · 请核对上游状态' : '幂等保护已开启') + '</small>' + foot + '</div></div>';
      if (busy) {
        var controls = s.el.querySelectorAll('button,input,textarea');
        for (var i = 0; i < controls.length; i++) controls[i].disabled = true;
      } else updateItvInputs(s);
      var el = s.el.querySelector('.s2p-aq-itv-modal-body');
      if (el) el.scrollTop = s.errorData && !s.expanded ? 0 : scroll || 0;
      var close = s.el.querySelector(s.expanded ? '[data-s2p-itv-toggle-bypass]' : '[data-s2p-itv-close]');
      if (!busy && close && close.focus) close.focus({ preventScroll: true });
    }

    function closeIntervention(force) {
      var s = state.intervention;
      if (!s || (!force && s.stage === 'submitting')) return;
      state.intervention = null;
      s.reqSeq++;
      if (s.abortCtrl) s.abortCtrl.abort();
      window.clearTimeout(s.copyTimer);
      s.el.removeEventListener('click', onItvClick);
      s.el.removeEventListener('input', onItvEdit);
      s.el.removeEventListener('change', onItvEdit);
      s.el.remove();
      if (!force && s.lastFocusEl && s.lastFocusEl.isConnected && s.lastFocusEl.focus) s.lastFocusEl.focus({ preventScroll: true });
    }

    function openIntervention(account, action, trigger) {
      if (state.authPaused || itvBlocked(account) || !Array.isArray(itvActions[action]) ||
          !/^[1-9][0-9]*$/.test(String(account.account_id)) || Number(account.account_id) > 9007199254740991) return;
      if (state.intervention && state.intervention.stage === 'submitting') return;
      closeIntervention(true);
      var s = {
        account: account, accountId: Number(account.account_id), action: action, reqSeq: 0,
        reason: '', enable: true, reset: false, showEnable: action === 'clear_auth_lock' && account.schedulable === false,
        el: document.createElement('div'), lastFocusEl: trigger || document.activeElement
      };
      state.intervention = s;
      s.el.className = 's2p-aq-modal-backdrop s2p-aq-itv-modal-backdrop';
      s.el.setAttribute('data-s2p-plugin', PLUGIN_ID);
      s.el.setAttribute('data-s2p-itv-backdrop', '1');
      s.el.addEventListener('click', onItvClick);
      s.el.addEventListener('input', onItvEdit);
      s.el.addEventListener('change', onItvEdit);
      ensurePortal().appendChild(s.el);
      requestIntervention(s, true);
    }

    function requestIntervention(s, preview) {
      if (s.stage === 'submitting' || (!preview && !itvReady(s))) return;
      var seq = nextItvRequest(s);
      var payload = { account_id: s.accountId, action: s.action, dry_run: preview };
      if (s.showEnable) payload.enable_schedulable = s.enable;
      if (s.action === 'manual_undrain') payload.reset_watermarks = s.reset;
      if (preview) {
        s.expanded = s.ack = false;
        s.idempotencyKey = '';
        s.previewData = null;
        s.stage = 'preview_loading';
      } else {
        s.stage = 'submitting';
        payload.reason = itvCleanReason(s);
        if (s.action === 'manual_drain') payload.acknowledge_blackout_risk = s.risk && s.expanded && s.ack;
        if (!s.idempotencyKey) s.idempotencyKey = 'itv-' + s.accountId + '-' + s.action + '-' + Date.now() + '-' + Math.random().toString(36).slice(2);
        payload.idempotency_key = s.idempotencyKey;
      }
      if (itvValidPriority(s.priority)) payload.target_priority = Number(s.priority);
      s.errorData = null;
      renderIntervention(s);

      function current() {
        return state.mounted && state.intervention === s && s.reqSeq === seq;
      }
      function invalidResponse() {
        s.errorData = { message: '处置响应与请求不符，请重新核对账号状态' };
        s.stage = 'preview_error';
        renderIntervention(s);
      }
      function validLists(d) {
        return (!d.group_impacts || (Array.isArray(d.group_impacts) && d.group_impacts.every(function (g) { return g && typeof g === 'object'; }))) &&
          (!d.after || !d.after.cleared_fields || Array.isArray(d.after.cleared_fields)) &&
          (!d.warnings || Array.isArray(d.warnings)) && (!d.persistence_warnings || Array.isArray(d.persistence_warnings));
      }
      function failed(err) {
        if (!current()) return;
        err = err || { message: '网络异常' };
        var d = err.data || {};
        if (!validLists(d) || (d.account_id != null && Number(d.account_id) !== s.accountId) ||
            (d.action && d.action !== s.action)) return invalidResponse();
        s.errorData = err;
        if (!preview && err.code !== 409 && (d.status === 'partial_failed' || d.status === 'applied' || d.status === 'noop')) {
          s.stage = 'terminal';
          s.previewData = d;
          syncIntervention(s.accountId, d);
          if (d.persistence_warnings && d.persistence_warnings.length) itvToast(s.accountId, '持久层降级 · ' + d.persistence_warnings.join(' · '), true);
        } else if (!preview && err.code === 409 && (err.reason === 'GROUP_BLACKOUT_GUARD'||err.reason === 'GROUP_SLA_FLOOR_GUARD') && s.action === 'manual_drain' && d.before && d.after) {
          s.stage = 'preview';
          s.previewData = d;
          if(err.reason==='GROUP_SLA_FLOOR_GUARD') s.previewData.floor_breach_risk=true;
          else s.previewData.blackout_risk = true;
          s.risk = true;
          s.expanded = s.ack = false;
          s.idempotencyKey = '';
        } else {
          s.stage = !preview && (!err.code || err.isTimeout || Number(err.code) >= 500) ? 'retry' : 'preview_error';
        }
        renderIntervention(s);
      }
      apiFetch('/scheduling/intervene', {
        method: 'POST', body: payload, signal: s.abortCtrl && s.abortCtrl.signal, ignore404: true
      }).then(function (d) {
        if (!current()) return;
        if (!d || Number(d.account_id) !== s.accountId || d.action !== s.action || d.dry_run !== preview ||
            !validLists(d) || !d.before || !d.after || typeof d.before.schedulable !== 'boolean' ||
            typeof d.after.schedulable !== 'boolean' || !itvValidPriority(d.before.priority) || !itvValidPriority(d.after.priority) ||
            (!preview && d.status !== 'applied' && d.status !== 'noop' &&
              !(d.status === 'partial_failed' && d.run_id && d.idempotent_replay === true))) return invalidResponse();
        if (preview && (d.status === 'preview' || d.status === 'noop') && !itvBlocked(d)) {
          // The server snapshot may disagree with a cached drawer. Preview again with the exact live option.
          var show = s.action === 'clear_auth_lock' && d.before.schedulable === false;
          if (show !== s.showEnable) {
            s.showEnable = show;
            if (!s.reconciled) {
              s.reconciled = true;
              requestIntervention(s, true);
            } else failed({ message: '调度状态变化，请重新预演' });
            return;
          }
          s.reconciled = false;
          s.previewData = d;
          s.priority = String(d.after.priority == null ? '' : d.after.priority);
          s.risk = itvRisk(s, d);
          s.stage = 'preview';
          renderIntervention(s);
        } else if (!preview && (d.status === 'applied' || d.status === 'noop') && !(d.persistence_warnings && d.persistence_warnings.length)) {
          s.stage = 'complete';
          closeIntervention(false);
          syncIntervention(s.accountId, d);
          itvToast(s.accountId, (d.status === 'noop' ? '无需变更' : '已执行') + '「' + itvActions[s.action][0] + '」' +
            (d.before && d.after ? ' · P' + d.before.priority + ' → P' + d.after.priority : '') + (d.idempotent_replay ? '（幂等命中）' : ''));
        } else failed({ reason: d.error_code, message: d.error_message || (preview ? '请核对预演结果' : ''), data: d });
      }, failed);
    }

    function onItvEdit(e) {
      var s = state.intervention, t = e.target;
      if (!s || (s.stage !== 'preview' && s.stage !== 'retry')) return;
      if (e.type === 'input') {
        if (t.hasAttribute('data-s2p-itv-prio-input')) {
          if (s.priority === t.value) return;
          s.priority = t.value;
        } else if (t.hasAttribute('data-s2p-itv-reason-input')) {
          if (s.reason === t.value) return;
          s.reason = t.value;
        } else return;
      } else if (t.hasAttribute('data-s2p-itv-bypass-check')) {
        s.ack = t.checked;
      } else {
        if (t.hasAttribute('data-s2p-itv-enable-schedulable')) s.enable = t.checked;
        else if (t.hasAttribute('data-s2p-itv-reset-watermarks')) s.reset = t.checked;
        else return;
        requestIntervention(s, true);
        return;
      }
      s.idempotencyKey = '';
      s.stage = 'preview';
      updateItvInputs(s);
    }

    function onItvClick(e) {
      var s = state.intervention;
      if (!s || s.stage === 'submitting') return;
      var t = e.target.closest('button') || e.target;
      if (t === s.el || t.hasAttribute('data-s2p-itv-close')) return closeIntervention(false);
      if (t.hasAttribute('data-s2p-itv-preview')) return requestIntervention(s, true);
      if (t.hasAttribute('data-s2p-itv-submit')) return requestIntervention(s, false);
      if (t.hasAttribute('data-s2p-itv-refresh')) {
        closeIntervention(false);
        return syncIntervention(s.accountId);
      }
      if (t.hasAttribute('data-s2p-itv-copy')) return copyToClipboard(s.errorData.data.run_id, t, s);
      if (t.hasAttribute('data-s2p-itv-rollback')) {
        closeIntervention(false);
        return openRollbackModal(s.errorData.data.run_id, [s.accountId], '单号 #' + s.accountId, s.lastFocusEl);
      }
      if (t.hasAttribute('data-s2p-itv-toggle-bypass') && s.risk && (s.stage === 'preview' || s.stage === 'retry')) {
        s.expanded = !s.expanded;
        s.ack = false;
        s.idempotencyKey = '';
        s.stage = 'preview';
        renderIntervention(s);
        return;
      }
      var key = t.hasAttribute('data-s2p-itv-priority') ? 'priority' : t.hasAttribute('data-s2p-itv-template') ? 'template' : '';
      if (key) {
        var input = s.el.querySelector(key === 'priority' ? '[data-s2p-itv-prio-input]' : '[data-s2p-itv-reason-input]');
        input.value = t.getAttribute('data-s2p-itv-' + key);
        onItvEdit({ type: 'input', target: input });
        input.focus();
      }
    }

    /* -------------------- 560px Account Quality Diagnostic Drawer -------------------- */

    function openDiagnosticDrawer(accountId, notice) {
      hideTooltip();
      closePopover();
      closeDiagnosticDrawer();
      state.drawerAudit = { entries: [], reqSeq: 0, loading: true, notice: notice };
      state.drawerAccountId = String(accountId);
      state.drawerData = null;
      state.drawerLoading = true;
      state.drawerError = null;
      fetchDrawerDetail(state.drawerAccountId);
      loadDrawerAudit();
    }

    function closeDiagnosticDrawer() {
      if (state.drawerAccountId) closeIntervention(true);
      state.detailSeq++;
      if (state.drawerAudit) {
        if (state.drawerAudit.abortCtrl) state.drawerAudit.abortCtrl.abort();
        window.clearTimeout(state.drawerAudit.timer);
        state.drawerAudit = null;
      }
      if (state.detailController) {
        try { state.detailController.abort(); } catch (_) {}
        state.detailController = null;
      }
      state.drawerAccountId = null;
      state.drawerData = null;
      state.drawerLoading = false;
      state.drawerError = null;
      if (state.drawerEl) {
        state.drawerEl.removeEventListener('click', onDrawerClick);
        state.drawerEl.removeEventListener('mousemove', onDrawerChartHover);
        state.drawerEl.removeEventListener('mouseleave', onDrawerChartLeave);
        state.drawerEl.remove();
        state.drawerEl = null;
      }
    }

    function fetchDrawerDetail(accountId, silent) {
      var seq = ++state.detailSeq;
      if (!state.mounted || !accountId) return;
      if (state.detailController) {
        try { state.detailController.abort(); } catch (_) {}
      }
      var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
      state.detailController = controller;
      state.drawerLoading = true;
      state.drawerError = null;
      if (!silent) renderDrawer();

      var qs = '?window=' + encodeURIComponent(state.window) +
        '&include_recovered_failovers=' + (state.includeRecovered ? 'true' : 'false');

      apiFetch('/accounts/' + encodeURIComponent(accountId) + '/detail' + qs, {
        signal: controller ? controller.signal : undefined,
        ignore404: true
      }).then(function (data) {
        if (!state.mounted || seq !== state.detailSeq || state.drawerAccountId !== String(accountId)) return;
        state.drawerLoading = false;
        state.drawerData = data;
        if (data && data.account_meta && data.account_meta.name) {
          state.accountNames.set(String(accountId), data.account_meta.name);
        }
        if (silent) renderDrawerControlSlot();
        else renderDrawer();
      }).catch(function (err) {
        if (!state.mounted || seq !== state.detailSeq || state.drawerAccountId !== String(accountId)) return;
        if (err && err.name === 'AbortError') return;
        state.drawerLoading = false;
        if (silent && state.drawerData && err.code !== 404) {
          itvToast(accountId, '未能同步最新调度状态，请重新打开诊断抽屉', true);
          return;
        }
        if (err && err.code === 404) {
          state.drawerData = null;
          state.drawerError = '账号不存在或已删除';
        } else {
          state.drawerError = (err && err.message) ? err.message : '加载账号诊断详情失败';
        }
        renderDrawer();
      });
    }

    function renderDrawer() {
      if (!state.drawerAccountId) return;
      var portal = ensurePortal();
      if (!state.drawerEl || !state.drawerEl.isConnected) {
        state.drawerEl = document.createElement('div');
        state.drawerEl.className = 's2p-aq-drawer-backdrop';
        state.drawerEl.setAttribute('data-s2p-plugin', PLUGIN_ID);
        state.drawerEl.addEventListener('click', onDrawerClick);
        state.drawerEl.addEventListener('mousemove', onDrawerChartHover);
        state.drawerEl.addEventListener('mouseleave', onDrawerChartLeave);
        portal.appendChild(state.drawerEl);
      }

      var id = state.drawerAccountId;
      var data = state.drawerData;
      var meta = (data && data.account_meta) || null;
      var summary = (data && data.summary) || state.metricsCache.get(id) || null;
      var name = (meta && meta.name) || state.accountNames.get(id) || ('账号 #' + id);
      var opsEnabled = data && data.data_completeness
        ? data.data_completeness.ops_monitoring_enabled !== false
        : state.dataCompleteness.ops_monitoring_enabled !== false;

      var winBtns = WINDOWS.map(function (w) {
        var active = w === state.window ? ' s2p-aq-active' : '';
        return '<button type="button" class="s2p-aq-seg-btn' + active + '" data-s2p-drawer-win="' + w + '">' + w + '</button>';
      }).join('');

      var platformTag = meta && (meta.platform || meta.type)
        ? '<span class="s2p-aq-drawer-meta-tag">' + escapeHtml([meta.platform, meta.type].filter(Boolean).join(' · ')) + '</span>'
        : '';

      var headerBadge = summary
        ? renderHealthBadgeHtml(summary.health_grade) +
          (summary.health_score != null ? '<span class="s2p-aq-tt-score">' + summary.health_score + ' 分</span>' : '')
        : '';

      // Live Runtime Restriction Banner
      var runtimeBannerHtml = renderRuntimeBannerHtml(meta, summary, data && data.generated_at);

      var bodyHtml = '';
      if (state.drawerLoading && !data) {
        bodyHtml =
          '<div class="s2p-aq-kpi-grid">' +
            '<div class="s2p-aq-kpi-card"><span class="s2p-aq-skeleton s2p-aq-sk-sub"></span><span class="s2p-aq-skeleton s2p-aq-sk-main" style="height:22px;width:96px"></span></div>' +
            '<div class="s2p-aq-kpi-card"><span class="s2p-aq-skeleton s2p-aq-sk-sub"></span><span class="s2p-aq-skeleton s2p-aq-sk-main" style="height:22px;width:96px"></span></div>' +
            '<div class="s2p-aq-kpi-card"><span class="s2p-aq-skeleton s2p-aq-sk-sub"></span><span class="s2p-aq-skeleton s2p-aq-sk-main" style="height:22px;width:96px"></span></div>' +
            '<div class="s2p-aq-kpi-card"><span class="s2p-aq-skeleton s2p-aq-sk-sub"></span><span class="s2p-aq-skeleton s2p-aq-sk-main" style="height:22px;width:96px"></span></div>' +
            '<div class="s2p-aq-kpi-card s2p-aq-kpi-card-wide"><span class="s2p-aq-skeleton s2p-aq-sk-sub"></span><span class="s2p-aq-skeleton s2p-aq-sk-main" style="height:22px;width:140px"></span></div>' +
          '</div>' +
          '<div class="s2p-aq-empty-box">正在加载时序趋势与错误明细...</div>';
      } else if (state.drawerError && !data) {
        bodyHtml =
          '<div class="s2p-aq-empty-box">' +
            '<div style="margin-bottom:8px">' + escapeHtml(state.drawerError) + '</div>' +
            '<button type="button" class="s2p-aq-btn" data-s2p-drawer-retry="1">重新加载</button>' +
          '</div>';
      } else if (data) {
        bodyHtml =
          renderDrawerKpisHtml(summary, meta, opsEnabled, data.generated_at) +
          renderDrawerScoreBreakdownHtml(summary) +
          renderDrawerTimeseriesHtml(data.timeseries || []) +
          renderDrawerErrorBreakdownHtml(summary, data.error_breakdown || [], opsEnabled) +
          renderDrawerModelBreakdownHtml(data.model_breakdown || []) +
          renderDrawerRecentErrorsHtml(data.recent_errors || [], data.generated_at);
      }

      var oldBody = state.drawerEl.querySelector('.s2p-aq-drawer-body');
      var scroll = oldBody && oldBody.scrollTop;
      state.drawerEl.innerHTML =
        '<div class="s2p-aq-drawer" role="dialog" aria-label="账号质量诊断">' +
          '<div class="s2p-aq-drawer-header">' +
            '<div class="s2p-aq-drawer-head-top">' +
              '<div class="s2p-aq-drawer-title-wrap">' +
                '<div class="s2p-aq-drawer-title-row">' +
                  '<span class="s2p-aq-drawer-name">' + escapeHtml(name) + '</span>' +
                  '<span class="s2p-aq-drawer-meta-tag">#' + escapeHtml(id) + '</span>' +
                  platformTag +
                '</div>' +
                '<div class="s2p-aq-drawer-title-row">' + headerBadge + '</div>' +
              '</div>' +
              '<button type="button" class="s2p-aq-close-btn" data-s2p-drawer-close="1" aria-label="关闭">×</button>' +
            '</div>' +
            '<div class="s2p-aq-drawer-controls">' +
              '<div class="s2p-aq-seg">' + winBtns + '</div>' +
              '<span class="s2p-aq-section-hint">' +
                (state.drawerLoading ? '刷新中...' : ('口径: ' + (state.includeRecovered ? '含已恢复切流' : '仅客户端可见错误'))) +
              '</span>' +
            '</div>' +
          '</div>' +
          (state.drawerAudit && state.drawerAudit.notice
            ? '<div role="status" class="s2p-aq-wd-notice">' + escapeHtml(state.drawerAudit.notice) + '</div>' : '') +
          runtimeBannerHtml +
          '<div class="s2p-aq-itv-drawer-dock" data-s2p-itv-slot="drawer-control"></div>' +
          '<div class="s2p-aq-drawer-body">' + bodyHtml + '<div data-s2p-itv-slot="drawer-audit"></div></div>' +
          '<div class="s2p-aq-itv-toast-host" data-s2p-itv-slot="drawer-toast"></div>' +
        '</div>';
      renderDrawerControlSlot();
      renderDrawerAuditSlot();
      if (scroll) state.drawerEl.querySelector('.s2p-aq-drawer-body').scrollTop = scroll;
    }

    function renderRuntimeBannerHtml(meta, summary, genAt) {
      var isErr = (meta && meta.status === 'error') || (summary && summary.account_runtime_status === 'error');
      var isLimited = !!(summary && (summary.is_rate_limited_now || summary.is_overloaded_now || summary.is_temp_unsched_now));
      if (!isErr && !isLimited) return '';

      var titleParts = [];
      if (isErr) titleParts.push('账号停摆 (error)');
      if (summary && summary.is_rate_limited_now) titleParts.push('上游限流冷却中');
      if (summary && summary.is_overloaded_now) titleParts.push('过载退避中');
      if (summary && summary.is_temp_unsched_now) titleParts.push('临时不可调度');

      var recoverText = summary && summary.runtime_recover_at
        ? formatRecoveryCountdown(summary.runtime_recover_at, genAt || state.generatedAt)
        : '';
      var reasonMsg = (meta && (meta.error_message || meta.temp_unschedulable_reason)) || '';
      var cls = isErr ? 's2p-aq-runtime-banner-error' : 's2p-aq-runtime-banner-warn';

      return '<div class="s2p-aq-runtime-banner ' + cls + '">' +
        '<div class="s2p-aq-runtime-banner-title">' +
          '<span>⚠ ' + escapeHtml(titleParts.join(' · ')) + '</span>' +
          (recoverText ? '<span>' + escapeHtml(recoverText) + '</span>' : '') +
        '</div>' +
        (reasonMsg ? '<div class="s2p-aq-runtime-banner-msg">' + escapeHtml(reasonMsg) + '</div>' : '') +
      '</div>';
    }

    function renderDrawerKpisHtml(s, meta, opsEnabled, genAt) {
      s = s || {};
      var rateVal = !opsEnabled
        ? '<span class="s2p-aq-val-degraded">监控未开</span>'
        : ((s.total_requests || 0) === 0
            ? '—'
            : escapeHtml(formatRate(s.success_rate_pct, true)) +
              ' <span style="font-size:12px;font-weight:500" class="' + getErrorRateColorClass(s) + '">(错率 ' + escapeHtml(formatRate(s.error_rate_pct, true)) + ')</span>');

      var ttftPrimary = (s.ttft_sample_count || 0) > 0
        ? ('P95 ' + formatLatency(s.ttft_p95_ms))
        : ((s.success_count || 0) > 0 ? '非流式' : '—');
      var ttftSub = (s.ttft_sample_count || 0) > 0
        ? ('P50 ' + formatLatency(s.ttft_p50_ms) + ' · 均值 ' + formatLatency(s.ttft_avg_ms) + ' · P99 ' + formatLatency(s.ttft_p99_ms))
        : ('总耗时 P50 ' + formatLatency(s.duration_p50_ms) + ' · P95 ' + formatLatency(s.duration_p95_ms));

      var statusText = meta ? (meta.status || 'active') : (s.account_runtime_status || 'active');
      var schedText = meta ? (meta.schedulable ? '可调度' : '已暂停调度') : '—';
      var lastUsed = meta && meta.last_used_at ? formatAgeFromIso(meta.last_used_at, genAt) : '暂无记录';

      var cTh = getCacheThresholds();
      var cTot = Number(s.cache_total_input_tokens) || 0;
      var cRead = Number(s.cache_read_tokens) || 0;
      var cCreate = Number(s.cache_creation_tokens) || 0;
      var cUncached = Number(s.input_tokens) || Math.max(0, cTot - cRead - cCreate);
      var hasCache = cTot > 0 && s.cache_hit_rate_pct != null && isFinite(Number(s.cache_hit_rate_pct));
      var cTier = getCacheVisualTier(s.cache_hit_rate_pct, cTot, cTh);
      var cGradeBadge = (hasCache && cTier.badgeText)
        ? ' <span class="s2p-aq-cgrade ' + cTier.badgeCls + '">' + escapeHtml(cTier.badgeText) + '</span>'
        : '';
      var cValHtml = hasCache
        ? ('<span class="' + cTier.valCls + '">' + escapeHtml(Number(s.cache_hit_rate_pct).toFixed(2) + '%') + '</span>' +
           cGradeBadge +
           (cTot < cTh.min_input_tokens ? ' <span class="s2p-aq-kpi-sub">(&lt;' + escapeHtml(formatCompactTokens(cTh.min_input_tokens)) + ')</span>' : ''))
        : '<span class="s2p-aq-val-muted">—</span>';
      var cRightHint = '';
      if (hasCache) {
        var extraParts = ['阈值 ' + cTh.good_pct + '% / ' + cTh.warn_pct + '%', '全量口径 ' + Number(s.cache_hit_rate_pct).toFixed(1) + '%'];
        if (s.cache_eligible_hit_rate_pct != null && isFinite(Number(s.cache_eligible_hit_rate_pct))) {
          extraParts.push('可缓存口径 (评分基准) ' + Number(s.cache_eligible_hit_rate_pct).toFixed(1) + '%');
        }
        extraParts.push('总输入 ' + formatCompactTokens(cTot));
        cRightHint = '<span class="s2p-aq-kpi-sub">' + escapeHtml(extraParts.join(' · ')) + '</span>';
      }
      var cSubText = '当前窗口内暂无 Prompt Cache Token 记录';
      var cDiagHtml = '';
      if (hasCache) {
        var rPct = (cRead * 100 / cTot).toFixed(1);
        var crPct = (cCreate * 100 / cTot).toFixed(1);
        var uPct = Math.max(0, 100 - Number(rPct) - Number(crPct)).toFixed(1);
        cSubText =
          '读 ' + formatCompactTokens(cRead) + ' (' + rPct + '%) · ' +
          '写 ' + formatCompactTokens(cCreate) + ' (' + crPct + '%) · ' +
          '未命中 ' + formatCompactTokens(cUncached) + ' (' + uPct + '%) · 分母含写缓存';
        var cDiagHint = buildCacheDiagnosticHint(s.cache_hit_rate_pct, cCreate, cTot, cTh);
        if (cDiagHint) {
          cDiagHtml = '<div class="s2p-aq-cache-diag-hint">' + escapeHtml(cDiagHint) + '</div>';
        }
      }

      var tpsTh = getTPSThresholds();
      var tpsN = Number(s.tps_sample_count) || 0;
      var hasTps = tpsN > 0 && s.tps_effective != null && isFinite(Number(s.tps_effective));
      var tpsTier = getTPSVisualTier(s.tps_effective, tpsN, tpsTh);
      var tpsPen = getEffectiveMetricTPSPenalty(s);
      var tpsBadge = (hasTps && tpsTier.badgeText)
        ? ' <span class="s2p-aq-cgrade ' + tpsTier.badgeCls + '">' + escapeHtml(tpsTier.badgeText) + '</span>'
        : '';
      var tpsValHtml = hasTps
        ? ('<span class="' + tpsTier.valCls + '">' + escapeHtml(formatTPS(s.tps_effective)) + '</span>' +
           tpsBadge +
           (tpsTh.enabled && tpsPen > 0 ? '<span class="s2p-aq-tps-pen-tag">-' + escapeHtml(tpsPen.toFixed(1)) + '分</span>' : ''))
        : '<span class="s2p-aq-val-muted">—</span>';
      var tpsRightHint = hasTps
        ? '<span class="s2p-aq-kpi-sub">' + escapeHtml('正常 ≥' + tpsTh.good_tps + ' · 扣分 <' + tpsTh.warn_tps + ' · 口径 ' + formatTPSSource(s.tps_source)) + '</span>'
        : '<span class="s2p-aq-kpi-sub">' + escapeHtml('正常 ≥' + tpsTh.good_tps + ' · 扣分 <' + tpsTh.warn_tps + ' TPS') + '</span>';
      var tpsSubText = hasTps
        ? ('P50 ' + formatTPS(s.tps_p50, false) + ' · 加权均值 ' + formatTPS(s.tps_avg, false) + ' · ' + tpsN + ' 条有效样本 · 总输出 ' + formatCompactTokens(s.output_tokens || 0) + ' tok')
        : '当前窗口内暂无满足门槛（≥32 output tokens）的文本输出样本';

      var exemptCount = Number(s.exempt_error_count) || 0;
      var exemptKpiHintHtml = exemptCount > 0
        ? '<span class="s2p-aq-exempt-hint" title="余额不足、404模型不支持、客户端参数错及内容审计拦截已自动豁免">已豁免 ' + escapeHtml(exemptCount) + ' 条非上游错误，不扣分</span>'
        : '';

      return '<div class="s2p-aq-kpi-grid">' +
        '<div class="s2p-aq-kpi-card">' +
          '<span class="s2p-aq-kpi-label">成功率 / 请求构成</span>' +
          '<div class="s2p-aq-kpi-val">' + rateVal + '</div>' +
          '<span class="s2p-aq-kpi-sub">成功 ' + (s.success_count || 0) + ' / 错误 ' + (s.error_count || 0) + ' / 总计 ' + (s.total_requests || 0) + '</span>' +
          exemptKpiHintHtml +
        '</div>' +
        '<div class="s2p-aq-kpi-card">' +
          '<span class="s2p-aq-kpi-label">TTFT 首字延迟分位</span>' +
          '<div class="s2p-aq-kpi-val ' + getTtftColorClass(s) + '">' + escapeHtml(ttftPrimary) + '</div>' +
          '<span class="s2p-aq-kpi-sub">' + escapeHtml(ttftSub) + '</span>' +
        '</div>' +
        '<div class="s2p-aq-kpi-card">' +
          '<span class="s2p-aq-kpi-label">Failover 与终端影响面</span>' +
          '<div class="s2p-aq-kpi-val">客户端可见 ' + (s.client_visible_error_count || 0) + '</div>' +
          '<span class="s2p-aq-kpi-sub">切流已恢复 ' + (s.recovered_failover_count || 0) + ' 次</span>' +
        '</div>' +
        '<div class="s2p-aq-kpi-card">' +
          '<span class="s2p-aq-kpi-label">实时调度态</span>' +
          '<div class="s2p-aq-kpi-val" data-s2p-itv-runtime="1">' + escapeHtml(statusText + ' · ' + schedText) + '</div>' +
          '<span class="s2p-aq-kpi-sub">最近使用: ' + escapeHtml(lastUsed) + '</span>' +
        '</div>' +
        '<div class="s2p-aq-kpi-card s2p-aq-kpi-card-wide">' +
          '<div class="s2p-aq-kpi-wide-top">' +
            '<span class="s2p-aq-kpi-label">输出吞吐速度 (TPS · Tokens/s)</span>' +
            tpsRightHint +
          '</div>' +
          '<div class="s2p-aq-kpi-val">' + tpsValHtml + '</div>' +
          '<span class="s2p-aq-kpi-sub">' + escapeHtml(tpsSubText) + '</span>' +
        '</div>' +
        '<div class="s2p-aq-kpi-card s2p-aq-kpi-card-wide">' +
          '<div class="s2p-aq-kpi-wide-top">' +
            '<span class="s2p-aq-kpi-label">Prompt Cache 缓存命中率</span>' +
            cRightHint +
          '</div>' +
          '<div class="s2p-aq-kpi-val">' + cValHtml + '</div>' +
          (hasCache ? renderCacheStackBarHtml(cRead, cCreate, cUncached, cTot, 's2p-aq-cache-stack-bar-lg') : '') +
          '<span class="s2p-aq-kpi-sub">' + escapeHtml(cSubText) + '</span>' +
          cDiagHtml +
        '</div>' +
      '</div>';
    }

    function renderDrawerScoreBreakdownHtml(s) {
      if (!s || !s.score_breakdown) return '';
      var b = s.score_breakdown;
      var dimRows = extractDimBreakdownRows(b, state.config && state.config.scoring);
      var barsHtml = dimRows.map(function (d) {
        if (!d.enabled) {
          return '<div class="s2p-aq-bar-row s2p-aq-bar-row-disabled">' +
            '<div class="s2p-aq-bar-meta"><span>' + escapeHtml(d.label) + '</span><span class="s2p-aq-dim-tag-off">未参与评分</span></div>' +
            '<div class="s2p-aq-bar-track"><div class="s2p-aq-bar-fill" style="width:0%"></div></div>' +
          '</div>';
        }
        if (!d.available) {
          return '<div class="s2p-aq-bar-row s2p-aq-bar-row-nodata">' +
            '<div class="s2p-aq-bar-meta"><span>' + escapeHtml(d.label) + '</span><span class="s2p-aq-dim-tag-nodata">无数据</span></div>' +
            '<div class="s2p-aq-bar-track s2p-aq-bar-track-nodata"><div class="s2p-aq-bar-fill" style="width:0%"></div></div>' +
          '</div>';
        }
        var v = Math.max(0, Math.min(100, Number(d.score) || 0));
        var col = getScoreColor(v);
        var wBadge = d.weightPct != null ? (' <span class="s2p-aq-dim-weight-tag">权重 ' + d.weightPct + '%</span>') : '';
        return '<div class="s2p-aq-bar-row">' +
          '<div class="s2p-aq-bar-meta"><span>' + escapeHtml(d.label) + wBadge + '</span><strong>' + escapeHtml(v.toFixed(1)) + '</strong></div>' +
          '<div class="s2p-aq-bar-track"><div class="s2p-aq-bar-fill" style="width:' + v.toFixed(1) + '%;background:' + col + '"></div></div>' +
        '</div>';
      }).join('');

      var latText = s.latency_ms_latest != null
        ? (formatLatency(s.latency_ms_latest) + ' · ' + formatLatencySource(s.latency_source) + (s.latency_ms_age_sec != null ? ' (' + formatRelativeAge(s.latency_ms_age_sec) + ')' : ''))
        : formatLatencySource(s.latency_source);

      var confPct = b.confidence != null ? Math.round(Number(b.confidence) * 100) + '%' : '—';
      var penText = b.penalty && b.penalty > 0 ? (' · 实时罚分 -' + Number(b.penalty).toFixed(0)) : '';
      var tpsPenVal = b.tps_penalty && Number(b.tps_penalty) > 0 ? Number(b.tps_penalty) : 0;
      if (tpsPenVal > 0) {
        penText += ' · 低TPS罚分 -' + tpsPenVal.toFixed(1);
      }
      var ttftPenVal = b.ttft_penalty && Number(b.ttft_penalty) > 0 ? Number(b.ttft_penalty) : 0;
      if (ttftPenVal > 0) {
        penText += ' · 高TTFT罚分 -' + ttftPenVal.toFixed(1);
      }
      var tpsAlertHtml = '';
      if (tpsPenVal > 0) {
        var bTpsVal = b.tps_value != null && isFinite(Number(b.tps_value)) ? formatTPS(b.tps_value) : formatTPS(s.tps_effective);
        var bTpsTh = getTPSThresholds();
        tpsAlertHtml +=
          '<div class="s2p-aq-tps-row-alert">' +
            '<span><strong>TPS 低速扣分已触发（评分窗 15m/1h/6h）：</strong>实测 ' + escapeHtml(bTpsVal) + '（低于扣分线 ' + escapeHtml(bTpsTh.warn_tps) + ' TPS）</span>' +
            '<strong>-' + escapeHtml(tpsPenVal.toFixed(1)) + ' 分</strong>' +
          '</div>';
      }
      if (ttftPenVal > 0) {
        var bTtftAvg = b.ttft_penalty_avg_ms != null ? formatLatency(b.ttft_penalty_avg_ms) : formatLatency(s.ttft_avg_ms);
        var bTtftWarn = (state.config && state.config.scoring && state.config.scoring.ttft_penalty && Number(state.config.scoring.ttft_penalty.warn_ms) > 0)
          ? Number(state.config.scoring.ttft_penalty.warn_ms) : 10000;
        tpsAlertHtml +=
          '<div class="s2p-aq-tps-row-alert">' +
            '<span><strong>首字 TTFT 强制扣分已触发（评分窗 15m/1h/6h）：</strong>实测均值 ' + escapeHtml(bTtftAvg) + '（高于绝对红线 ' + escapeHtml(formatLatency(bTtftWarn)) + '）</span>' +
            '<strong>-' + escapeHtml(ttftPenVal.toFixed(1)) + ' 分</strong>' +
          '</div>';
      }
      var isHoldMissing = s.hysteresis_status === 'insufficient_data';
      var headHintHtml = isHoldMissing
        ? ('<span class="s2p-aq-chip s2p-aq-chip-missing">缺信号 · 保持' + (s.current_priority != null ? (' P' + escapeHtml(s.current_priority)) : '') + '</span>')
        : ((s.dynamic_score != null ? ('动态分 ' + Number(s.dynamic_score).toFixed(1)) : '') +
           (s.projected_priority != null ? (' · ' + formatPriorityProjHtml(s.current_priority, s.projected_priority, s.priority_delta)) : ''));

      var cacheHeadHtml = '';
      if (b.scoring_cache_hit_rate_pct != null && isFinite(Number(b.scoring_cache_hit_rate_pct))) {
        var scCacheTh = getCacheThresholds();
        var scCacheCls = getCacheRateColorClassRaw(b.scoring_cache_hit_rate_pct, scCacheTh.min_input_tokens, scCacheTh);
        cacheHeadHtml =
          '<span class="s2p-aq-section-hint" title="15m/1h/6h 实时动态评分窗自适应加权可缓存命中率（分母含写缓存 cache_creation），独立于抽屉上方所选查看窗口">评分窗(15m/1h/6h)缓存: <strong class="' + scCacheCls + '">' +
            escapeHtml(Number(b.scoring_cache_hit_rate_pct).toFixed(1) + '%') +
          '</strong></span>';
      }

      var drawerTierMeta = getV2TierMeta(b.assigned_tier || s.assigned_tier);
      var drawerHsMeta = getV2HealthStateMeta(b.health_state || s.health_state);
      var drawerV2BadgesHtml = '';
      if (drawerTierMeta || drawerHsMeta) {
        drawerV2BadgesHtml =
          (drawerTierMeta ? '<span class="s2p-aq-v2-tier-chip ' + drawerTierMeta.cls + '">' + escapeHtml(drawerTierMeta.label) + '</span>' : '') +
          (drawerHsMeta ? '<span class="s2p-aq-v2-hs-chip ' + drawerHsMeta.cls + '">' + escapeHtml(drawerHsMeta.label) + '</span>' : '');
      }

      return '<div class="s2p-aq-section">' +
        '<div class="s2p-aq-section-head">' +
          '<span class="s2p-aq-section-title">动态评分与优先级拆解 ' + drawerV2BadgesHtml + '</span>' +
          '<span class="s2p-aq-section-hint">' + headHintHtml + '</span>' +
        '</div>' +
        '<div class="s2p-aq-breakdown-card">' +
          '<div class="s2p-aq-breakdown-head">' +
            '<span class="s2p-aq-section-hint">测速 LatencyMS: <strong>' + escapeHtml(latText) + '</strong></span>' +
            cacheHeadHtml +
            (s.probe_recommended ? '<span class="s2p-aq-probe-pill"><span class="s2p-aq-probe-dot"></span>建议复检</span>' : '') +
          '</div>' +
          '<div class="s2p-aq-breakdown-bars">' + barsHtml + '</div>' +
          tpsAlertHtml +
          '<div class="s2p-aq-breakdown-foot">' +
            '<span>原始分 ' + escapeHtml(Number(b.raw_score || 0).toFixed(1)) + ' · EMA ' + escapeHtml(Number(b.ema_score || 0).toFixed(1)) + penText + '</span>' +
            '<span>置信度 ' + escapeHtml(confPct) + '</span>' +
          '</div>' +
        '</div>' +
      '</div>';
    }

    function renderDrawerTimeseriesHtml(series) {
      var mode = state.drawerChartMode;
      var modeBtns = [
        { k: 'dual', l: '双轨' },
        { k: 'requests', l: '请求量' },
        { k: 'ttft', l: 'TTFT' },
        { k: 'tps', l: 'TPS' },
        { k: 'cache', l: '缓存率' }
      ].map(function (t) {
        return '<button type="button" class="s2p-aq-seg-btn' + (mode === t.k ? ' s2p-aq-active' : '') + '" data-s2p-chart-mode="' + t.k + '">' + t.l + '</button>';
      }).join('');

      if (!series || series.length === 0) {
        return '<div class="s2p-aq-section">' +
          '<div class="s2p-aq-section-head"><span class="s2p-aq-section-title">窗口内时序趋势</span></div>' +
          '<div class="s2p-aq-empty-box">暂无时序数据</div>' +
        '</div>';
      }

      var svgHtml = buildDualTrackSvg(series, mode);
      var cTh = getCacheThresholds();
      var tTh = getTPSThresholds();
      var legendHtml = '';
      if (mode === 'tps') {
        legendHtml =
          '<span class="s2p-aq-legend-item"><span class="s2p-aq-legend-line" style="background:#0ea5e9"></span>TPS P50</span>' +
          '<span class="s2p-aq-legend-item"><span class="s2p-aq-legend-line" style="border-top:2px dashed #6366f1"></span>加权均值</span>' +
          '<span class="s2p-aq-legend-item"><span class="s2p-aq-legend-line" style="border-top:2px dashed #10b981"></span>正常线 (' + escapeHtml(tTh.good_tps) + ')</span>' +
          '<span class="s2p-aq-legend-item"><span class="s2p-aq-legend-line" style="border-top:2px dashed #ef4444"></span>扣分线 (' + escapeHtml(tTh.warn_tps) + ')</span>';
      } else if (mode === 'cache') {
        legendHtml =
          '<span class="s2p-aq-legend-item"><span class="s2p-aq-legend-line" style="background:#ec4899"></span>缓存命中率</span>' +
          '<span class="s2p-aq-legend-item"><span class="s2p-aq-legend-line" style="border-top:2px dashed #10b981"></span>优秀线 (' + escapeHtml(cTh.good_pct) + '%)</span>' +
          '<span class="s2p-aq-legend-item"><span class="s2p-aq-legend-line" style="border-top:2px dashed #ef4444"></span>告警线 (' + escapeHtml(cTh.warn_pct) + '%)</span>' +
          '<span class="s2p-aq-legend-item"><span class="s2p-aq-legend-swatch" style="background:rgba(236,72,153,0.22)"></span>输入 Token 量</span>';
      } else {
        legendHtml =
          (mode !== 'ttft'
            ? '<span class="s2p-aq-legend-item"><span class="s2p-aq-legend-swatch" style="background:#10b981"></span>成功</span>' +
              '<span class="s2p-aq-legend-item"><span class="s2p-aq-legend-swatch" style="background:#f59e0b"></span>切流恢复</span>' +
              '<span class="s2p-aq-legend-item"><span class="s2p-aq-legend-swatch" style="background:#ef4444"></span>客户端错误</span>'
            : '') +
          (mode !== 'requests'
            ? '<span class="s2p-aq-legend-item"><span class="s2p-aq-legend-line" style="background:#14b8a6"></span>TTFT P95</span>' +
              '<span class="s2p-aq-legend-item"><span class="s2p-aq-legend-line" style="border-top:2px dashed #64748b"></span>TTFT P50</span>'
            : '');
      }

      return '<div class="s2p-aq-section">' +
        '<div class="s2p-aq-section-head">' +
          '<span class="s2p-aq-section-title">窗口内时序趋势</span>' +
          '<div class="s2p-aq-seg">' + modeBtns + '</div>' +
        '</div>' +
        '<div class="s2p-aq-chart-box" data-s2p-chart-box="1">' +
          '<div class="s2p-aq-chart-legend">' + legendHtml + '</div>' +
          svgHtml +
          '<div class="s2p-aq-chart-hover-tip" data-s2p-chart-tip="1" style="display:none"></div>' +
        '</div>' +
      '</div>';
    }

    function buildDualTrackSvg(series, mode) {
      var W = 500;
      var padL = 38;
      var padR = 10;
      var plotW = W - padL - padR;
      var n = series.length;
      var step = plotW / Math.max(1, n);
      var barW = Math.max(4, Math.min(20, step * 0.62));
      var includeDate = state.window === '7d';

      if (mode === 'tps') {
        var tTop = 10;
        var tH = 138;
        var tAxisY = tTop + tH + 16;
        var tTotalH = tAxisY + 8;
        var tTh = getTPSThresholds();
        var maxTps = Math.max(tTh.good_tps * 1.4, 50);
        var maxOutTok = 0;
        for (var ti = 0; ti < n; ti++) {
          var tp50 = series[ti].tps_p50;
          var tavg = series[ti].tps_avg;
          if (tp50 != null && isFinite(Number(tp50)) && Number(tp50) > maxTps) maxTps = Number(tp50);
          if (tavg != null && isFinite(Number(tavg)) && Number(tavg) > maxTps) maxTps = Number(tavg);
          var ot = Number(series[ti].output_tokens) || 0;
          if (ot > maxOutTok) maxOutTok = ot;
        }
        maxTps = Math.ceil(maxTps / 10) * 10;
        var tParts = [];
        tParts.push('<svg class="s2p-aq-svg" viewBox="0 0 ' + W + ' ' + tTotalH + '" preserveAspectRatio="xMidYMid meet">');
        var tMidY = tTop + tH * 0.5;
        tParts.push('<line x1="' + padL + '" y1="' + tTop + '" x2="' + (W - padR) + '" y2="' + tTop + '" stroke="var(--s2p-chart-grid)" stroke-width="1"/>');
        tParts.push('<line x1="' + padL + '" y1="' + tMidY.toFixed(1) + '" x2="' + (W - padR) + '" y2="' + tMidY.toFixed(1) + '" stroke="var(--s2p-chart-grid)" stroke-width="1" stroke-dasharray="2,3"/>');
        tParts.push('<line x1="' + padL + '" y1="' + (tTop + tH) + '" x2="' + (W - padR) + '" y2="' + (tTop + tH) + '" stroke="var(--s2p-chart-grid)" stroke-width="1"/>');
        tParts.push('<text x="' + (padL - 5) + '" y="' + (tTop + 8) + '" text-anchor="end" fill="var(--s2p-text-muted)" font-size="9.5">' + maxTps + '</text>');
        tParts.push('<text x="' + (padL - 5) + '" y="' + (tMidY + 3).toFixed(1) + '" text-anchor="end" fill="var(--s2p-text-muted)" font-size="9.5">' + Math.round(maxTps / 2) + '</text>');
        tParts.push('<text x="' + (padL - 5) + '" y="' + (tTop + tH) + '" text-anchor="end" fill="var(--s2p-text-muted)" font-size="9.5">0</text>');

        if (maxOutTok > 0) {
          var tVolH = tH * 0.28;
          for (var tvb = 0; tvb < n; tvb++) {
            var otok = Number(series[tvb].output_tokens) || 0;
            if (otok > 0) {
              var tvh = Math.max(2, (otok / maxOutTok) * tVolH);
              var tvx = padL + tvb * step + (step - barW) / 2;
              var tvy = tTop + tH - tvh;
              tParts.push('<rect x="' + tvx.toFixed(1) + '" y="' + tvy.toFixed(1) + '" width="' + barW.toFixed(1) + '" height="' + tvh.toFixed(1) + '" rx="1.5" fill="#0ea5e9" opacity="0.16"/>');
            }
          }
        }

        var tGoodY = tTop + tH - (Math.min(maxTps, tTh.good_tps) / maxTps) * tH;
        tParts.push('<line x1="' + padL + '" y1="' + tGoodY.toFixed(1) + '" x2="' + (W - padR) + '" y2="' + tGoodY.toFixed(1) + '" stroke="#10b981" stroke-width="1" stroke-dasharray="3,3" opacity="0.72"/>');
        var tWarnY = tTop + tH - (Math.min(maxTps, tTh.warn_tps) / maxTps) * tH;
        tParts.push('<line x1="' + padL + '" y1="' + tWarnY.toFixed(1) + '" x2="' + (W - padR) + '" y2="' + tWarnY.toFixed(1) + '" stroke="#ef4444" stroke-width="1" stroke-dasharray="3,3" opacity="0.78"/>');

        var tAvgPath = buildLinePath(series, 'tps_avg', padL, step, tTop, tH, maxTps);
        if (tAvgPath) {
          tParts.push('<path d="' + tAvgPath + '" fill="none" stroke="#6366f1" stroke-width="1.5" stroke-dasharray="3,2" stroke-linejoin="round"/>');
        }
        var tP50Path = buildLinePath(series, 'tps_p50', padL, step, tTop, tH, maxTps);
        if (tP50Path) {
          tParts.push('<path d="' + tP50Path + '" fill="none" stroke="#0ea5e9" stroke-width="2" stroke-linejoin="round" stroke-linecap="round"/>');
        }

        for (var td = 0; td < n; td++) {
          var vDot = series[td].tps_p50 != null ? series[td].tps_p50 : series[td].tps_avg;
          if (vDot !== null && vDot !== undefined && isFinite(Number(vDot))) {
            var vClamped = Math.max(0, Math.min(maxTps, Number(vDot)));
            var tpx = padL + td * step + step / 2;
            var tpy = tTop + tH - (vClamped / maxTps) * tH;
            var tDotFill = getTPSVisualTier(vClamped, Math.max(tTh.min_samples, 1), tTh).hex;
            tParts.push('<circle cx="' + tpx.toFixed(1) + '" cy="' + tpy.toFixed(1) + '" r="2.8" fill="' + tDotFill + '"/>');
          }
        }

        var tLabelIdx = [0, Math.floor((n - 1) / 3), Math.floor(((n - 1) * 2) / 3), n - 1];
        var tUsed = Object.create(null);
        for (var tl = 0; tl < tLabelIdx.length; tl++) {
          var tidx = tLabelIdx[tl];
          if (tidx < 0 || tidx >= n || tUsed[tidx]) continue;
          tUsed[tidx] = true;
          var tlx = padL + tidx * step + step / 2;
          var tanch = tidx === 0 ? 'start' : (tidx === n - 1 ? 'end' : 'middle');
          tParts.push('<text x="' + tlx.toFixed(1) + '" y="' + tAxisY + '" text-anchor="' + tanch + '" fill="var(--s2p-text-muted)" font-size="9.5">' +
            escapeHtml(formatClockTime(series[tidx].bucket, false, includeDate)) + '</text>');
        }
        for (var thIdx = 0; thIdx < n; thIdx++) {
          var thx = padL + thIdx * step;
          tParts.push('<rect x="' + thx.toFixed(1) + '" y="0" width="' + step.toFixed(1) + '" height="' + (tAxisY - 8) + '" fill="transparent" data-s2p-bucket-idx="' + thIdx + '"/>');
        }
        tParts.push('</svg>');
        return tParts.join('');
      }

      if (mode === 'cache') {
        var cTop = 10;
        var cH = 138;
        var cAxisY = cTop + cH + 16;
        var cTotalH = cAxisY + 8;
        var cTh = getCacheThresholds();
        var cParts = [];
        cParts.push('<svg class="s2p-aq-svg" viewBox="0 0 ' + W + ' ' + cTotalH + '" preserveAspectRatio="xMidYMid meet">');

        // Gridlines at 100%, 50%, 0%
        var midY = cTop + cH * 0.5;
        cParts.push('<line x1="' + padL + '" y1="' + cTop + '" x2="' + (W - padR) + '" y2="' + cTop + '" stroke="var(--s2p-chart-grid)" stroke-width="1"/>');
        cParts.push('<line x1="' + padL + '" y1="' + midY.toFixed(1) + '" x2="' + (W - padR) + '" y2="' + midY.toFixed(1) + '" stroke="var(--s2p-chart-grid)" stroke-width="1" stroke-dasharray="2,3"/>');
        cParts.push('<line x1="' + padL + '" y1="' + (cTop + cH) + '" x2="' + (W - padR) + '" y2="' + (cTop + cH) + '" stroke="var(--s2p-chart-grid)" stroke-width="1"/>');
        cParts.push('<text x="' + (padL - 5) + '" y="' + (cTop + 8) + '" text-anchor="end" fill="var(--s2p-text-muted)" font-size="9.5">100%</text>');
        cParts.push('<text x="' + (padL - 5) + '" y="' + (midY + 3).toFixed(1) + '" text-anchor="end" fill="var(--s2p-text-muted)" font-size="9.5">50%</text>');
        cParts.push('<text x="' + (padL - 5) + '" y="' + (cTop + cH) + '" text-anchor="end" fill="var(--s2p-text-muted)" font-size="9.5">0%</text>');

        // Subtle bottom token-volume bars
        var maxTok = 0;
        for (var mt = 0; mt < n; mt++) {
          var bt = Number(series[mt].cache_total_input_tokens) || 0;
          if (bt > maxTok) maxTok = bt;
        }
        if (maxTok > 0) {
          var volMaxH = cH * 0.32;
          for (var vb = 0; vb < n; vb++) {
            var tok = Number(series[vb].cache_total_input_tokens) || 0;
            if (tok > 0) {
              var vh = Math.max(2, (tok / maxTok) * volMaxH);
              var vx = padL + vb * step + (step - barW) / 2;
              var vy = cTop + cH - vh;
              cParts.push('<rect x="' + vx.toFixed(1) + '" y="' + vy.toFixed(1) + '" width="' + barW.toFixed(1) + '" height="' + vh.toFixed(1) + '" rx="1.5" fill="#ec4899" opacity="0.16"/>');
            }
          }
        }

        // Good & Warn dashed reference lines
        var cGoodY = cTop + cH - (Math.max(0, Math.min(100, cTh.good_pct)) / 100) * cH;
        cParts.push('<line x1="' + padL + '" y1="' + cGoodY.toFixed(1) + '" x2="' + (W - padR) + '" y2="' + cGoodY.toFixed(1) + '" stroke="#10b981" stroke-width="1" stroke-dasharray="3,3" opacity="0.72"/>');
        var cWarnY = cTop + cH - (Math.max(0, Math.min(100, cTh.warn_pct)) / 100) * cH;
        cParts.push('<line x1="' + padL + '" y1="' + cWarnY.toFixed(1) + '" x2="' + (W - padR) + '" y2="' + cWarnY.toFixed(1) + '" stroke="#ef4444" stroke-width="1" stroke-dasharray="3,3" opacity="0.72"/>');

        // Rose-pink cache hit rate line
        var cachePath = buildLinePath(series, 'cache_hit_rate_pct', padL, step, cTop, cH, 100);
        if (cachePath) {
          cParts.push('<path d="' + cachePath + '" fill="none" stroke="#ec4899" stroke-width="2" stroke-linejoin="round" stroke-linecap="round"/>');
        }

        // Colored points
        for (var cd = 0; cd < n; cd++) {
          var crVal = series[cd].cache_hit_rate_pct;
          if (crVal !== null && crVal !== undefined && isFinite(Number(crVal))) {
            var rClamped = Math.max(0, Math.min(100, Number(crVal)));
            var cpx = padL + cd * step + step / 2;
            var cpy = cTop + cH - (rClamped / 100) * cH;
            var cDotFill = getCacheVisualTier(rClamped, Math.max(cTh.min_input_tokens, 1), cTh).hex;
            cParts.push('<circle cx="' + cpx.toFixed(1) + '" cy="' + cpy.toFixed(1) + '" r="2.8" fill="' + cDotFill + '"/>');
          }
        }

        // X-axis tick labels
        var cLabelIdx = [0, Math.floor((n - 1) / 3), Math.floor(((n - 1) * 2) / 3), n - 1];
        var cUsed = Object.create(null);
        for (var cl = 0; cl < cLabelIdx.length; cl++) {
          var cidx = cLabelIdx[cl];
          if (cidx < 0 || cidx >= n || cUsed[cidx]) continue;
          cUsed[cidx] = true;
          var clx = padL + cidx * step + step / 2;
          var canch = cidx === 0 ? 'start' : (cidx === n - 1 ? 'end' : 'middle');
          cParts.push('<text x="' + clx.toFixed(1) + '" y="' + cAxisY + '" text-anchor="' + canch + '" fill="var(--s2p-text-muted)" font-size="9.5">' +
            escapeHtml(formatClockTime(series[cidx].bucket, false, includeDate)) + '</text>');
        }

        // Hover hit targets
        for (var ch = 0; ch < n; ch++) {
          var chx = padL + ch * step;
          cParts.push('<rect x="' + chx.toFixed(1) + '" y="0" width="' + step.toFixed(1) + '" height="' + (cAxisY - 8) + '" fill="transparent" data-s2p-bucket-idx="' + ch + '"/>');
        }

        cParts.push('</svg>');
        return cParts.join('');
      }

      var showReq = mode !== 'ttft';
      var showTtft = mode !== 'requests';

      var reqTop = 8;
      var reqH = showTtft ? 74 : 132;
      var ttftTop = showReq ? (reqTop + reqH + 24) : 10;
      var ttftH = showReq ? 82 : 138;
      var axisY = (showTtft ? (ttftTop + ttftH) : (reqTop + reqH)) + 16;
      var totalH = axisY + 8;

      var parts = [];
      parts.push('<svg class="s2p-aq-svg" viewBox="0 0 ' + W + ' ' + totalH + '" preserveAspectRatio="xMidYMid meet">');

      // ---- Upper Track: Stacked Request / Error Bars ----
      if (showReq) {
        var maxReq = 1;
        for (var i = 0; i < n; i++) {
          var tot = (series[i].success_count || 0) + (series[i].error_count || 0);
          if (tot > maxReq) maxReq = tot;
        }
        // Gridlines
        parts.push('<line x1="' + padL + '" y1="' + reqTop + '" x2="' + (W - padR) + '" y2="' + reqTop + '" stroke="var(--s2p-chart-grid)" stroke-width="1"/>');
        parts.push('<line x1="' + padL + '" y1="' + (reqTop + reqH) + '" x2="' + (W - padR) + '" y2="' + (reqTop + reqH) + '" stroke="var(--s2p-chart-grid)" stroke-width="1"/>');
        parts.push('<text x="' + (padL - 5) + '" y="' + (reqTop + 8) + '" text-anchor="end" fill="var(--s2p-text-muted)" font-size="9.5">' + maxReq + '</text>');
        parts.push('<text x="' + (padL - 5) + '" y="' + (reqTop + reqH) + '" text-anchor="end" fill="var(--s2p-text-muted)" font-size="9.5">0</text>');

        for (var b = 0; b < n; b++) {
          var pt = series[b];
          var succ = pt.success_count || 0;
          var errTot = pt.error_count || 0;
          var rec = Math.min(errTot, pt.recovered_failover_count || 0);
          var cliErr = Math.max(0, errTot - rec);
          var cx = padL + b * step + (step - barW) / 2;
          var curY = reqTop + reqH;

          if (succ > 0) {
            var hSucc = Math.max(1.5, (succ / maxReq) * reqH);
            curY -= hSucc;
            parts.push('<rect x="' + cx.toFixed(1) + '" y="' + curY.toFixed(1) + '" width="' + barW.toFixed(1) + '" height="' + hSucc.toFixed(1) + '" rx="1.5" fill="#10b981" opacity="0.82"/>');
          }
          if (rec > 0) {
            var hRec = Math.max(2, (rec / maxReq) * reqH);
            curY -= hRec;
            parts.push('<rect x="' + cx.toFixed(1) + '" y="' + curY.toFixed(1) + '" width="' + barW.toFixed(1) + '" height="' + hRec.toFixed(1) + '" rx="1" fill="#f59e0b"/>');
          }
          if (cliErr > 0) {
            var hCli = Math.max(2, (cliErr / maxReq) * reqH);
            curY -= hCli;
            parts.push('<rect x="' + cx.toFixed(1) + '" y="' + curY.toFixed(1) + '" width="' + barW.toFixed(1) + '" height="' + hCli.toFixed(1) + '" rx="1" fill="#ef4444"/>');
          }
        }
      }

      // ---- Lower Track: TTFT P95 & P50 Lines + Threshold Guides ----
      if (showTtft) {
        var maxMs = state.thresholds.ttft_p95_good_ms || 8000;
        for (var t = 0; t < n; t++) {
          if (series[t].ttft_p95_ms != null && series[t].ttft_p95_ms > maxMs) maxMs = series[t].ttft_p95_ms;
          if (series[t].ttft_p50_ms != null && series[t].ttft_p50_ms > maxMs) maxMs = series[t].ttft_p50_ms;
        }
        maxMs = Math.ceil(maxMs * 1.15);

        parts.push('<line x1="' + padL + '" y1="' + ttftTop + '" x2="' + (W - padR) + '" y2="' + ttftTop + '" stroke="var(--s2p-chart-grid)" stroke-width="1"/>');
        parts.push('<line x1="' + padL + '" y1="' + (ttftTop + ttftH) + '" x2="' + (W - padR) + '" y2="' + (ttftTop + ttftH) + '" stroke="var(--s2p-chart-grid)" stroke-width="1"/>');
        parts.push('<text x="' + (padL - 5) + '" y="' + (ttftTop + 8) + '" text-anchor="end" fill="var(--s2p-text-muted)" font-size="9.5">' + escapeHtml(formatLatency(maxMs)) + '</text>');
        parts.push('<text x="' + (padL - 5) + '" y="' + (ttftTop + ttftH) + '" text-anchor="end" fill="var(--s2p-text-muted)" font-size="9.5">0</text>');

        // Threshold reference lines
        var goodY = ttftTop + ttftH - (state.thresholds.ttft_p95_good_ms / maxMs) * ttftH;
        if (goodY >= ttftTop && goodY <= ttftTop + ttftH) {
          parts.push('<line x1="' + padL + '" y1="' + goodY.toFixed(1) + '" x2="' + (W - padR) + '" y2="' + goodY.toFixed(1) + '" stroke="#f59e0b" stroke-width="1" stroke-dasharray="3,3" opacity="0.65"/>');
        }
        var warnY = ttftTop + ttftH - (state.thresholds.ttft_p95_warn_ms / maxMs) * ttftH;
        if (warnY >= ttftTop && warnY <= ttftTop + ttftH) {
          parts.push('<line x1="' + padL + '" y1="' + warnY.toFixed(1) + '" x2="' + (W - padR) + '" y2="' + warnY.toFixed(1) + '" stroke="#ef4444" stroke-width="1" stroke-dasharray="3,3" opacity="0.65"/>');
        }

        // Build discontinuous SVG paths cleanly (break on null buckets!)
        var p50Path = buildLinePath(series, 'ttft_p50_ms', padL, step, ttftTop, ttftH, maxMs);
        var p95Path = buildLinePath(series, 'ttft_p95_ms', padL, step, ttftTop, ttftH, maxMs);
        if (p50Path) {
          parts.push('<path d="' + p50Path + '" fill="none" stroke="#64748b" stroke-width="1.5" stroke-dasharray="4,3"/>');
        }
        if (p95Path) {
          parts.push('<path d="' + p95Path + '" fill="none" stroke="#14b8a6" stroke-width="2" stroke-linejoin="round" stroke-linecap="round"/>');
        }
        // Dots for P95 points
        for (var d = 0; d < n; d++) {
          var v95 = series[d].ttft_p95_ms;
          if (v95 !== null && v95 !== undefined) {
            var px = padL + d * step + step / 2;
            var py = ttftTop + ttftH - (v95 / maxMs) * ttftH;
            var dotFill = v95 >= state.thresholds.ttft_p95_warn_ms
              ? '#ef4444'
              : (v95 >= state.thresholds.ttft_p95_good_ms ? '#f59e0b' : '#14b8a6');
            parts.push('<circle cx="' + px.toFixed(1) + '" cy="' + py.toFixed(1) + '" r="2.6" fill="' + dotFill + '"/>');
          }
        }
      }

      // X-axis tick labels (max 5 evenly spaced)
      var labelIndices = [0, Math.floor((n - 1) / 3), Math.floor(((n - 1) * 2) / 3), n - 1];
      var usedIdx = Object.create(null);
      for (var l = 0; l < labelIndices.length; l++) {
        var idx = labelIndices[l];
        if (idx < 0 || idx >= n || usedIdx[idx]) continue;
        usedIdx[idx] = true;
        var lx = padL + idx * step + step / 2;
        var anchor = idx === 0 ? 'start' : (idx === n - 1 ? 'end' : 'middle');
        parts.push('<text x="' + lx.toFixed(1) + '" y="' + axisY + '" text-anchor="' + anchor + '" fill="var(--s2p-text-muted)" font-size="9.5">' +
          escapeHtml(formatClockTime(series[idx].bucket, false, includeDate)) + '</text>');
      }

      // Interactive hover hit targets
      for (var h = 0; h < n; h++) {
        var hx = padL + h * step;
        parts.push('<rect x="' + hx.toFixed(1) + '" y="0" width="' + step.toFixed(1) + '" height="' + (axisY - 8) + '" fill="transparent" data-s2p-bucket-idx="' + h + '"/>');
      }

      parts.push('</svg>');
      return parts.join('');
    }

    function buildLinePath(series, field, padL, step, topY, height, maxVal) {
      var d = [];
      var inSeg = false;
      for (var i = 0; i < series.length; i++) {
        var val = series[i][field];
        if (val === null || val === undefined) {
          inSeg = false;
          continue;
        }
        var x = padL + i * step + step / 2;
        var y = topY + height - (val / maxVal) * height;
        d.push((inSeg ? 'L' : 'M') + x.toFixed(1) + ' ' + y.toFixed(1));
        inSeg = true;
      }
      return d.join(' ');
    }

    function onDrawerChartHover(e) {
      var target = e.target;
      var tip = state.drawerEl && state.drawerEl.querySelector('[data-s2p-chart-tip="1"]');
      if (!target || typeof target.getAttribute !== 'function') {
        if (tip) tip.style.display = 'none';
        return;
      }
      var idxStr = target.getAttribute('data-s2p-bucket-idx');
      if (idxStr === null) {
        if (tip) tip.style.display = 'none';
        return;
      }
      var idx = parseInt(idxStr, 10);
      var series = state.drawerData && state.drawerData.timeseries;
      if (!series || !series[idx] || !tip) return;
      var pt = series[idx];
      var includeDate = state.window === '7d';
      var ptTot = Number(pt.cache_total_input_tokens) || 0;
      var ptCacheStr = (ptTot > 0 && pt.cache_hit_rate_pct != null && isFinite(Number(pt.cache_hit_rate_pct)))
        ? (Number(pt.cache_hit_rate_pct).toFixed(1) + '% (读 ' + formatCompactTokens(pt.cache_read_tokens) + ' / 总 ' + formatCompactTokens(ptTot) + ')')
        : '—';
      var ptTpsStr = ((Number(pt.tps_sample_count) || 0) > 0 && (pt.tps_p50 != null || pt.tps_avg != null))
        ? ('P50 ' + formatTPS(pt.tps_p50, false) + ' / 均值 ' + formatTPS(pt.tps_avg, false) + ' t/s (' + pt.tps_sample_count + '样本)')
        : '—';
      tip.innerHTML =
        '<div style="font-weight:600;margin-bottom:3px">' + escapeHtml(formatClockTime(pt.bucket, false, includeDate)) + '</div>' +
        '<div>成功: <strong>' + (pt.success_count || 0) + '</strong> · 错误: <strong>' + (pt.error_count || 0) + '</strong>' +
          ((pt.recovered_failover_count || 0) > 0 ? (' (切流 ' + pt.recovered_failover_count + ')') : '') + '</div>' +
        '<div>错误率: <strong>' + escapeHtml(formatRate(pt.error_rate_pct, true)) + '</strong></div>' +
        '<div>TTFT P50/P95: <strong>' + escapeHtml(formatLatency(pt.ttft_p50_ms) + ' / ' + formatLatency(pt.ttft_p95_ms)) + '</strong></div>' +
        '<div>输出 TPS: <strong>' + escapeHtml(ptTpsStr) + '</strong></div>' +
        '<div>缓存率: <strong>' + escapeHtml(ptCacheStr) + '</strong></div>';
      tip.style.display = 'block';
    }

    function onDrawerChartLeave() {
      var tip = state.drawerEl && state.drawerEl.querySelector('[data-s2p-chart-tip="1"]');
      if (tip) tip.style.display = 'none';
    }

    function renderDrawerErrorBreakdownHtml(summary, breakdown, opsEnabled) {
      if (!opsEnabled) {
        return '<div class="s2p-aq-section">' +
          '<div class="s2p-aq-section-head"><span class="s2p-aq-section-title">错误状态码分布</span></div>' +
          '<div class="s2p-aq-empty-box">Sub2API Ops 监控未开启，暂无错误分类记录</div>' +
        '</div>';
      }

      var totalErr = (summary && summary.error_count) || 0;
      var exemptCnt = (summary && Number(summary.exempt_error_count)) || 0;
      if (totalErr === 0 && exemptCnt === 0 && (!breakdown || breakdown.length === 0)) {
        return '<div class="s2p-aq-section">' +
          '<div class="s2p-aq-section-head"><span class="s2p-aq-section-title">错误状态码分布</span></div>' +
          '<div class="s2p-aq-empty-box s2p-aq-empty-ok">✓ 当前时间窗口内无错误记录</div>' +
        '</div>';
      }

      var barSegs = [];
      var legendItems = [];
      var sumForBar = Math.max(1, totalErr);
      for (var i = 0; i < MECE_BUCKETS.length; i++) {
        var b = MECE_BUCKETS[i];
        var cnt = summary ? (summary[b.field] || 0) : 0;
        if (cnt > 0) {
          var pct = (cnt * 100 / sumForBar);
          barSegs.push('<div class="s2p-aq-mece-seg" style="width:' + pct.toFixed(2) + '%;background-color:' + b.color + '" title="' + escapeHtml(b.label + ': ' + cnt) + '"></div>');
          legendItems.push(
            '<span class="s2p-aq-legend-item">' +
              '<span class="s2p-aq-legend-swatch" style="background:' + b.color + '"></span>' +
              '<span>' + escapeHtml(b.label) + ': <strong>' + cnt + '</strong> (' + pct.toFixed(0) + '%)</span>' +
            '</span>'
          );
        }
      }

      var tableHtml = '';
      if (breakdown && breakdown.length > 0) {
        tableHtml =
          '<table class="s2p-aq-mini-table">' +
            '<thead><tr><th>状态码</th><th>类别</th><th>错误类型</th><th class="s2p-aq-num">次数</th><th class="s2p-aq-num">切流恢复</th></tr></thead>' +
            '<tbody>' +
              breakdown.map(function (row) {
                var bm = getCategoryBadgeMeta(row.category);
                var isExempt = !!row.exempt;
                var exemptBadge = isExempt
                  ? ' <span class="s2p-aq-exempt-badge" title="' + escapeHtml(formatExemptReason(row.exempt_reason)) + '">不扣分</span>'
                  : '';
                return '<tr' + (isExempt ? ' class="s2p-aq-row-exempt"' : '') + '>' +
                  '<td><strong>' + escapeHtml(row.status_code != null ? String(row.status_code) : '—') + '</strong></td>' +
                  '<td><span class="s2p-aq-chip ' + bm.chipClass + '">' + escapeHtml(bm.label) + '</span>' + exemptBadge + '</td>' +
                  '<td><span class="s2p-aq-model-name" title="' + escapeHtml(row.error_type || '') + '">' + escapeHtml(row.error_type || '—') + '</span></td>' +
                  '<td class="s2p-aq-num"><strong>' + (row.count || 0) + '</strong></td>' +
                  '<td class="s2p-aq-num">' + (row.recovered_count || 0) + '</td>' +
                '</tr>';
              }).join('') +
            '</tbody>' +
          '</table>';
      }

      var headHintText = '总计 ' + totalErr + ' 次' + (exemptCnt > 0 ? (' · 已豁免 ' + exemptCnt + ' 条非上游错误，不扣分') : '');
      var onlyExemptNoteHtml = (totalErr === 0 && exemptCnt > 0)
        ? '<div class="s2p-aq-empty-box s2p-aq-empty-ok">✓ 窗口内无扣分上游错误（已豁免 ' + escapeHtml(exemptCnt) + ' 条非上游错误，不扣分）</div>'
        : '';

      return '<div class="s2p-aq-section">' +
        '<div class="s2p-aq-section-head">' +
          '<span class="s2p-aq-section-title">错误状态码分布</span>' +
          '<span class="s2p-aq-section-hint">' + escapeHtml(headHintText) + '</span>' +
        '</div>' +
        onlyExemptNoteHtml +
        (barSegs.length ? '<div class="s2p-aq-mece-bar">' + barSegs.join('') + '</div>' : '') +
        (legendItems.length ? '<div class="s2p-aq-mece-legend">' + legendItems.join('') + '</div>' : '') +
        tableHtml +
      '</div>';
    }

    function renderDrawerModelBreakdownHtml(models) {
      if (!models || models.length === 0) {
        return '<div class="s2p-aq-section">' +
          '<div class="s2p-aq-section-head"><span class="s2p-aq-section-title">按模型质量下钻 (Top 10)</span></div>' +
          '<div class="s2p-aq-empty-box">窗口内暂无模型请求数据</div>' +
        '</div>';
      }

      var mTh = getCacheThresholds();
      var mTpsTh = getTPSThresholds();
      return '<div class="s2p-aq-section">' +
        '<div class="s2p-aq-section-head">' +
          '<span class="s2p-aq-section-title">按模型质量下钻 (Top 10)</span>' +
          '<span class="s2p-aq-section-hint">按请求量降序</span>' +
        '</div>' +
        '<table class="s2p-aq-mini-table s2p-aq-model-table">' +
          '<thead><tr><th>模型</th><th class="s2p-aq-num">请求</th><th class="s2p-aq-num">错误率</th><th class="s2p-aq-num">P50</th><th class="s2p-aq-num">P95</th><th class="s2p-aq-num">TPS</th><th class="s2p-aq-num">缓存率</th></tr></thead>' +
          '<tbody>' +
            models.map(function (m) {
              var mTot = Number(m.cache_total_input_tokens) || 0;
              var mRead = Number(m.cache_read_tokens) || 0;
              var mCreate = Number(m.cache_creation_tokens) || 0;
              var mUncached = Number(m.input_tokens) || Math.max(0, mTot - mRead - mCreate);
              var hasMCache = mTot > 0 && m.cache_hit_rate_pct != null && isFinite(Number(m.cache_hit_rate_pct));
              var mCacheCls = getCacheRateColorClassRaw(m.cache_hit_rate_pct, mTot, mTh);
              var mCacheStr = hasMCache ? (Number(m.cache_hit_rate_pct).toFixed(1) + '%') : '—';
              var mCacheTip = hasMCache
                ? ('读 ' + formatCompactTokens(mRead) + ' / 写 ' + formatCompactTokens(mCreate) + ' / 未命中 ' + formatCompactTokens(mUncached) + ' (总 ' + formatCompactTokens(mTot) + ')')
                : '无缓存数据';
              var mTpsN = Number(m.tps_sample_count) || 0;
              var mHasTps = mTpsN > 0 && m.tps_effective != null && isFinite(Number(m.tps_effective));
              var mTpsTier = getTPSVisualTier(m.tps_effective, mTpsN, mTpsTh);
              var mTpsStr = mHasTps ? Number(m.tps_effective).toFixed(1) : '—';
              var mTpsTip = mHasTps
                ? ('有效 ' + formatTPS(m.tps_effective) + ' · P50 ' + formatTPS(m.tps_p50, false) + ' · 均值 ' + formatTPS(m.tps_avg, false) + ' · ' + mTpsN + '样本 · 输出 ' + formatCompactTokens(m.output_tokens || 0))
                : '无有效文本输出样本';
              return '<tr>' +
                '<td><span class="s2p-aq-model-name" title="' + escapeHtml(m.model || '') + '">' + escapeHtml(m.model || 'unknown') + '</span></td>' +
                '<td class="s2p-aq-num">' + (m.total_requests || 0) + '</td>' +
                '<td class="s2p-aq-num ' + getErrorRateColorClass(m) + '">' + escapeHtml(formatRate(m.error_rate_pct, false)) + '</td>' +
                '<td class="s2p-aq-num">' + escapeHtml(formatLatency(m.ttft_p50_ms)) + '</td>' +
                '<td class="s2p-aq-num ' + getTtftColorClass(m) + '">' + escapeHtml(formatLatency(m.ttft_p95_ms)) + '</td>' +
                '<td class="s2p-aq-num ' + mTpsTier.valCls + '" title="' + escapeHtml(mTpsTip) + '">' + escapeHtml(mTpsStr) + '</td>' +
                '<td class="s2p-aq-num ' + mCacheCls + '" title="' + escapeHtml(mCacheTip) + '">' + escapeHtml(mCacheStr) + '</td>' +
              '</tr>';
            }).join('') +
          '</tbody>' +
        '</table>' +
      '</div>';
    }

    function renderDrawerRecentErrorsHtml(errors, genAt) {
      if (!errors || errors.length === 0) {
        return '<div class="s2p-aq-section">' +
          '<div class="s2p-aq-section-head"><span class="s2p-aq-section-title">最近错误明细 (最多 20 条)</span></div>' +
          '<div class="s2p-aq-empty-box">当前窗口内暂无错误日志</div>' +
        '</div>';
      }

      var cards = errors.map(function (err) {
        var bm = getCategoryBadgeMeta(err.error_category);
        var isExempt = !!err.exempt;
        var exemptBadge = isExempt
          ? '<span class="s2p-aq-exempt-badge" title="' + escapeHtml(formatExemptReason(err.exempt_reason)) + '">不扣分</span>'
          : '';
        var recBadge = err.recovered_by_failover
          ? '<span class="s2p-aq-rt-tag s2p-aq-rt-warn">Failover 已恢复</span>'
          : '<span class="s2p-aq-rt-tag s2p-aq-rt-error">客户端可见</span>';
        var timeAbs = formatClockTime(err.occurred_at, true, state.window === '7d');
        var timeRel = formatAgeFromIso(err.occurred_at, genAt);
        var reqBtn = err.request_id
          ? '<button type="button" class="s2p-aq-copy-btn" data-s2p-copy-req="' + escapeHtml(err.request_id) + '" title="点击复制 Request ID">' +
              escapeHtml(err.request_id.length > 16 ? (err.request_id.slice(0, 14) + '…') : err.request_id) +
            '</button>'
          : '';

        return '<div class="s2p-aq-err-card' + (isExempt ? ' s2p-aq-err-card-exempt' : '') + '">' +
          '<div class="s2p-aq-err-card-top">' +
            '<div class="s2p-aq-err-card-left">' +
              '<span>' + escapeHtml(timeAbs + ' (' + timeRel + ')') + '</span>' +
              '<span class="s2p-aq-chip ' + bm.chipClass + '">' + escapeHtml((err.status_code ? err.status_code + ' ' : '') + bm.label) + '</span>' +
              exemptBadge +
              recBadge +
              (err.model ? '<span class="s2p-aq-drawer-meta-tag">' + escapeHtml(err.model) + '</span>' : '') +
            '</div>' +
            reqBtn +
          '</div>' +
          '<div class="s2p-aq-err-msg" data-s2p-expand-msg="1" title="点击展开/收起">' +
            escapeHtml(err.message || err.error_type || '无详细错误信息') +
          '</div>' +
        '</div>';
      }).join('');

      return '<div class="s2p-aq-section">' +
        '<div class="s2p-aq-section-head">' +
          '<span class="s2p-aq-section-title">最近错误明细 (' + errors.length + ')</span>' +
          '<span class="s2p-aq-section-hint">点击摘要可展开全文</span>' +
        '</div>' +
        '<div class="s2p-aq-err-list">' + cards + '</div>' +
      '</div>';
    }

    function onDrawerClick(e) {
      var target = e.target;
      var action = target.closest('[data-s2p-itv-action]');
      if (action) return openIntervention(drawerAccount(), action.getAttribute('data-s2p-itv-action'), action);
      var pin = target.closest('[data-s2p-grp-pin-id]');
      if (pin) return toggleAccountPin(state.drawerAccountId, !drawerAccount().pinned, drawerAccount().name);
      if (target.closest('[data-s2p-itv-retry-audit]')) return loadDrawerAudit();
      if (target.closest('[data-s2p-itv-toggle-drawer-audit]')) {
        state.drawerAudit.collapsed = !state.drawerAudit.collapsed;
        return renderDrawerAuditSlot();
      }
      if (target.closest('[data-s2p-itv-open-audit]')) {
        var account = drawerAccount();
        closeDiagnosticDrawer();
        return openSchedPanel('audit', { auditAccountId: Number(account.account_id), auditAccountName: account.name });
      }
      if (target === state.drawerEl || target.closest('[data-s2p-drawer-close]')) {
        closeDiagnosticDrawer();
        return;
      }
      var winBtn = target.closest('[data-s2p-drawer-win]');
      if (winBtn) {
        var w = winBtn.getAttribute('data-s2p-drawer-win');
        if (w && WINDOWS.indexOf(w) !== -1 && w !== state.window) {
          onWindowChange(w);
        }
        return;
      }
      var modeBtn = target.closest('[data-s2p-chart-mode]');
      if (modeBtn) {
        state.drawerChartMode = modeBtn.getAttribute('data-s2p-chart-mode');
        renderDrawer();
        return;
      }
      if (target.closest('[data-s2p-drawer-retry]')) {
        fetchDrawerDetail(state.drawerAccountId);
        return;
      }
      var copyBtn = target.closest('[data-s2p-copy-req]');
      if (copyBtn) {
        copyToClipboard(copyBtn.getAttribute('data-s2p-copy-req'), copyBtn);
        return;
      }
      var msgEl = target.closest('[data-s2p-expand-msg]');
      if (msgEl) {
        msgEl.classList.toggle('s2p-aq-expanded');
      }
    }

    /* -------------------- 860px Smart Scheduling & Unified Period Evaluation Panel -------------------- */

    var sched = {
      open: false,
      tab: 'daily', // 'daily' | 'overview' | 'audit'
      el: null,
      periodPreset: 'single', // 'single' | '7d' | 'this_week' | '30d' | 'this_month' | 'custom'
      periodStartDate: '',
      periodEndDate: '',
      periodData: null,
      periodLoading: false,
      periodError: null,
      periodExpandedIds: Object.create(null),
      dailyDate: '',
      dailyDates: [],
      dailyTierFilter: 'all', // 'all' | strong_topup | maintain | reduce_observe | stop_topup | insufficient_data
      dailySearch: '',
      dailyData: null,
      dailyLoading: false,
      dailyError: null,
      overviewSearch: '',
      overviewData: null,
      overviewLoading: false,
      overviewError: null,
      applying: false,
      applySeq: 0,
      applyAbortController: null,
      applyIsDryRun: false,
      confirmApplyLive: false,
      applyResult: null,
      applyError: null,
      abortController: null,
      reqSeq: 0,
      // Audit timeline tab state
      auditData: null,
      auditLoading: false,
      auditLoadingMore: false,
      auditError: null,
      auditAccountId: '',
      auditAccount: '',
      auditQuery: '',
      auditTrigger: 'all',
      auditOnlyReal: false,
      auditOnlyIssues: false,
      auditExpandedRuns: Object.create(null),
      auditDefaultExpandedDone: false,
      auditBanner: null,
      auditPausedAutoInSession: false,
      auditAbortController: null,
      auditReqSeq: 0,
      auditCopyTimer: null,
      auditCopiedRunId: '',
      auditHighlightTimer: null,
      auditHighlightedRunId: '',
      // Rollback preview -> confirmation Portal modal state
      rbModalEl: null,
      rbOpen: false,
      rbStage: 'idle', // 'idle' | 'preview_loading' | 'preview_ready' | 'preview_error' | 'submitting' | 'done_partial'
      rbTarget: null, // { runId, accountIds, label, isSingle }
      rbPreviewData: null,
      rbPreviewError: null,
      rbPauseAuto: true,
      rbPinAffected: false,
      rbReason: '',
      rbExecResult: null,
      rbAbortController: null,
      rbReqSeq: 0,
      rbLastFocusEl: null,
      // R3 Group SLA Topology & Inline Pin state (Item 49)
      groupTopologyCollapsed: false,
      groupTopologyOnlyAbnormal: false,
      groupTopologyShowAllHealthy: false,
      overviewGroupFilter: null,
      pinPendingIds: Object.create(null),
      pinToast: null,
      pinToastTimer: null,
      groupBandFlashTimer: null,
      groupBandFlashing: false,
      toolbarOverviewAbortController: null,
      toolbarOverviewSeq: 0,
      pendingScrollToTopology: false,
      // R4 FinOps Period Reconciliation state (Item 52)
      finView: 'accounts', // 'accounts' | 'groups' | 'models'
      finRiskOnly: false,
      finSortBy: { accounts: 'score', groups: 'gross_margin', models: 'gross_margin' },
      finSortDir: { accounts: 'desc', groups: 'desc', models: 'desc' },
      finExportOpen: false,
      finExportBusy: false,
      finExportAbortController: null,
      finExportSeq: 0,
      finToast: null,
      finToastTimer: null,
      finTrendTipEl: null,
      finTrendTipDate: ''
    };

    function clearGroupTopologyTimers() {
      if (sched.pinToastTimer) {
        window.clearTimeout(sched.pinToastTimer);
        sched.pinToastTimer = null;
      }
      if (sched.groupBandFlashTimer) {
        window.clearTimeout(sched.groupBandFlashTimer);
        sched.groupBandFlashTimer = null;
      }
      sched.pinToast = null;
      sched.groupBandFlashing = false;
    }

    function hideFinTrendTip(removeNode) {
      sched.finTrendTipDate = '';
      if (sched.finTrendTipEl) {
        if (removeNode) {
          try { sched.finTrendTipEl.remove(); } catch (_) {}
          sched.finTrendTipEl = null;
        } else {
          sched.finTrendTipEl.style.display = 'none';
        }
      }
    }

    function clearFinOpsTransientState(opts) {
      opts = opts || {};
      sched.finExportOpen = false;
      hideFinTrendTip(!!opts.removeTip);
      if (!opts.keepExport) {
        sched.finExportSeq += 1;
        if (sched.finExportAbortController) {
          try { sched.finExportAbortController.abort(); } catch (_) {}
          sched.finExportAbortController = null;
        }
        sched.finExportBusy = false;
      }
      if (!opts.keepToast) {
        if (sched.finToastTimer) {
          window.clearTimeout(sched.finToastTimer);
          sched.finToastTimer = null;
        }
        sched.finToast = null;
      }
    }

    function clearSchedLoadingFlags() {
      sched.dailyLoading = false;
      sched.periodLoading = false;
      sched.overviewLoading = false;
      sched.auditLoading = false;
      sched.auditLoadingMore = false;
    }

    function clearAuditTimers() {
      if (sched.auditCopyTimer) {
        window.clearTimeout(sched.auditCopyTimer);
        sched.auditCopyTimer = null;
      }
      if (sched.auditHighlightTimer) {
        window.clearTimeout(sched.auditHighlightTimer);
        sched.auditHighlightTimer = null;
      }
    }

    function invalidateSchedCachesAndRefresh() {
      sched.dailyData = null;
      sched.periodData = null;
      sched.overviewData = null;
      sched.auditData = null;
      sched.auditDefaultExpandedDone = false;
      sched.dailyError = null;
      sched.periodError = null;
      sched.overviewError = null;
      sched.auditError = null;
      clearFinOpsTransientState({ keepExport: true, keepToast: true, removeTip: false });
      if (sched.open) {
        if (sched.tab === 'daily') {
          loadActiveEvalReport(false);
        } else if (sched.tab === 'overview') {
          loadScoringOverview(false);
        } else if (sched.tab === 'audit') {
          loadAuditList(false, false);
        }
      } else if (state.mounted) {
        loadToolbarOverviewSilent(true);
      }
    }

    function loadActiveEvalReport(forceRefresh) {
      loadWatchdog(false);
      if (sched.periodPreset === 'single') {
        loadDailyDatesAndReport(forceRefresh);
      } else {
        loadPeriodReport(forceRefresh);
      }
    }

    /* -------------------- Proactive Alerting Engine State & Helpers -------------------- */

    function finGroups() {
      return ((settings.slaOverview || {}).groups || []).filter(function (g) {
        return g.group_key && g.total_accounts !== 0;
      });
    }
    function groupName(k) {
      var g = finGroups().filter(function (a) {
        return a.group_key === k;
      })[0];
      return g ? g.display_name || g.name || k : k + ' · 已离线';
    }
    function groupOptions(excluded) {
      return finGroups()
        .filter(function (g) {
          return excluded.indexOf(g.group_key) < 0;
        })
        .map(function (g) {
          return (
            '<option value="' +
            escapeHtml(g.group_key) +
            '">' +
            escapeHtml(groupName(g.group_key) + ' (' + (g.platform || '—') + ' · ' + g.group_key + ')') +
            '</option>'
          );
        })
        .join('');
    }
    function finButton(key, text, value, active) {
      var cls = key === 'reload' ? ' s2p-aq-conflict-btn-primary' : active ? ' s2p-aq-active' : '';
      return (
        '<button type="button" class="s2p-aq-btn' + cls + '"' +
        (active == null ? '' : ' aria-pressed="' + active + '"') + ' data-fin-act="' +
        key +
        '" data-value="' +
        escapeHtml(value || '') +
        '">' +
        text +
        '</button>'
      );
    }
    function finSwitch(attr, checked, disabled) {
      return (
        '<label class="s2p-aq-switch s2p-aq-switch-sm"><input type="checkbox" ' +
        attr +
        (checked ? ' checked' : '') +
        (disabled ? ' disabled' : '') +
        '><span class="s2p-aq-switch-track"><span class="s2p-aq-switch-thumb"></span></span></label>'
      );
    }
    function budgetWarningText() {
      var warnPct = Number(alerts.policyDraft.rules.finops_cost_burn_spike.budget_warn_pct);
      return '按统计时区自然日累计，达 ' + (isFinite(warnPct) ? warnPct : 80) + '% / 100% 告警';
    }
    function finField(f, k, group) {
      var b = finBounds[k],
        minute = k.indexOf('minutes') > 0,
        usd = k.indexOf('usd') > 0;
      var src = group ? f.watchdog.group_overrides[group] : f.guardrail[k] != null ? f.guardrail : f.watchdog;
      var v = src[k],
        hint = group
          ? k === 'daily_budget_usd'
            ? '不限'
            : '继承 ' + f.guardrail[k]
          : '留空表示不限';
      var chips = minute
        ? (k === 'interval_minutes' ? [5, 10, 15, 30] : [30, 60, 180])
            .map(function (n) {
              return finButton(k, n + 'm', String(n), Number(v) === n);
            })
            .join('')
        : '';
      return (
        '<div class="s2p-aq-fin-field"><label>' +
        '<span class="s2p-aq-fin-field-label">' + b[0] + '</span>' +
        '<span class="s2p-aq-fin-unit-box ' +
        (group ? (v == null ? 's2p-aq-sla-inherit' : 's2p-aq-sla-set') : '') +
        '">' +
        (usd ? '$' : '') +
        '<input type="number" data-fin-field="' +
        k +
        '" data-group="' +
        escapeHtml(group || '') +
        '" min="' +
        b[1] +
        '" max="' +
        b[2] +
        '" step="' +
        b[3] +
        '" placeholder="' +
        escapeHtml(hint) +
        '" value="' +
        (v == null || !isFinite(v) ? '' : Number(v)) +
        '">' +
        (minute ? '分钟' : usd ? '' : '%') +
        (k === 'pool_daily_budget_usd'
          ? '<button type="button" data-fin-act="clear" aria-label="清除全池日预算上限"' +
            (v == null ? ' hidden' : '') + '>×</button>' : '') +
        '</span></label>' +
        (group
          ? ''
          : chips
            ? '<div class="s2p-aq-fin-flex">' + chips + '</div>'
            : k === 'pool_daily_budget_usd'
              ? '<small data-fin-budget-warning="1">' + budgetWarningText() + '</small>'
              : '<small>' + b[4] + '</small>') +
        '</div>'
      );
    }
    function marginLegend(f) {
      var g = f.guardrail,
        err = finConfigError(f),
        a = g.deep_inversion_margin_pct,
        b = g.thin_margin_pct,
        c = g.high_roi_margin_pct;
      var widths = [100 + a, -a, b, c - b, 100 - c];
      return (
        '<div class="s2p-aq-fin-margin-bar" aria-disabled="' +
        !!err +
        '">' +
        widths
          .map(function (v) {
            return '<i style="flex:' + Math.max(0, Number(v) || 0) + '"></i>';
          })
          .join('') +
        '</div>' +
        (err
          ? '<div role="alert" class="s2p-aq-fin-val-err">' + escapeHtml(err) + '</div>'
          : '<small>深度倒挂 &lt;' +
            a +
            '% · 负毛利 &lt;0% · 低毛利 &lt;' +
            b +
            '% · 健康 ' +
            b +
            '%–' +
            c +
            '% · 高 ROI ≥' +
            c +
            '%</small>')
      );
    }
    function finHint(f) {
      return settings.dirty && JSON.stringify(f) !== JSON.stringify(state.config.finops)
        ? finButton('save', '● 未保存 · 前往底部保存 ↓')
        : '随底部主配置统一保存';
    }
    function renderFinSettings(f) {
      var w = f.watchdog,
        m = w.group_overrides,
        keys = Object.keys(m),
        opts = groupOptions(keys),
        snap = settings.watchdog;
      var running = snap && snap.enabled && snap.last_status !== 'disabled';
      var label = !snap
        ? '巡检状态未知'
        : !running
          ? '巡检已暂停'
          : snap.stale
            ? '快照已延迟'
            : snap.last_status === 'idle'
              ? '巡检预热中'
              : '巡检运行中 · 每 ' + Number(snap.interval_minutes || w.interval_minutes) + ' 分钟';
      return (
        '<section class="s2p-aq-sp-card" id="s2p-finops-settings-card"><div class="s2p-aq-sp-card-head"><div><div class="s2p-aq-sp-title-row"><h2 class="s2p-aq-sp-title">FinOps 财务红线与预算守卫</h2><span class="s2p-aq-alert-status-pill ' +
        (running && !snap.stale ? 's2p-aq-alert-st-on' : 's2p-aq-alert-st-off') +
        '">' +
        label +
        '</span></div><p class="s2p-aq-sp-desc">配置财务降档阈值、全池与分组日预算和只读巡检周期，保存后即时重算周期对账报表。</p></div><div class="s2p-aq-fin-save-hint">' +
        finHint(f) +
        '</div></div>' +
        '<div class="s2p-aq-sp-card-body"><div class="s2p-aq-thresh-block"><div class="s2p-aq-fin-rule-grid">' +
        Object.keys(finBounds)
          .slice(0, 5)
          .map(function (k) {
            return finField(f, k);
          })
          .join('') +
        '</div><div data-fin-legend>' +
        marginLegend(f) +
        '</div></div>' +
        '<div class="s2p-aq-fin-wd-bar"><div class="s2p-aq-fin-flex"><b>后台防失血巡检（FinOps Watchdog）</b><small>OLAP 只读 · 干跑与保护模式下照常守护</small>' +
        finSwitch('data-fin-enabled="1" aria-label="后台防失血巡检"', w.enabled) +
        '</div><div class="s2p-aq-fin-wd-grid" aria-disabled="' +
        !w.enabled +
        '">' +
        ['interval_minutes', 'window_minutes', 'pool_daily_budget_usd']
          .map(function (k) {
            return finField(f, k);
          })
          .join('') +
        '</div></div>' +
        '<div class="s2p-aq-fin-ovr-head s2p-aq-fin-flex"><b>按分组差异化覆盖</b><small>已覆盖 ' +
        keys.length +
        ' / 100 组</small><select aria-label="选择覆盖分组" class="s2p-aq-select s2p-aq-fin-ovr-select" ' +
        (!opts || keys.length >= 100 ? 'disabled' : '') +
        '>' +
        (opts || '<option>暂无可选分组</option>') +
        '</select><button type="button" class="s2p-aq-btn" data-fin-act="add" ' +
        (!opts || keys.length >= 100 ? 'disabled' : '') +
        '>+ 添加覆盖</button></div>' +
        (keys.length
          ? '<div class="s2p-aq-fin-ovr-table">' +
            keys
              .map(function (k) {
                var offline = !finGroups().some(function (g) { return g.group_key === k; });
                return (
                  '<div class="s2p-aq-fin-ovr-row' + (offline ? ' s2p-aq-sla-row-orphan' : '') + '"><div><b>' +
                  escapeHtml(offline ? k : groupName(k)) + '</b>' +
                  (offline ? ' <span class="s2p-aq-alert-instant-badge">已离线</span>'
                    : '<small>' + escapeHtml(k) + '</small>') + '</div>' +
                  ['thin_margin_pct', 'deep_inversion_loss_usd', 'daily_budget_usd']
                    .map(function (t) {
                      return finField(f, t, k);
                    })
                    .join('') +
                  finButton('remove', '移除', k) +
                  '</div>'
                );
              })
              .join('') +
            '</div>'
          : '<div class="s2p-aq-fin-empty">当前全部分组均沿用全局财务红线与预算。如需单独设限，请选择分组添加。</div>') +
        '</div></section>'
      );
    }
    function finSettingsInput(e, t) {
      var field = t.getAttribute('data-fin-field'),
        param = t.getAttribute('data-fin-param');
      if (param) {
        alerts.policyDraft.rules[t.getAttribute('data-rule')][param] = t.value === '' ? NaN : Number(t.value);
        var hint = settings.panelEl.querySelector('[data-fin-budget-warning]');
        if (param === 'budget_warn_pct' && hint) hint.textContent = budgetWarningText();
        alerts.policyDirty = true;
        alerts.policyStatusType = 'warn';
        updateAlertPolicyFooterInPlace();
        return true;
      }
      var f = settings.draft.finops;
      if (t.getAttribute('data-fin-enabled')) {
        if (e.type === 'input') return true;
        f.watchdog.enabled = t.checked;
        settings.dirty = true;
        renderSettingsPanel();
        return true;
      }
      if (!field) return false;
      var k = t.getAttribute('data-group'),
        src = k ? f.watchdog.group_overrides[k] : field in f.guardrail ? f.guardrail : f.watchdog;
      if (t.validity && t.validity.badInput) src[field] = NaN;
      else if (k && t.value === '') delete src[field];
      else src[field] = t.value === '' ? (field === 'pool_daily_budget_usd' ? null : NaN) : Number(t.value);
      settings.dirty = true;
      var root = settings.panelEl;
      if (field === 'interval_minutes' || field === 'window_minutes') {
        Array.prototype.forEach.call(root.querySelectorAll('[data-fin-act="' + field + '"]'), function (chip) {
          var active = Number(chip.getAttribute('data-value')) === src[field];
          chip.classList.toggle('s2p-aq-active', active);
          chip.setAttribute('aria-pressed', String(active));
        });
      }
      root.querySelector('[data-fin-legend]').innerHTML = marginLegend(f);
      root.querySelector('.s2p-aq-fin-save-hint').innerHTML = finHint(f);
      root.querySelector('[data-fin-act="clear"]').hidden = f.watchdog.pool_daily_budget_usd == null;
      Array.prototype.forEach.call(root.querySelectorAll('[data-fin-field]'), function (el) {
        var key = el.getAttribute('data-fin-field'),
          group = el.getAttribute('data-group'),
          g = f.guardrail;
        var x = group ? f.watchdog.group_overrides[group] : f.guardrail;
        var thin = x.thin_margin_pct == null ? g.thin_margin_pct : x.thin_margin_pct;
        var high = x.high_roi_margin_pct == null ? g.high_roi_margin_pct : x.high_roi_margin_pct;
        var invalid =
          el.value === ''
            ? !group && key !== 'pool_daily_budget_usd'
            : !!finRangeError(Number(el.value), finBounds[key]) || (key.indexOf('minutes') >= 0 && Number(el.value) % 1 !== 0);
        el.setAttribute(
          'aria-invalid',
          String((el.validity && el.validity.badInput) || invalid || (high <= thin && (key === 'thin_margin_pct' || key === 'high_roi_margin_pct')))
        );
        if (group) {
          el.parentElement.classList.toggle('s2p-aq-sla-inherit', el.value === '');
          el.parentElement.classList.toggle('s2p-aq-sla-set', el.value !== '');
          if (key !== 'daily_budget_usd') el.placeholder = '继承 ' + g[key];
        }
      });
      updateSettingsLiveFeedbackInPlace();
      return true;
    }
    function finSettingsClick(btn) {
      var k = btn.getAttribute('data-fin-act'),
        v = btn.getAttribute('data-value'),
        w = settings.draft.finops.watchdog;
      if (k === 'save') return jumpFlash(settings.panelEl.querySelector('[data-s2p-sp-save]'));
      if (k === 'anchor') return jumpFlash(settings.panelEl.querySelector('#s2p-finops-settings-card'));
      if (k === 'retain' || k === 'reload') {
        alerts.conflict = null;
        if (k === 'reload') {
          alerts.policyDirty = false;
          loadAlertConfig(false);
        } else renderSettingsPanel();
        return;
      }
      if (k === 'add') {
        v = settings.panelEl.querySelector('.s2p-aq-fin-ovr-select').value;
        if (v && Object.keys(w.group_overrides).length < 100) w.group_overrides[v] = {};
      } else if (k === 'remove') delete w.group_overrides[v];
      else if (k === 'clear') w.pool_daily_budget_usd = null;
      else if (k === 'interval_minutes' || k === 'window_minutes') w[k] = Number(v);
      settings.dirty = true;
      renderSettingsPanel();
    }
    function financialRules(p) {
      var cap = settings.watchdog && settings.watchdog.capability;
      var title =
        cap === 'full'
          ? '全量成本口径'
          : cap === 'actual_only'
            ? '仅实际计费 actual_only'
            : cap === 'unavailable'
              ? '缺少成本列 · 仅破缓存生效'
              : '成本口径待确认';
      return (
        '<div class="s2p-aq-alert-rule-group-head">FinOps 防失血告警 · 3 项 <span class="s2p-aq-fin-cap" data-cap="' +
        escapeHtml(cap || '') +
        '">' +
        title +
        '</span></div>' +
        Object.keys(finRules)
          .map(function (k, i) {
            var def = finRules[k],
              r = p.rules[k],
              suspended = (i === 0 && cap === 'actual_only') || (i < 2 && cap === 'unavailable');
            var status = cap === 'actual_only' ? ['已自动挂起', 'actual_cost 口径', ''][i]
              : cap === 'unavailable' ? (suspended ? '缺少成本列 · 已挂起' : '不依赖成本列 · 正常守护') : '';
            var tone = cap === 'actual_only' ? 'warn' : suspended ? 'muted' : 'ok';
            var msg = suspended && cap === 'actual_only' ? '数据库缺少上游成本倍率列，负毛利规则已自动挂起' : def.desc;
            return (
              '<div class="s2p-aq-alert-rule-fin' +
              (suspended ? ' s2p-aq-alert-rule-suspended' : '') +
              '"><div class="s2p-aq-alert-rule-row"><div class="s2p-aq-alert-rule-info"><span class="s2p-aq-alert-sev-badge s2p-aq-alert-sev-p1">P1→P0</span><div class="s2p-aq-alert-rule-text"><span class="s2p-aq-alert-rule-name">' +
              def.label +
              (status ? ' <span class="s2p-aq-alert-instant-badge" data-fin-tone="' + tone + '">' + status + '</span>' : '') +
              '</span><span class="s2p-aq-alert-rule-desc">' +
              msg +
              '</span></div></div>' +
              finSwitch('data-s2p-alert-rule="' + k + '" aria-label="' + def.label + '"', r.enabled, suspended) +
              '</div>' +
              (!suspended && r.enabled
                ? '<div class="s2p-aq-alert-rule-params">' +
                  Object.keys(def.fields)
                    .map(function (t) {
                      var b = def.fields[t];
                      return (
                        '<label>' +
                        b[0] +
                        ' <input type="number" data-fin-param="' +
                        t +
                        '" data-rule="' +
                        k +
                        '" value="' +
                        (isFinite(r[t]) ? Number(r[t]) : '') +
                        '" min="' +
                        b[1] +
                        '" max="' +
                        b[2] +
                        '" step="any"></label>'
                      );
                    })
                    .join('') +
                  (i === 0 ? finButton('anchor', '深度倒挂线沿用上方 FinOps 配置') : '') +
                  '</div>'
                : '') +
              '</div>'
            );
          })
          .join('') +
        '<div class="s2p-aq-fin-divider"></div>'
      );
    }
    function policyConflict() {
      if (!alerts.conflict) return '';
      return (
        '<div class="s2p-aq-conflict-banner" role="alert"><div>保存已中止，告警策略已被其他会话更新（本地 v' +
        escapeHtml(alerts.policyDraft.policy_version) +
        ' → 线上最新 v' +
        escapeHtml(alerts.conflict) +
        '）。你的规则与阈值草稿已保留。</div><div class="s2p-aq-conflict-actions">' +
        finButton('reload', '拉取最新告警策略') +
        finButton('retain', '暂留当前草稿') +
        '</div></div>'
      );
    }
    function routeDraft(s) {
      return {
        platforms: ((s && s.platforms) || []).slice(),
        group_keys: ((s && s.group_keys) || []).slice(),
        include_global_events: !!(s && s.include_global_events)
      };
    }
    function routePlatformName(v) {
      return v === 'openai' ? 'OpenAI' : v.charAt(0).toUpperCase() + v.slice(1);
    }
    function routePill(scope) {
      var r = routeDraft(scope),
        items = r.platforms.map(routePlatformName).concat(r.group_keys.map(groupName));
      var extra = r.include_global_events ? ' + 全池' : '';
      var text = items.length
        ? items.slice(0, 2).join(' · ') + (items.length > 2 ? ' 等 ' + items.length + ' 项' : '') + extra
        : '全范围';
      return (
        '<span class="s2p-aq-alert-route-pill s2p-aq-alert-route-' +
        (items.length ? 'scoped' : 'all') +
        '" title="' +
        escapeHtml(items.length ? items.join(' · ') + (extra || ' · 不含全池') : text) +
        '">' +
        escapeHtml(text) +
        '</span>'
      );
    }
    function routeBox(d) {
      var r = d.route_scope,
        p = r.platforms,
        g = r.group_keys,
        scoped = p.length || g.length;
      var all = ['anthropic', 'openai', 'gemini', 'antigravity'].concat(p);
      finGroups()
        .concat((settings.slaOverview || {}).accounts || [])
        .forEach(function (a) {
          var v = String(a.platform || '').toLowerCase();
          if (/^[a-z0-9_-]{1,32}$/.test(v)) all.push(v);
        });
      var note = !scoped
        ? '全范围通道默认接收全池与系统级告警。'
        : p.length && g.length
          ? '定向路由（且 / AND 关系）仅推送同时满足所选平台与分组的告警。'
          : p.length
            ? '仅推送命中上述平台的账号或分组告警。'
            : '仅推送命中上述分组的账号或分组告警。';
      return (
        '<details class="s2p-aq-alert-route-box" ' +
        (scoped || alerts.modal.routeOpen ? 'open' : '') +
        '><summary>路由范围（可选） · ' +
        (scoped ? '已选 ' + p.length + ' 平台 · ' + g.length + ' 分组' : '全范围') +
        '</summary><div><b>限定平台（留空表示全部平台）</b><div class="s2p-aq-fin-flex">' +
        all
          .filter(function (v, i) {
            return all.indexOf(v) === i;
          })
          .map(function (v) {
            var on = p.indexOf(v) >= 0;
            return (
              '<button type="button" class="s2p-aq-route-chip" data-route-platform="' +
              escapeHtml(v) +
              '" aria-pressed="' +
              on +
              '" ' +
              (!on && p.length >= 16 ? 'disabled' : '') +
              '>' +
              (on ? '✓ ' : '') +
              escapeHtml(routePlatformName(v)) +
              '</button>'
            );
          })
          .join('') +
        '</div><b>限定分组（留空表示全部分组） · 已选 ' +
        g.length +
        ' / 50</b><div class="s2p-aq-fin-flex">' +
        g
          .map(function (k) {
            return (
              '<button type="button" class="s2p-aq-route-tag" data-route-remove="' +
              escapeHtml(k) +
              '">' +
              escapeHtml(groupName(k) + ' · ' + k) +
              ' ×</button>'
            );
          })
          .join('') +
        '</div>' +
        '<select class="s2p-aq-alert-input" aria-label="限定分组" data-route-add="1" ' +
        (g.length >= 50 ? 'disabled' : '') +
        '><option value="">' +
        (g.length >= 50 ? '已达 50 组上限' : '选择要添加的分组…') +
        '</option>' +
        groupOptions(g) +
        '</select><div class="s2p-aq-alert-route-logic">' +
        note +
        '</div>' +
        (scoped
          ? '<div class="s2p-aq-fin-flex s2p-aq-route-global">接收全池 / 系统级告警' +
            finSwitch('data-route-global="1" aria-label="接收全池或系统级告警"', r.include_global_events) +
            '</div><small>包括全池日预算超限与后台自动回填失败。</small>'
          : '') +
        '</div></details>'
      );
    }
    function routeUpdate(m, key, val) {
      var r = m.draft.route_scope;
      if (key === 'global') r.include_global_events = val;
      else if (key === 'add') {
        if (val && r.group_keys.indexOf(val) < 0 && r.group_keys.length < 50) r.group_keys.push(val);
      } else {
        var list = key === 'remove' ? r.group_keys : r.platforms,
          i = list.indexOf(val);
        if (i >= 0) list.splice(i, 1);
        else if (key === 'platform' && list.length < 16) list.push(val);
      }
      if (!r.group_keys.length && !r.platforms.length) r.include_global_events = false;
      m.routeOpen = true;
      m.testResult = null;
      var body = m.el.querySelector('.s2p-aq-alert-modal-body'),
        offset = body && body.scrollTop;
      renderAlertChannelModal(false);
      body = m.el.querySelector('.s2p-aq-alert-modal-body');
      if (body) body.scrollTop = offset || 0;
    }
    function histRoute(entry) {
      if (entry.route_scope_summary)
        return '<span class="s2p-aq-alert-hist-route">' + escapeHtml(entry.route_scope_summary) + '</span>';
      var ch = alerts.channels.filter(function (c) {
        return c.id === entry.channel_id;
      })[0];
      return ch ? routePill(ch.route_scope) : '';
    }
    function histEvidence(entry) {
      var ent = (entry.entities || []).filter(function (v) {
        return v.metrics;
      })[0];
      if (!ent) return '';
      return '<div class="s2p-aq-alert-fin-snap">' + wdEvidence(ent.metrics) + '</div>';
    }
    function histOptions(keys) {
      return keys
        .map(function (k) {
          return (
            '<option value="' +
            k +
            '"' +
            (alerts.histEventType === k ? ' selected' : '') +
            '>' +
            escapeHtml(k === 'all' ? '全部事件' : k === 'finops' ? '全部财务防失血（3 类汇总）' : ALERT_EVENT_LABELS[k]) +
            '</option>'
          );
        })
        .join('');
    }
    function wdState(s) {
      if (!s.enabled || s.last_status === 'disabled') return 'disabled';
      if ((s.active_anomalies || []).length) return 'alert';
      if (s.capability !== 'full') return 'degraded';
      if (!(s.pool_summary || {}).has_sufficient_samples || s.last_status === 'idle') return 'warming';
      return 'ok';
    }
    function wdNumber(n, unit) {
      return finNum(n) == null ? '—' : String(Number(Number(n).toFixed(2))) + (unit || '');
    }
    function wdUSD(n) {
      return finNum(n) == null ? '—' : (n < 0 ? '-$' : '$') + Math.abs(Number(n)).toFixed(2);
    }
    function wdEvidence(m) {
      if (!m) return '';
      if (m.gross_margin != null)
        return (
          '<b>' +
          wdUSD(m.gross_margin) +
          ' (' +
          wdNumber(m.gross_margin_pct, '%') +
          ')</b> · 实 ' +
          wdUSD(m.actual_cost) +
          ' / 本 ' +
          wdUSD(m.account_cost)
        );
      if (m.recent_hit_pct != null)
        return (
          '<b>缓存命中 ' +
          wdNumber(m.baseline_hit_pct, '%') +
          ' → ' +
          wdNumber(m.recent_hit_pct, '%') +
          '</b> · 多耗 ' +
          '<span class="s2p-aq-wd-amount">' + (m.extra_uncached_tokens == null ? '—' : formatCompactTokens(m.extra_uncached_tokens)) + ' tokens</span>' +
          (m.estimated_waste_usd != null ? ' · <span class="s2p-aq-wd-amount">≈' + wdUSD(m.estimated_waste_usd) + ' 估算</span>' : '')
        );
      return (
        (m.spike_ratio != null ? '<b>' + wdNumber(m.spike_ratio, '×') + ' 均耗</b> · ' : '') +
        '1h ' +
        wdUSD(m.burn_1h_cost) +
        (m.baseline_hourly_avg_cost != null ? ' vs 均 ' + wdUSD(m.baseline_hourly_avg_cost) : '') +
        (m.budget_used_pct != null
          ? ' · 今日 ' + wdNumber(m.budget_used_pct, '%') + ' · ' + wdUSD(m.today_cost) + ' / ' + wdUSD(m.daily_budget_usd)
          : '')
      );
    }
    function wdActions(a, history) {
      var k = a.entity_key || '',
        match = k.match(/^(?:finops:)?account:([1-9][0-9]*)$/),
        id = Number(a.account_id || (match && match[1]));
      var group = a.group_key || k.replace(/^finops:group:/, '');
      if (id > 0 && id <= 9007199254740991 && id % 1 === 0)
        return (
          (history ? '<button type="button" class="s2p-aq-btn" data-s2p-wd-detail="' + id + '">详情</button>' : '') +
          '<button type="button" class="s2p-aq-wd-act-btn s2p-aq-wd-act-intervene" data-s2p-wd-intervene-acc="' +
          id +
          '" data-s2p-wd-rec-action="' +
          escapeHtml(a.recommended_action || 'intervene_account') +
          '">应急处置 →</button>'
        );
      if (/^(group:|platform:)/.test(group))
        return (
          '<button type="button" class="s2p-aq-wd-act-btn" data-s2p-wd-goto-group="' + escapeHtml(group) + '">查看分组策略 →</button>'
        );
      return k === 'finops:pool'
        ? '<button type="button" class="s2p-aq-wd-act-btn" data-s2p-wd-goto-finops-settings="1">调整预算红线 →</button>'
        : '';
    }
    function wdPool(s) {
      var p = s.pool_summary || {},
        pct = finNum(p.daily_budget_used_pct),
        today = s.capability === 'full' ? p.today_account_cost : p.today_actual_cost;
      if (s.capability === 'unavailable' || p.burn_1h_cost == null) return '';
      return (
        '<span>1h ' +
        (s.capability === 'actual_only' ? '实收' : '') +
        '燃速 <b>' +
        wdUSD(p.burn_1h_cost) +
        '</b></span>' +
        (pct != null
          ? '<span title="' +
            wdUSD(today) +
            ' / ' +
            wdUSD(p.daily_budget_usd) +
            '">今日预算 <b>' +
            wdNumber(pct, '%') +
            '</b> <span class="s2p-aq-wd-budget-track"><i style="width:' +
            Math.max(0, Math.min(100, pct)) +
            '%;background:var(--s2p-' +
            (pct >= 100 ? 'unhealthy' : pct >= 70 ? 'degraded' : 'healthy') +
            '-dot)"></i></span></span>'
          : today != null
            ? '<span>今日累计 ' + wdUSD(today) + '</span>'
            : '')
      );
    }
    function watchdogBar() {
      var s = sched.watchdog;
      if (!s)
        return (
          '<div class="s2p-aq-wd-bar">' +
          (sched.wdLoading
            ? '巡检快照加载中…'
            : '巡检快照暂不可用 <button type="button" class="s2p-aq-btn" data-wd-refresh="1">重试</button>') +
          '</div>'
        );
      var mode = wdState(s),
        rows = s.active_anomalies || [],
        critical = rows.filter(function (a) {
          return a.severity === 'critical';
        }).length;
      var delayed = mode !== 'disabled' && s.stale;
      var head =
        '<section id="s2p-fin-watchdog" class="s2p-aq-wd-bar" data-s2p-wd-state="' +
        mode +
        '" data-s2p-wd-stale="' +
        (delayed ? '1' : '0') +
        '" data-critical="' +
        (critical ? '1' : '0') +
        '" aria-live="polite">';
      if (mode === 'disabled')
        return (
          head +
          '○ 后台防失血巡检未开启 <button type="button" class="s2p-aq-wd-act-btn" data-s2p-wd-goto-finops-settings="1">前往设置开启 →</button></section>'
        );
      var note =
        s.capability === 'actual_only'
          ? '仅实际计费 actual_cost · 生效中：成本暴涨、破缓存 · 已挂起：负毛利倒挂'
          : s.capability === 'unavailable'
            ? '财务成本列缺失 · 仅破缓存生效 · 已挂起：负毛利与成本暴涨'
            : '';
      var title =
        mode === 'alert'
          ? '发现 ' + rows.length + ' 项活跃失血风险 · ' + critical + ' 项 P0 · ' + (rows.length - critical) + ' 项 P1'
          : mode === 'warming'
            ? '◌ 防失血巡检预热中 · 样本积累需 ≥10 请求且 ≥4 活跃小时'
            : mode === 'degraded'
              ? '成本列降级运行'
              : s.overflow_degraded
                ? '金额超限，部分数据不可用'
                : '防失血巡检正常';
      var when = s.last_run_at ? escapeHtml(formatAlertRelativeTime(s.last_run_at)) : '尚无有效快照';
      var stamp = delayed
        ? '<span class="s2p-aq-wd-stale">上次快照 ' +
          when +
          '（' +
          (s.olap_deferred ? '数据库繁忙已礼让' : '刷新延迟') +
          '，下轮自动重试）</span>'
        : '更新于 ' + when;
      return (
        head +
        '<div class="s2p-aq-wd-alert-head"><b>' +
        title +
        '</b>' +
        wdPool(s) +
        '<div class="s2p-aq-fin-flex">' +
        stamp +
        '<button type="button" data-wd-refresh="1" class="s2p-aq-wd-refresh-btn" aria-label="刷新防失血态势" ' +
        (sched.wdLoading ? 'disabled' : '') +
        '>' +
        (sched.wdLoading ? '<span class="s2p-aq-spin">↻</span> 刷新中' : '↻') +
        '</button>' +
        (rows.length > 3
          ? '<button type="button" class="s2p-aq-btn" data-wd-expand="1">' +
            (sched.wdExpanded ? '收起至 Top 3 ▴' : '展开全部 ' + rows.length + ' 项 ▾') +
            '</button>'
          : '') +
        '</div></div>' +
        (note ? '<small>' + note + '</small>' : '') +
        (s.overflow_degraded ? '<small>金额超限，已跳过异常数据</small>' : '') +
        (rows.length
          ? '<div class="s2p-aq-wd-anom-list">' +
            rows
              .slice(0, sched.wdExpanded ? rows.length : 3)
              .map(function (a) {
                var m = a.metrics || {},
                  p = a.severity === 'critical' ? 'P0' : 'P1',
                  label =
                    a.event_type === 'finops_cache_collapse'
                      ? '破缓存'
                      : a.event_type === 'finops_cost_burn_spike'
                        ? String(m.trigger_basis).indexOf('budget') >= 0
                          ? '预算超限'
                          : '成本暴涨'
                        : m.is_deep_inversion
                          ? '深度倒挂'
                          : '负毛利';
                return (
                  '<div class="s2p-aq-wd-anom-row" data-level="' +
                  p +
                  '"><div><span class="s2p-aq-alert-sev-badge s2p-aq-alert-sev-' +
                  p.toLowerCase() +
                  '">' +
                  p +
                  '</span> ' +
                  label +
                  ' <b title="' +
                  escapeHtml(a.entity_name) +
                  '">' +
                  escapeHtml(a.entity_name || a.entity_key) +
                  '</b>' +
                  (a.platform || a.group_key ? ' <span class="s2p-aq-alert-instant-badge">' +
                    escapeHtml(a.platform ? routePlatformName(a.platform) : a.group_key) + '</span>' : '') +
                  '</div><div>' +
                  (wdEvidence(a.metrics) || escapeHtml(a.summary)) +
                  '</div>' +
                  wdActions(a, false) +
                  '</div>'
                );
              })
              .join('') +
            '</div>'
          : '') +
        '</section>'
      );
    }
    function loadWatchdog(refresh) {
      if (sched.wdAbort) sched.wdAbort.abort();
      sched.wdAbort = typeof AbortController !== 'undefined' ? new AbortController() : null;
      var seq = (sched.wdSeq = (sched.wdSeq || 0) + 1);
      sched.wdLoading = true;
      if (refresh) renderSchedPanel();
      apiFetch('/finops/watchdog' + (refresh ? '?refresh=1' : ''), { ignore404: true, signal: sched.wdAbort && sched.wdAbort.signal })
        .then(function (s) {
          if (seq !== sched.wdSeq || !sched.open || !state.mounted) return;
          sched.watchdog = s;
          sched.wdLoading = false;
          if (sched.tab === 'daily') renderSchedPanel();
        })
        .catch(function () {
          if (seq !== sched.wdSeq || !sched.open || !state.mounted) return;
          sched.wdLoading = false;
          if (sched.watchdog) sched.watchdog.stale = true;
          if (sched.tab === 'daily') renderSchedPanel();
        });
    }
    function clearJumpFlash() {
      if (sched.jumpTimer) window.clearTimeout(sched.jumpTimer);
      if (sched.jumpTarget) sched.jumpTarget.classList.remove('s2p-aq-row-jump-flash');
      sched.jumpTimer = sched.jumpTarget = null;
    }
    function jumpFlash(el) {
      if (!el) return;
      var reduced = window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches;
      if (el.scrollIntoView) el.scrollIntoView({ behavior: reduced ? 'auto' : 'smooth', block: 'center' });
      clearJumpFlash();
      el.classList.add('s2p-aq-row-jump-flash');
      sched.jumpTarget = el;
      sched.jumpTimer = window.setTimeout(clearJumpFlash, reduced ? 1500 : 1800);
    }
    function finishWatchdogJump() {
      var intent = sched.pendingIntervention;
      if (!intent || !sched.open || sched.tab !== 'overview' || !sched.overviewData) return;
      sched.pendingIntervention = null;
      if (intent.group) {
        var card = Array.prototype.filter.call(sched.el.querySelectorAll('[data-s2p-grp-select]'), function (b) {
          return b.getAttribute('data-s2p-grp-select') === intent.group;
        })[0];
        if (card) jumpFlash(card);
        else showFinToast('err', '该分组已不在当前调度池中');
        return;
      }
      var id = intent.accountId,
        acc = (sched.overviewData.accounts || []).filter(function (a) {
          return Number(a.account_id) === id;
        })[0];
      var trigger = sched.el.querySelector('[data-s2p-itv-overview="' + id + '"]');
      jumpFlash((trigger && trigger.closest('tr')) || trigger);
      // Financial shortcuts only offer a drain. Recovery requires a separate, explicit decision.
      if (acc && !itvBlocked(acc) && acc.schedulable === true &&
          !acc.manual_drained && !acc.circuit_broken_by_plugin && !acc.auth_locked) {
        openIntervention(acc, 'manual_drain', trigger);
        return;
      }
      openDiagnosticDrawer(id, acc
        ? '该账号已摘流、熔断、鉴权锁定或不可调度，请在账号详情核查当前状态。'
        : '该账号当前未在调度池中，请在账号详情核查当前状态。');
    }
    function watchdogClick(e, t) {
      var btn = t.closest('[data-s2p-wd-intervene-acc]') || t.closest('[data-s2p-wd-goto-group]'),
        detail = t.closest('[data-s2p-wd-detail]');
      if (detail) {
        e.stopPropagation();
        openDiagnosticDrawer(Number(detail.getAttribute('data-s2p-wd-detail')));
        return true;
      }
      if (btn) {
        e.stopPropagation();
        sched.pendingIntervention = {
          accountId: Number(btn.getAttribute('data-s2p-wd-intervene-acc')),
          group: btn.getAttribute('data-s2p-wd-goto-group'),
          source: sched.tab === 'alerts' ? 'alert_history' : 'finops_watchdog'
        };
        sched.overviewSearch = '';
        sched.overviewGroupFilter = null;
        sched.groupTopologyCollapsed = false;
        sched.tab = 'overview';
        sched.reqSeq++;
        alerts.histReqSeq++;
        if (!sched.overviewData) loadScoringOverview(false);
        else {
          renderSchedPanel();
          finishWatchdogJump();
        }
        return true;
      }
      if (t.closest('[data-s2p-wd-goto-finops-settings]')) {
        closeSchedPanel();
        navigateToRoute(HOST_DOM.routes.settings, SETTINGS_HASH);
        pendingFinSettings = true;
        return true;
      }
      if (t.closest('[data-wd-refresh]')) {
        loadWatchdog(true);
        return true;
      }
      if (t.closest('[data-wd-expand]')) {
        sched.wdExpanded = !sched.wdExpanded;
        renderSchedPanel();
        return true;
      }
      if (t.closest('[data-s2p-alert-h-finops]')) {
        alerts.histEventType = alerts.histEventType === 'finops' ? 'all' : 'finops';
        loadAlertHistory(true, false);
        return true;
      }
      return false;
    }

    function cloneDefaultAlertPolicy() {
      return JSON.parse(JSON.stringify(DEFAULT_ALERT_POLICY));
    }

    function normalizeAlertPolicy(raw) {
      var base = cloneDefaultAlertPolicy();
      if (!raw || typeof raw !== 'object') return base;
      base.policy_version = raw.policy_version || 1;
      base.enabled = !!raw.enabled;
      if (isFinite(Number(raw.cooldown_minutes))) base.cooldown_minutes = Number(raw.cooldown_minutes);
      if (isFinite(Number(raw.max_alerts_per_hour))) base.max_alerts_per_hour = Number(raw.max_alerts_per_hour);
      if (typeof raw.send_recovery === 'boolean') base.send_recovery = raw.send_recovery;
      if (typeof raw.batch_aggregate === 'boolean') base.batch_aggregate = raw.batch_aggregate;
      base.silenced_until = raw.silenced_until || null;
      if (raw.rules && typeof raw.rules === 'object') {
        var rKeys = Object.keys(base.rules);
        for (var i = 0; i < rKeys.length; i++) {
          var rk = rKeys[i];
          if (raw.rules[rk] && typeof raw.rules[rk] === 'object') {
            base.rules[rk] = Object.assign({}, base.rules[rk], raw.rules[rk]);
          }
        }
      }
      return base;
    }

    var alerts = {
      loaded: false,
      loading: false,
      error: null,
      policy: cloneDefaultAlertPolicy(),
      policyDraft: cloneDefaultAlertPolicy(),
      policyDirty: false,
      policySaving: false,
      policyStatusText: '策略已同步',
      policyStatusType: 'muted',
      channels: [],
      runtime: {
        alerting_active: false,
        silenced: false,
        firing_count: 0,
        active_channels: 0,
        failed_24h: 0,
        queue_depth: 0,
        queue_capacity: 256,
        hourly_sent_count: 0,
        hourly_limit: 30
      },
      muteBusy: '',
      toggleBusy: Object.create(null),
      confirmDeleteId: '',
      deleteBusyId: '',
      testBusy: Object.create(null),
      testCooldownUntil: Object.create(null),
      testResults: Object.create(null),
      modal: {
        open: false,
        mode: 'create',
        channelId: '',
        lastFocusEl: null,
        el: null,
        draft: null,
        secretVisible: false,
        fieldErrors: Object.create(null),
        saving: false,
        testing: false,
        testResult: null
      },
      histLoading: false,
      histLoadingMore: false,
      histError: null,
      histStatus: 'all',
      histEventType: 'all',
      histData: null,
      histExpanded: Object.create(null),
      histReqSeq: 0,
      histAbortController: null,
      configAbortController: null,
      tickTimer: null,
      highlightTimer: null
    };

    function getAlertMuteRemainingMs() {
      var until = alerts.policy && alerts.policy.silenced_until;
      if (!until) return 0;
      var ts = Date.parse(until);
      if (!isFinite(ts)) return 0;
      var rem = ts - Date.now();
      return rem > 0 ? rem : 0;
    }

    function formatAlertHMS(ms) {
      var totalSec = Math.max(0, Math.ceil(ms / 1000));
      var h = Math.floor(totalSec / 3600);
      var m = Math.floor((totalSec % 3600) / 60);
      var s = totalSec % 60;
      return (h < 10 ? '0' : '') + h + ':' + (m < 10 ? '0' : '') + m + ':' + (s < 10 ? '0' : '') + s;
    }

    function formatAlertCompactRem(ms) {
      var totalMin = Math.max(1, Math.ceil(ms / 60000));
      var h = Math.floor(totalMin / 60);
      var m = totalMin % 60;
      if (h > 0) return h + 'h' + (m > 0 ? m + 'm' : '');
      return m + 'm';
    }

    function formatAlertUntilClock(iso) {
      if (!iso) return '';
      var d = new Date(iso);
      if (isNaN(d.getTime())) return '';
      var now = new Date();
      var sameDay = d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate();
      var hh = (d.getHours() < 10 ? '0' : '') + d.getHours();
      var mm = (d.getMinutes() < 10 ? '0' : '') + d.getMinutes();
      if (sameDay) return '今日 ' + hh + ':' + mm;
      return (d.getMonth() + 1) + '-' + d.getDate() + ' ' + hh + ':' + mm;
    }

    function formatAlertShortTs(iso) {
      if (!iso) return '—';
      var d = new Date(iso);
      if (isNaN(d.getTime())) return String(iso);
      var pad = function (n) { return (n < 10 ? '0' : '') + n; };
      return pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + ' ' + pad(d.getHours()) + ':' + pad(d.getMinutes()) + ':' + pad(d.getSeconds());
    }

    function formatAlertFullTs(iso) {
      if (!iso) return '';
      var d = new Date(iso);
      if (isNaN(d.getTime())) return String(iso);
      var pad = function (n) { return (n < 10 ? '0' : '') + n; };
      return d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + ' ' + pad(d.getHours()) + ':' + pad(d.getMinutes()) + ':' + pad(d.getSeconds());
    }

    function formatAlertRelativeTime(iso) {
      if (!iso) return '';
      var ts = Date.parse(iso);
      if (!isFinite(ts)) return '';
      var diffSec = Math.max(0, Math.floor((Date.now() - ts) / 1000));
      if (diffSec < 60) return diffSec <= 5 ? '刚刚' : (diffSec + '秒前');
      if (diffSec < 3600) return Math.floor(diffSec / 60) + '分钟前';
      if (diffSec < 86400) return Math.floor(diffSec / 3600) + '小时前';
      return Math.floor(diffSec / 86400) + '天前';
    }

    function getChannelTestCooldownSec(channelId) {
      var until = alerts.testCooldownUntil[channelId];
      if (!until) return 0;
      var rem = until - Date.now();
      if (rem <= 0) {
        delete alerts.testCooldownUntil[channelId];
        return 0;
      }
      return Math.ceil(rem / 1000);
    }

    function setChannelTestCooldown(channelId, seconds) {
      var sec = Math.max(1, Number(seconds) || 10);
      alerts.testCooldownUntil[channelId] = Date.now() + sec * 1000;
      syncAlertTimers();
    }

    function hasActiveAlertCountdowns() {
      if (getAlertMuteRemainingMs() > 0) return true;
      var keys = Object.keys(alerts.testCooldownUntil);
      var now = Date.now();
      for (var i = 0; i < keys.length; i++) {
        if (alerts.testCooldownUntil[keys[i]] > now) return true;
      }
      return false;
    }

    function stopAlertTimers() {
      if (alerts.tickTimer) {
        window.clearInterval(alerts.tickTimer);
        alerts.tickTimer = null;
      }
      if (alerts.highlightTimer) {
        window.clearTimeout(alerts.highlightTimer);
        alerts.highlightTimer = null;
      }
    }

    function isAlertAuthError(err) {
      return !!(err && (err.code === 401 || err.code === 403 || err.message === 'AUTH_REQUIRED'));
    }

    function formatAlertActionError(err, prefix, fallback) {
      if (isAlertAuthError(err)) return '管理员会话已过期，请刷新页面重新登录';
      var detail = (err && err.data && err.data.error_message) || (err && err.message) || fallback || '网络异常';
      return prefix ? (prefix + detail) : detail;
    }

    function resetAlertTransientState() {
      alerts.testBusy = Object.create(null);
      alerts.testCooldownUntil = Object.create(null);
      alerts.testResults = Object.create(null);
      alerts.toggleBusy = Object.create(null);
      alerts.confirmDeleteId = '';
      alerts.deleteBusyId = '';
      alerts.muteBusy = '';
      alerts.policyDirty = false;
      alerts.policySaving = false;
      alerts.policyStatusText = '策略已同步';
      alerts.policyStatusType = 'muted';
      alerts.loaded = false;
      alerts.loading = false;
      alerts.error = null;
    }

    function syncAlertTimers() {
      if (!settings.mounted && !sched.open) {
        stopAlertTimers();
        return;
      }
      if (hasActiveAlertCountdowns()) {
        if (!alerts.tickTimer) {
          alerts.tickTimer = window.setInterval(updateAlertCountdownsInPlace, 1000);
        }
      } else if (alerts.tickTimer) {
        window.clearInterval(alerts.tickTimer);
        alerts.tickTimer = null;
      }
    }

    // Lightweight in-place textContent countdown updates — NEVER rebuilds Card 5 DOM so input focus stays intact.
    function updateAlertCountdownsInPlace() {
      var muteRem = getAlertMuteRemainingMs();
      var needReRenderCard = false;
      var muteNodes = document.querySelectorAll('[data-s2p-alert-mute-countdown]');
      if (muteNodes.length > 0) {
        if (muteRem <= 0) {
          alerts.policy.silenced_until = null;
          alerts.runtime.silenced = false;
          needReRenderCard = true;
        } else {
          var hms = formatAlertHMS(muteRem);
          for (var i = 0; i < muteNodes.length; i++) {
            muteNodes[i].textContent = hms;
          }
        }
      }

      var cdBtns = document.querySelectorAll('[data-s2p-alert-cd-key]');
      for (var j = 0; j < cdBtns.length; j++) {
        var btn = cdBtns[j];
        var key = btn.getAttribute('data-s2p-alert-cd-key');
        if (!key) continue;
        if (alerts.testBusy[key] || (alerts.modal.open && alerts.modal.testing && key === (alerts.modal.channelId || '_draft'))) {
          continue;
        }
        var sec = getChannelTestCooldownSec(key);
        if (sec > 0) {
          btn.disabled = true;
          btn.classList.add('s2p-aq-alert-btn-cooldown');
          btn.textContent = '冷却 ' + sec + 's';
        } else if (btn.classList.contains('s2p-aq-alert-btn-cooldown')) {
          btn.disabled = false;
          btn.classList.remove('s2p-aq-alert-btn-cooldown');
          btn.textContent = '发送测试';
        }
      }

      if (needReRenderCard) {
        if (settings.mounted && settings.panelEl) renderSettingsPanel();
        if (sched.open) renderSchedPanel();
      }
      if (!hasActiveAlertCountdowns()) {
        if (alerts.tickTimer) {
          window.clearInterval(alerts.tickTimer);
          alerts.tickTimer = null;
        }
      }
    }

    function applyAlertConfigResponse(res) {
      if (!res || typeof res !== 'object') return;
      alerts.loaded = true;
      alerts.error = null;
      alerts.policy = normalizeAlertPolicy(res.policy);
      if (!alerts.policyDirty) {
        alerts.policyDraft = normalizeAlertPolicy(res.policy);
      }
      alerts.channels = Array.isArray(res.channels) ? res.channels : [];
      if (res.runtime && typeof res.runtime === 'object') {
        alerts.runtime = Object.assign({}, alerts.runtime, res.runtime);
      } else {
        var act = 0;
        for (var i = 0; i < alerts.channels.length; i++) {
          if (alerts.channels[i] && alerts.channels[i].enabled) act++;
        }
        alerts.runtime.active_channels = act;
        alerts.runtime.silenced = getAlertMuteRemainingMs() > 0;
        alerts.runtime.alerting_active = alerts.policy.enabled && act > 0 && !alerts.runtime.silenced;
      }
      syncAlertTimers();
    }

    function loadAlertConfig(silent) {
      if (alerts.configAbortController) {
        try { alerts.configAbortController.abort(); } catch (_) {}
      }
      var ctrl = typeof AbortController !== 'undefined' ? new AbortController() : null;
      alerts.configAbortController = ctrl;
      if (!silent) {
        alerts.loading = true;
        alerts.error = null;
        if (settings.mounted && settings.panelEl) renderSettingsPanel();
      }
      return apiFetch('/alerts/config', {
        ignore404: true,
        signal: ctrl ? ctrl.signal : undefined
      }).then(function (data) {
        alerts.loading = false;
        applyAlertConfigResponse(data);
        if (settings.mounted && settings.panelEl) renderSettingsPanel();
        if (sched.open) renderSchedPanel();
        return data;
      }).catch(function (err) {
        alerts.loading = false;
        if (err && err.name === 'AbortError') return null;
        if (!silent) {
          alerts.error = formatAlertActionError(err, '', '加载主动告警配置失败');
          if (settings.mounted && settings.panelEl) renderSettingsPanel();
        }
        return null;
      });
    }

    function validateAlertPolicyDraft(p) {
      if (!p || typeof p !== 'object') return '告警策略格式无效';
      var cd = Number(p.cooldown_minutes);
      if (!isFinite(cd) || cd < 5 || cd > 1440 || Math.floor(cd) !== cd) {
        return '同类告警冷却时长须为 5~1440 之间的整数分钟';
      }
      var maxH = Number(p.max_alerts_per_hour);
      if (!isFinite(maxH) || maxH < 5 || maxH > 300 || Math.floor(maxH) !== maxH) {
        return '每小时推送上限须为 5~300 之间的整数';
      }
      return financialPolicyError(p);
    }

    function saveAlertPolicy() {
      if (alerts.policySaving) return Promise.resolve(false);
      var errMsg = validateAlertPolicyDraft(alerts.policyDraft);
      if (errMsg) {
        alerts.policyStatusText = '⚠ ' + errMsg;
        alerts.policyStatusType = 'err';
        updateAlertPolicyFooterInPlace();
        return Promise.resolve(false);
      }
      alerts.policySaving = true;
      alerts.policyStatusText = '正在保存告警策略...';
      alerts.policyStatusType = 'muted';
      updateAlertPolicyFooterInPlace();

      var p = alerts.policyDraft;
      var payload = {
        enabled: !!p.enabled,
        cooldown_minutes: Number(p.cooldown_minutes),
        max_alerts_per_hour: Number(p.max_alerts_per_hour),
        send_recovery: !!p.send_recovery,
        batch_aggregate: p.batch_aggregate !== false,
        expected_policy_version: p.policy_version,
        rules: JSON.parse(JSON.stringify(p.rules))
      };

      return apiFetch('/alerts/config', {
        method: 'PUT',
        body: payload,
        ignore404: true
      }).then(function (res) {
        alerts.policySaving = false;
        alerts.policyDirty = false;
        alerts.conflict = null;
        applyAlertConfigResponse(res);
        alerts.policyStatusText = '✓ 告警策略已保存并生效';
        alerts.policyStatusType = 'ok';
        if (settings.mounted && settings.panelEl) renderSettingsPanel();
        if (sched.open) renderSchedPanel();
        return true;
      }).catch(function (err) {
        alerts.policySaving = false;
        if (err.reason === 'ALERT_POLICY_VERSION_CONFLICT') alerts.conflict = (err.data || {}).current_policy_version || '未知';
        alerts.policyStatusText = formatAlertActionError(err, '保存告警策略失败：', '网络异常');
        alerts.policyStatusType = 'err';
        if (settings.mounted && settings.panelEl) renderSettingsPanel();
        return false;
      });
    }

    function setAlertMuteMinutes(minutes) {
      if (alerts.muteBusy) return;
      var isUnmute = !minutes || minutes <= 0;
      alerts.muteBusy = isUnmute ? 'unmute' : String(minutes);
      if (settings.mounted && settings.panelEl) renderSettingsPanel();

      var silencedUntil = isUnmute ? null : new Date(Date.now() + minutes * 60 * 1000).toISOString();
      apiFetch('/alerts/config', {
        method: 'PUT',
        body: {
          silenced_until: silencedUntil,
          expected_policy_version: (alerts.policyDirty ? alerts.policyDraft : alerts.policy).policy_version
        },
        ignore404: true
      }).then(function (res) {
        alerts.muteBusy = '';
        applyAlertConfigResponse(res);
        if (res && res.policy && res.policy.policy_version) {
          alerts.policyDraft.policy_version = res.policy.policy_version;
          alerts.policyDraft.silenced_until = res.policy.silenced_until || null;
          alerts.conflict = null;
        }
        if (settings.mounted && settings.panelEl) renderSettingsPanel();
        if (sched.open) renderSchedPanel();
      }).catch(function (err) {
        alerts.muteBusy = '';
        if (err && err.reason === 'ALERT_POLICY_VERSION_CONFLICT')
          alerts.conflict = (err.data && err.data.current_policy_version) || '未知';
        alerts.policyStatusText = formatAlertActionError(err, isUnmute ? '解除静默失败：' : '设置静默失败：', '网络异常');
        alerts.policyStatusType = 'err';
        if (settings.mounted && settings.panelEl) renderSettingsPanel();
      });
    }

    function toggleAlertChannelEnabled(channelId, nextEnabled) {
      if (!channelId || alerts.toggleBusy[channelId]) return;
      var ch = null;
      for (var i = 0; i < alerts.channels.length; i++) {
        if (alerts.channels[i].id === channelId) { ch = alerts.channels[i]; break; }
      }
      if (!ch) return;
      alerts.toggleBusy[channelId] = true;
      if (settings.mounted && settings.panelEl) renderSettingsPanel();

      apiFetch('/alerts/channels/' + encodeURIComponent(channelId), {
        method: 'PUT',
        body: { type: ch.type, enabled: !!nextEnabled },
        ignore404: true
      }).then(function (updated) {
        delete alerts.toggleBusy[channelId];
        for (var j = 0; j < alerts.channels.length; j++) {
          if (alerts.channels[j].id === channelId && updated) {
            alerts.channels[j] = updated;
          }
        }
        loadAlertConfig(true);
        if (settings.mounted && settings.panelEl) renderSettingsPanel();
      }).catch(function (err) {
        delete alerts.toggleBusy[channelId];
        alerts.policyStatusText = formatAlertActionError(err, '切换通道状态失败：', '网络异常');
        alerts.policyStatusType = 'err';
        if (settings.mounted && settings.panelEl) renderSettingsPanel();
      });
    }

    function deleteAlertChannel(channelId) {
      if (!channelId || alerts.deleteBusyId) return;
      alerts.deleteBusyId = channelId;
      if (settings.mounted && settings.panelEl) renderSettingsPanel();

      apiFetch('/alerts/channels/' + encodeURIComponent(channelId), {
        method: 'DELETE',
        ignore404: true
      }).then(function () {
        alerts.deleteBusyId = '';
        alerts.confirmDeleteId = '';
        delete alerts.testResults[channelId];
        delete alerts.testCooldownUntil[channelId];
        alerts.channels = alerts.channels.filter(function (c) { return c.id !== channelId; });
        loadAlertConfig(true);
        if (settings.mounted && settings.panelEl) renderSettingsPanel();
      }).catch(function (err) {
        alerts.deleteBusyId = '';
        alerts.policyStatusText = formatAlertActionError(err, '删除通道失败：', '网络异常');
        alerts.policyStatusType = 'err';
        if (settings.mounted && settings.panelEl) renderSettingsPanel();
      });
    }

    function testAlertChannelFromCard(channelId) {
      if (!channelId || alerts.testBusy[channelId] || getChannelTestCooldownSec(channelId) > 0) return;
      alerts.testBusy[channelId] = true;
      if (settings.mounted && settings.panelEl) renderSettingsPanel();

      apiFetch('/alerts/channels/' + encodeURIComponent(channelId) + '/test', {
        method: 'POST',
        body: {},
        ignore404: true
      }).then(function (res) {
        delete alerts.testBusy[channelId];
        setChannelTestCooldown(channelId, 10);
        alerts.testResults[channelId] = {
          ok: true,
          ssrf: false,
          http_status: (res && res.http_status) || 200,
          route_scope_summary: res && res.route_scope_summary,
          latency_ms: (res && res.latency_ms) || 0,
          error_message: ''
        };
        loadAlertConfig(true);
        if (settings.mounted && settings.panelEl) renderSettingsPanel();
      }).catch(function (err) {
        delete alerts.testBusy[channelId];
        var errCode = err && err.code;
        var isSSRF = !!(err && (err.reason === 'SSRF_BLOCKED' || (err.data && err.data.error_code === 'SSRF_BLOCKED')));
        if (!isSSRF && (errCode === 429 || errCode === 502)) {
          var retrySec = (errCode === 429 && err.data && err.data.retry_after_seconds) ? err.data.retry_after_seconds : 10;
          setChannelTestCooldown(channelId, retrySec);
        }
        alerts.testResults[channelId] = {
          ok: false,
          ssrf: isSSRF,
          http_status: (err && err.data && err.data.http_status) || (err && err.code) || 0,
          latency_ms: (err && err.data && err.data.latency_ms) || 0,
          error_code: (err && err.reason) || (err && err.data && err.data.error_code) || '',
          error_message: formatAlertActionError(err, '', '发送失败')
        };
        if (settings.mounted && settings.panelEl) renderSettingsPanel();
      });
    }

    function updateAlertPolicyFooterInPlace() {
      if (!settings.panelEl) return;
      var pErr = validateAlertPolicyDraft(alerts.policyDraft);
      var stEl = settings.panelEl.querySelector('[data-s2p-alert-policy-status="1"]');
      var saveBtn = settings.panelEl.querySelector('[data-s2p-alert-policy-save="1"]');
      if (stEl) {
        var cls = 's2p-aq-alert-policy-status';
        if (pErr || alerts.policyStatusType === 'err') cls += ' s2p-aq-st-err';
        else if (alerts.policyDirty) cls += ' s2p-aq-st-warn';
        else if (alerts.policyStatusType === 'ok') cls += ' s2p-aq-st-ok';
        stEl.className = cls;
        stEl.textContent = pErr ? ('⚠ ' + pErr) : (alerts.policyDirty ? '有未保存的策略更改' : alerts.policyStatusText);
      }
      if (saveBtn) {
        saveBtn.disabled = alerts.policySaving || !alerts.policyDirty || !!pErr;
      }
      var chips = settings.panelEl.querySelectorAll('[data-s2p-alert-cd-preset]');
      for (var i = 0; i < chips.length; i++) {
        var v = parseInt(chips[i].getAttribute('data-s2p-alert-cd-preset'), 10);
        chips[i].classList.toggle('s2p-aq-active', Number(alerts.policyDraft.cooldown_minutes) === v);
      }
    }

    /* -------------------- Alert Channel Create / Edit Portal Modal -------------------- */

    function onAlertModalKeyDown(e) {
      if (!alerts.modal.open || e.key !== 'Escape') return;
      if (alerts.modal.saving || alerts.modal.testing) return;
      e.preventDefault();
      closeAlertChannelModal(false);
    }

    function openAlertChannelModal(mode, channelId, presetType, triggerEl) {
      var m = alerts.modal;
      m.mode = mode === 'edit' ? 'edit' : 'create';
      m.channelId = m.mode === 'edit' ? String(channelId || '') : '';
      m.lastFocusEl = triggerEl || document.activeElement || null;
      m.secretVisible = false;
      m.fieldErrors = Object.create(null);
      m.saving = false;
      m.testing = false;
      m.testResult = null;

      if (m.mode === 'edit') {
        var found = null;
        for (var i = 0; i < alerts.channels.length; i++) {
          if (alerts.channels[i].id === m.channelId) { found = alerts.channels[i]; break; }
        }
        if (!found) return;
        m.draft = {
          type: found.type || 'feishu',
          name: found.name || '',
          enabled: found.enabled !== false,
          min_severity: found.min_severity === 'critical' ? 'critical' : 'high',
          webhook_url: '',
          secret: '',
          clear_secret: false,
          bot_token: '',
          chat_id: found.chat_id || '',
          thread_id: found.thread_id ? String(found.thread_id) : '',
          api_base_url: found.api_base_url || '',
          auth_mode: found.auth_mode || (found.has_secret ? 'hmac' : 'none'),
          has_webhook_url: !!found.has_webhook_url,
          webhook_url_masked: found.webhook_url_masked || '',
          has_secret: !!found.has_secret,
          secret_masked: found.secret_masked || '',
          has_bot_token: !!found.has_bot_token,
          bot_token_masked: found.bot_token_masked || ''
        };
      } else {
        var initType = (presetType && ALERT_CHANNEL_META[presetType]) ? presetType : 'feishu';
        m.draft = {
          type: initType,
          name: '',
          enabled: true,
          min_severity: 'high',
          webhook_url: '',
          secret: '',
          clear_secret: false,
          bot_token: '',
          chat_id: '',
          thread_id: '',
          api_base_url: '',
          auth_mode: 'none',
          has_webhook_url: false,
          webhook_url_masked: '',
          has_secret: false,
          secret_masked: '',
          has_bot_token: false,
          bot_token_masked: ''
        };
      }

      m.draft.route_scope = routeDraft(found && found.route_scope);
      m.routeOpen = false;
      m.open = true;
      document.removeEventListener('keydown', onAlertModalKeyDown);
      document.addEventListener('keydown', onAlertModalKeyDown);
      renderAlertChannelModal(true);
    }

    function closeAlertChannelModal(skipFocusRestore) {
      var m = alerts.modal;
      var restoreEl = m.lastFocusEl;
      m.open = false;
      m.saving = false;
      m.testing = false;
      m.lastFocusEl = null;
      document.removeEventListener('keydown', onAlertModalKeyDown);
      if (m.el) {
        m.el.remove();
        m.el = null;
      }
      if (!skipFocusRestore && restoreEl && restoreEl.isConnected && typeof restoreEl.focus === 'function') {
        try { restoreEl.focus(); } catch (_) {}
      }
    }

    function validateAlertModalDraft(d, isEdit) {
      var errs = Object.create(null);
      if (!d) return errs;
      var name = String(d.name || '').trim();
      if (!name) {
        errs.name = '请输入通道名称（例如：核心运维值班群）';
      } else if (name.length > 48) {
        errs.name = '通道名称不能超过 48 个字符';
      }

      if (d.type === 'feishu' || d.type === 'dingtalk' || d.type === 'webhook') {
        var u = String(d.webhook_url || '').trim();
        if (!u && !(isEdit && d.has_webhook_url)) {
          errs.webhook_url = '请输入合法的 Webhook URL';
        } else if (u && !/^https?:\/\/\S+$/i.test(u)) {
          errs.webhook_url = 'URL 须以 https:// 或 http:// 开头';
        }
        if (d.type === 'webhook' && !(isEdit && d.clear_secret) && (d.auth_mode === 'hmac' || d.auth_mode === 'bearer')) {
          var sec = String(d.secret || '').trim();
          var kept = isEdit && d.has_secret;
          if (!sec && !kept) {
            errs.secret = d.auth_mode === 'bearer' ? '请填写 Bearer Token' : '请填写 HMAC Signing Secret';
          }
        }
      } else if (d.type === 'telegram') {
        var tok = String(d.bot_token || '').trim();
        if (!tok && !(isEdit && d.has_bot_token)) {
          errs.bot_token = '请填写 Telegram Bot Token';
        } else if (tok && /[\s/?#]/.test(tok)) {
          errs.bot_token = 'Bot Token 不得包含空白或 URL 特殊字符';
        }
        var cid = String(d.chat_id || '').trim();
        if (!cid) {
          errs.chat_id = '请填写 Telegram Chat ID';
        } else if (!/^(?:-?[0-9]{1,20}|@[A-Za-z0-9_]{5,64})$/.test(cid)) {
          errs.chat_id = 'Chat ID 须为数字（可带负号）或 @channel_name';
        }
        var tid = String(d.thread_id || '').trim();
        if (tid && !/^[1-9][0-9]*$/.test(tid)) {
          errs.thread_id = 'Topic / Thread ID 须为正整数';
        }
      }
      return errs;
    }

    function buildAlertChannelPayloadFromDraft(d, isEdit) {
      var payload = {
        route_scope: routeDraft(d.route_scope),
        name: String(d.name || '').trim(),
        type: d.type,
        enabled: !!d.enabled,
        min_severity: d.min_severity === 'critical' ? 'critical' : 'high'
      };
      if (d.type === 'telegram') {
        if (String(d.bot_token || '').trim()) payload.bot_token = String(d.bot_token).trim();
        payload.chat_id = String(d.chat_id || '').trim();
        var tidStr = String(d.thread_id || '').trim();
        payload.thread_id = tidStr ? parseInt(tidStr, 10) : 0;
        payload.api_base_url = String(d.api_base_url || '').trim();
      } else {
        if (String(d.webhook_url || '').trim()) payload.webhook_url = String(d.webhook_url).trim();
        if (d.type === 'webhook') {
          payload.auth_mode = (isEdit && d.clear_secret) ? 'none' : (d.auth_mode || 'none');
        }
        if (isEdit && d.clear_secret) {
          payload.clear_secret = true;
        } else if (String(d.secret || '').trim()) {
          payload.secret = String(d.secret).trim();
        }
      }
      return payload;
    }

    function submitAlertChannelModal() {
      var m = alerts.modal;
      if (!m.open || m.saving || m.testing) return;
      var isEdit = m.mode === 'edit';
      m.fieldErrors = validateAlertModalDraft(m.draft, isEdit);
      if (Object.keys(m.fieldErrors).length > 0) {
        renderAlertChannelModal(false);
        focusFirstAlertModalError();
        return;
      }

      var payload = buildAlertChannelPayloadFromDraft(m.draft, isEdit);
      m.saving = true;
      m.testResult = null;
      renderAlertChannelModal(false);

      var url = isEdit
        ? ('/alerts/channels/' + encodeURIComponent(m.channelId))
        : '/alerts/channels';
      apiFetch(url, {
        method: isEdit ? 'PUT' : 'POST',
        body: payload,
        ignore404: true
      }).then(function () {
        m.saving = false;
        closeAlertChannelModal(false);
        loadAlertConfig(true);
      }).catch(function (err) {
        m.saving = false;
        var isSSRF = !!(err && (err.reason === 'SSRF_BLOCKED' || (err.data && err.data.error_code === 'SSRF_BLOCKED')));
        m.testResult = {
          ok: false,
          isSaveError: true,
          ssrf: isSSRF,
          http_status: (err && err.code) || 400,
          latency_ms: 0,
          error_code: (err && err.reason) || (err && err.data && err.data.error_code) || '',
          error_message: formatAlertActionError(err, '', '保存通道失败')
        };
        renderAlertChannelModal(false);
      });
    }

    function testAlertChannelFromModal() {
      var m = alerts.modal;
      if (!m.open || m.saving || m.testing) return;
      var cdKey = m.mode === 'edit' ? m.channelId : '_draft';
      if (getChannelTestCooldownSec(cdKey) > 0) return;

      var isEdit = m.mode === 'edit';
      m.fieldErrors = validateAlertModalDraft(m.draft, isEdit);
      if (Object.keys(m.fieldErrors).length > 0) {
        renderAlertChannelModal(false);
        focusFirstAlertModalError();
        return;
      }

      var payload = buildAlertChannelPayloadFromDraft(m.draft, isEdit);
      m.testing = true;
      m.testResult = null;
      renderAlertChannelModal(false);

      apiFetch('/alerts/channels/' + encodeURIComponent(cdKey) + '/test', {
        method: 'POST',
        body: payload,
        ignore404: true
      }).then(function (res) {
        m.testing = false;
        setChannelTestCooldown(cdKey, 10);
        m.testResult = {
          ok: true,
          ssrf: false,
          http_status: (res && res.http_status) || 200,
          route_scope_summary: res && res.route_scope_summary,
          latency_ms: (res && res.latency_ms) || 0,
          error_message: ''
        };
        renderAlertChannelModal(false);
      }).catch(function (err) {
        m.testing = false;
        var errCode = err && err.code;
        var isSSRF = !!(err && (err.reason === 'SSRF_BLOCKED' || (err.data && err.data.error_code === 'SSRF_BLOCKED')));
        if (!isSSRF && (errCode === 429 || errCode === 502)) {
          var retrySec = (errCode === 429 && err.data && err.data.retry_after_seconds) ? err.data.retry_after_seconds : 10;
          setChannelTestCooldown(cdKey, retrySec);
        }
        m.testResult = {
          ok: false,
          ssrf: isSSRF,
          http_status: (err && err.data && err.data.http_status) || (err && err.code) || 0,
          latency_ms: (err && err.data && err.data.latency_ms) || 0,
          error_code: (err && err.reason) || (err && err.data && err.data.error_code) || '',
          error_message: formatAlertActionError(err, '', '发送失败')
        };
        renderAlertChannelModal(false);
      });
    }

    function focusFirstAlertModalError() {
      var m = alerts.modal;
      if (!m.el) return;
      var bad = m.el.querySelector('[aria-invalid="true"]');
      if (bad && typeof bad.focus === 'function') {
        try {
          if (typeof bad.scrollIntoView === 'function') bad.scrollIntoView({ block: 'nearest' });
          bad.focus();
        } catch (_) {}
      }
    }

    function renderAlertChannelIconSvg(type) {
      if (type === 'feishu') {
        return '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M22 2L11 13"/><path d="M22 2l-7 20-4-9-9-4 20-7z"/></svg>';
      }
      if (type === 'dingtalk') {
        return '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polygon points="13 2 3 14 12 14 11 22 21 10 12 10 13 2"/></svg>';
      }
      if (type === 'telegram') {
        return '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21.5 3.5L2.5 11l6.5 2.5L18 7l-6.5 8.5V20l3.5-3 4.5 2.5 2-16z"/></svg>';
      }
      return '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71"/><path d="M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71"/></svg>';
    }

    function renderAlertTestFeedbackHtml(res, dismissAttr) {
      if (!res) return '';
      var closeBtn = dismissAttr
        ? '<button type="button" class="s2p-aq-alert-test-close" ' + dismissAttr + ' aria-label="关闭提示">×</button>'
        : '';
      if (res.ssrf) {
        return '<div class="s2p-aq-alert-test-card s2p-aq-alert-test-ssrf" role="alert">' +
          '<div class="s2p-aq-alert-test-body">' +
            '<div class="s2p-aq-alert-test-head"><span>🛡 目标地址已被安全策略拦截（SSRF_BLOCKED）</span></div>' +
            '<div class="s2p-aq-alert-test-desc">系统禁止向内网私网段（10.x / 172.16.x / 192.168.x）、本机回环（localhost / 127.0.0.1）、链路本地或云主机元数据地址推送告警。请更换为公网 HTTPS Webhook 地址，或在受控内网环境中核对插件允许列表配置。</div>' +
          '</div>' + closeBtn + '</div>';
      }
      if (res.ok) {
        return '<div class="s2p-aq-alert-test-card s2p-aq-alert-test-ok" role="status">' +
          '<div class="s2p-aq-alert-test-body">' +
            '<div class="s2p-aq-alert-test-head">' +
              '<span>✓ 测试消息发送成功</span>' +
              '<span>· HTTP ' + escapeHtml(res.http_status || 200) + '</span>' +
              '<span>· ' + escapeHtml(res.latency_ms || 0) + 'ms</span>' +
            '</div>' +
            '<div class="s2p-aq-alert-test-desc">目标通道已正常接收测试卡片，可直接保存启用。' + (res.route_scope_summary ? '当前路由范围：' + escapeHtml(res.route_scope_summary) : '') + '</div>' +
          '</div>' + closeBtn + '</div>';
      }
      var excerpt = String(res.error_message || '未知错误');
      if (excerpt.length > 160) excerpt = excerpt.slice(0, 160) + '…';
      var failTitle = res.isSaveError ? '✕ 保存通道失败' : '✕ 测试发送失败';
      return '<div class="s2p-aq-alert-test-card s2p-aq-alert-test-fail" role="alert">' +
        '<div class="s2p-aq-alert-test-body">' +
          '<div class="s2p-aq-alert-test-head">' +
            '<span>' + failTitle + '</span>' +
            (res.http_status ? '<span>· HTTP ' + escapeHtml(res.http_status) + '</span>' : '') +
            (res.latency_ms ? '<span>· ' + escapeHtml(res.latency_ms) + 'ms</span>' : '') +
          '</div>' +
          '<div class="s2p-aq-alert-test-desc">' + escapeHtml(excerpt) + '</div>' +
        '</div>' + closeBtn + '</div>';
    }

    function renderAlertChannelModal(autoFocus) {
      var m = alerts.modal;
      if (!m.open || !m.draft) return;
      var portal = ensurePortal();
      if (!m.el || !m.el.isConnected) {
        m.el = document.createElement('div');
        m.el.className = 's2p-aq-modal-backdrop s2p-aq-alert-modal-backdrop';
        m.el.setAttribute('data-s2p-plugin', PLUGIN_ID);
        m.el.addEventListener('click', onAlertModalClick);
        m.el.addEventListener('input', onAlertModalInput);
        m.el.addEventListener('change', onAlertModalInput);
        portal.appendChild(m.el);
      }

      var d = m.draft;
      var isEdit = m.mode === 'edit';
      var errs = m.fieldErrors || {};
      var meta = ALERT_CHANNEL_META[d.type] || ALERT_CHANNEL_META.webhook;
      var cdKey = isEdit ? m.channelId : '_draft';
      var cdSec = getChannelTestCooldownSec(cdKey);
      var testBtnCls = 's2p-aq-btn s2p-aq-alert-btn' + (cdSec > 0 && !m.testing ? ' s2p-aq-alert-btn-cooldown' : '');
      var testBtnText = m.testing ? '⟳ 发送中...' : (cdSec > 0 ? ('冷却 ' + cdSec + 's') : '发送测试');

      var typeSelectorHtml = isEdit
        ? '<div class="s2p-aq-alert-locked-ch">' +
            '<span class="s2p-aq-alert-ch-badge ' + meta.cls + '">' + renderAlertChannelIconSvg(d.type) + '<span>' + escapeHtml(meta.label) + '</span></span>' +
            '<span>渠道类型创建后不可变更；如需更换渠道请新增通道</span>' +
          '</div>'
        : '<div class="s2p-aq-alert-ch-picker" role="radiogroup" aria-label="选择推送渠道">' +
            ALERT_CHANNEL_TYPES.map(function (tp) {
              var cm = ALERT_CHANNEL_META[tp];
              var act = d.type === tp;
              return '<button type="button" class="s2p-aq-alert-ch-opt' + (act ? ' s2p-aq-active' : '') + '" data-s2p-alert-m-type="' + tp + '" aria-pressed="' + (act ? 'true' : 'false') + '">' +
                renderAlertChannelIconSvg(tp) +
                '<span>' + escapeHtml(cm.fullLabel) + '</span>' +
              '</button>';
            }).join('') +
          '</div>';

      var dynamicFieldsHtml = '';
      if (d.type === 'feishu' || d.type === 'dingtalk') {
        var urlPh = isEdit && d.has_webhook_url
          ? ('已保存 (' + d.webhook_url_masked + ')，留空保持不变')
          : (d.type === 'feishu' ? 'https://open.feishu.cn/open-apis/bot/v2/hook/...' : 'https://oapi.dingtalk.com/robot/send?access_token=...');
        var secLabel = d.type === 'feishu' ? '签名校验密钥 Secret（可选）' : '加签密钥 Secret（可选）';
        var secPh = d.clear_secret
          ? '保存后将清空该密钥'
          : (isEdit && d.has_secret ? '已安全加密保存，留空保持不变' : (d.type === 'dingtalk' ? '通常以 SEC 开头' : '开启机器人签名校验时填写'));
        dynamicFieldsHtml =
          '<div class="s2p-aq-alert-form-field">' +
            '<div class="s2p-aq-alert-field-label-row">' +
              '<label class="s2p-aq-alert-field-label" for="s2p-alert-m-url">Webhook URL<span class="s2p-aq-alert-req">*</span></label>' +
              (isEdit && d.has_webhook_url ? '<span class="s2p-aq-alert-saved-pill">🔒 已安全保存</span>' : '') +
            '</div>' +
            '<input id="s2p-alert-m-url" type="text" class="s2p-aq-alert-input s2p-aq-mono" data-s2p-alert-m-field="webhook_url" value="' + escapeHtml(d.webhook_url) + '" placeholder="' + escapeHtml(urlPh) + '" autocomplete="off" spellcheck="false"' + (errs.webhook_url ? ' aria-invalid="true"' : '') + ' />' +
            (errs.webhook_url ? '<div class="s2p-aq-alert-field-err">' + escapeHtml(errs.webhook_url) + '</div>' : '') +
          '</div>' +
          '<div class="s2p-aq-alert-form-field">' +
            '<div class="s2p-aq-alert-field-label-row">' +
              '<label class="s2p-aq-alert-field-label" for="s2p-alert-m-secret">' + escapeHtml(secLabel) + '</label>' +
              (isEdit && d.has_secret ? '<span class="s2p-aq-alert-saved-pill">🔒 已安全加密保存' + (d.secret_masked ? ' (' + escapeHtml(d.secret_masked) + ')' : '') + '</span>' : '') +
            '</div>' +
            '<div class="s2p-aq-alert-secret-wrap">' +
              '<input id="s2p-alert-m-secret" type="' + (m.secretVisible ? 'text' : 'password') + '" class="s2p-aq-alert-input s2p-aq-mono" data-s2p-alert-m-field="secret" value="' + escapeHtml(d.secret) + '" placeholder="' + escapeHtml(secPh) + '" autocomplete="new-password" spellcheck="false"' + (d.clear_secret ? ' disabled' : '') + (errs.secret ? ' aria-invalid="true"' : '') + ' />' +
              '<button type="button" class="s2p-aq-btn s2p-aq-alert-btn" data-s2p-alert-m-toggle-sec="1"' + (d.clear_secret ? ' disabled' : '') + '>' + (m.secretVisible ? '隐藏' : '显示') + '</button>' +
            '</div>' +
            (isEdit && d.has_secret
              ? '<label class="s2p-aq-alert-clear-secret-row">' +
                  '<input type="checkbox" data-s2p-alert-clear-secret="secret"' + (d.clear_secret ? ' checked' : '') + ' />' +
                  '<span>清空已保存的密钥（保存后不再携带签名/鉴权）</span>' +
                '</label>' +
                (d.clear_secret ? '<div class="s2p-aq-alert-clear-warn">保存后将永久移除当前加密密钥</div>' : '')
              : '') +
          '</div>';
      } else if (d.type === 'telegram') {
        var tokPh = isEdit && d.has_bot_token ? '已安全加密保存，留空保持不变' : '例如：123456789:ABC-DEF...';
        dynamicFieldsHtml =
          '<div class="s2p-aq-alert-form-field">' +
            '<div class="s2p-aq-alert-field-label-row">' +
              '<label class="s2p-aq-alert-field-label" for="s2p-alert-m-token">Bot Token<span class="s2p-aq-alert-req">*</span></label>' +
              (isEdit && d.has_bot_token ? '<span class="s2p-aq-alert-saved-pill">🔒 已安全加密保存' + (d.bot_token_masked ? ' (' + escapeHtml(d.bot_token_masked) + ')' : '') + '</span>' : '') +
            '</div>' +
            '<div class="s2p-aq-alert-secret-wrap">' +
              '<input id="s2p-alert-m-token" type="' + (m.secretVisible ? 'text' : 'password') + '" class="s2p-aq-alert-input s2p-aq-mono" data-s2p-alert-m-field="bot_token" value="' + escapeHtml(d.bot_token) + '" placeholder="' + escapeHtml(tokPh) + '" autocomplete="new-password" spellcheck="false"' + (errs.bot_token ? ' aria-invalid="true"' : '') + ' />' +
              '<button type="button" class="s2p-aq-btn s2p-aq-alert-btn" data-s2p-alert-m-toggle-sec="1">' + (m.secretVisible ? '隐藏' : '显示') + '</button>' +
            '</div>' +
            (errs.bot_token ? '<div class="s2p-aq-alert-field-err">' + escapeHtml(errs.bot_token) + '</div>' : '') +
          '</div>' +
          '<div class="s2p-aq-alert-form-field">' +
            '<label class="s2p-aq-alert-field-label" for="s2p-alert-m-chatid">Chat ID<span class="s2p-aq-alert-req">*</span></label>' +
            '<input id="s2p-alert-m-chatid" type="text" class="s2p-aq-alert-input s2p-aq-mono" data-s2p-alert-m-field="chat_id" value="' + escapeHtml(d.chat_id) + '" placeholder="支持负群组 ID 如 -100192837465 或 @channel" autocomplete="off" spellcheck="false"' + (errs.chat_id ? ' aria-invalid="true"' : '') + ' />' +
            (errs.chat_id ? '<div class="s2p-aq-alert-field-err">' + escapeHtml(errs.chat_id) + '</div>' : '') +
          '</div>' +
          '<div class="s2p-aq-alert-form-field">' +
            '<label class="s2p-aq-alert-field-label" for="s2p-alert-m-thread">Topic / Thread ID（可选）</label>' +
            '<input id="s2p-alert-m-thread" type="text" class="s2p-aq-alert-input s2p-aq-mono" data-s2p-alert-m-field="thread_id" value="' + escapeHtml(d.thread_id) + '" placeholder="超级群话题分区正整数 ID（留空发往主群）" autocomplete="off" spellcheck="false"' + (errs.thread_id ? ' aria-invalid="true"' : '') + ' />' +
            (errs.thread_id ? '<div class="s2p-aq-alert-field-err">' + escapeHtml(errs.thread_id) + '</div>' : '') +
          '</div>';
      } else {
        var whUrlPh = isEdit && d.has_webhook_url
          ? ('已保存 (' + d.webhook_url_masked + ')，留空保持不变')
          : 'https://example.com/alerts';
        var showWhSec = d.auth_mode === 'bearer' || d.auth_mode === 'hmac';
        var whSecLbl = d.auth_mode === 'bearer' ? 'Bearer Token' : 'HMAC Signing Secret';
        var whSecPh = d.clear_secret
          ? '保存后将清空该密钥'
          : (isEdit && d.has_secret ? '已安全加密保存，留空保持不变' : (d.auth_mode === 'bearer' ? '输入 Bearer Token' : '输入 HMAC-SHA256 签名密钥'));
        dynamicFieldsHtml =
          '<div class="s2p-aq-alert-form-field">' +
            '<div class="s2p-aq-alert-field-label-row">' +
              '<label class="s2p-aq-alert-field-label" for="s2p-alert-m-url">目标 JSON URL<span class="s2p-aq-alert-req">*</span></label>' +
              (isEdit && d.has_webhook_url ? '<span class="s2p-aq-alert-saved-pill">🔒 已安全保存</span>' : '') +
            '</div>' +
            '<input id="s2p-alert-m-url" type="text" class="s2p-aq-alert-input s2p-aq-mono" data-s2p-alert-m-field="webhook_url" value="' + escapeHtml(d.webhook_url) + '" placeholder="' + escapeHtml(whUrlPh) + '" autocomplete="off" spellcheck="false"' + (errs.webhook_url ? ' aria-invalid="true"' : '') + ' />' +
            (errs.webhook_url ? '<div class="s2p-aq-alert-field-err">' + escapeHtml(errs.webhook_url) + '</div>' : '') +
          '</div>' +
          '<div class="s2p-aq-alert-form-field">' +
            '<span class="s2p-aq-alert-field-label">鉴权方式<span class="s2p-aq-alert-req">*</span></span>' +
            '<div class="s2p-aq-alert-seg-row s2p-aq-alert-seg-row-3">' +
              '<button type="button" class="s2p-aq-alert-seg-btn' + (d.auth_mode === 'none' ? ' s2p-aq-active' : '') + '" data-s2p-alert-m-auth="none">无鉴权</button>' +
              '<button type="button" class="s2p-aq-alert-seg-btn' + (d.auth_mode === 'bearer' ? ' s2p-aq-active' : '') + '" data-s2p-alert-m-auth="bearer">Bearer Token</button>' +
              '<button type="button" class="s2p-aq-alert-seg-btn' + (d.auth_mode === 'hmac' ? ' s2p-aq-active' : '') + '" data-s2p-alert-m-auth="hmac">HMAC-SHA256</button>' +
            '</div>' +
          '</div>' +
          (showWhSec
            ? '<div class="s2p-aq-alert-form-field">' +
                '<div class="s2p-aq-alert-field-label-row">' +
                  '<label class="s2p-aq-alert-field-label" for="s2p-alert-m-secret">' + escapeHtml(whSecLbl) + '<span class="s2p-aq-alert-req">*</span></label>' +
                  (isEdit && d.has_secret ? '<span class="s2p-aq-alert-saved-pill">🔒 已安全加密保存' + (d.secret_masked ? ' (' + escapeHtml(d.secret_masked) + ')' : '') + '</span>' : '') +
                '</div>' +
                '<div class="s2p-aq-alert-secret-wrap">' +
                  '<input id="s2p-alert-m-secret" type="' + (m.secretVisible ? 'text' : 'password') + '" class="s2p-aq-alert-input s2p-aq-mono" data-s2p-alert-m-field="secret" value="' + escapeHtml(d.secret) + '" placeholder="' + escapeHtml(whSecPh) + '" autocomplete="new-password" spellcheck="false"' + (d.clear_secret ? ' disabled' : '') + (errs.secret ? ' aria-invalid="true"' : '') + ' />' +
                  '<button type="button" class="s2p-aq-btn s2p-aq-alert-btn" data-s2p-alert-m-toggle-sec="1"' + (d.clear_secret ? ' disabled' : '') + '>' + (m.secretVisible ? '隐藏' : '显示') + '</button>' +
                '</div>' +
                (d.auth_mode === 'hmac' ? '<div class="s2p-aq-alert-field-hint">请求头携带 X-S2P-Timestamp 与 X-S2P-Signature: sha256=HMAC(secret, ts + "." + rawBody)</div>' : '') +
                (errs.secret ? '<div class="s2p-aq-alert-field-err">' + escapeHtml(errs.secret) + '</div>' : '') +
                (isEdit && d.has_secret
                  ? '<label class="s2p-aq-alert-clear-secret-row">' +
                      '<input type="checkbox" data-s2p-alert-clear-secret="secret"' + (d.clear_secret ? ' checked' : '') + ' />' +
                      '<span>清空已保存的密钥（保存后自动切为无鉴权）</span>' +
                    '</label>' +
                    (d.clear_secret ? '<div class="s2p-aq-alert-clear-warn">保存后将永久移除当前加密密钥</div>' : '')
                  : '') +
              '</div>'
            : '');
      }

      var hasErrors = Object.keys(validateAlertModalDraft(d, isEdit)).length > 0;
      m.el.innerHTML =
        '<div class="s2p-aq-alert-modal" role="dialog" aria-modal="true" aria-labelledby="s2p-alert-modal-title">' +
          '<div class="s2p-aq-alert-modal-head">' +
            '<h3 class="s2p-aq-alert-modal-title" id="s2p-alert-modal-title">' + (isEdit ? '编辑告警通道' : '新增告警通道') + '</h3>' +
            '<button type="button" class="s2p-aq-close-btn" data-s2p-alert-m-close="1" aria-label="关闭"' + ((m.saving || m.testing) ? ' disabled' : '') + '>×</button>' +
          '</div>' +
          '<div class="s2p-aq-alert-modal-body">' +
            typeSelectorHtml +
            '<div class="s2p-aq-alert-form-field">' +
              '<label class="s2p-aq-alert-field-label" for="s2p-alert-m-name">通道名称<span class="s2p-aq-alert-req">*</span></label>' +
              '<input id="s2p-alert-m-name" type="text" maxlength="48" class="s2p-aq-alert-input" data-s2p-alert-m-field="name" value="' + escapeHtml(d.name) + '" placeholder="例如：核心运维值班群" autocomplete="off"' + (errs.name ? ' aria-invalid="true"' : '') + ' />' +
              (errs.name ? '<div class="s2p-aq-alert-field-err">' + escapeHtml(errs.name) + '</div>' : '') +
            '</div>' +
            dynamicFieldsHtml +
            '<div class="s2p-aq-alert-form-field">' +
              '<span class="s2p-aq-alert-field-label">订阅告警级别<span class="s2p-aq-alert-req">*</span></span>' +
              '<div class="s2p-aq-alert-seg-row">' +
                '<button type="button" class="s2p-aq-alert-seg-btn' + (d.min_severity !== 'critical' ? ' s2p-aq-active' : '') + '" data-s2p-alert-m-sev="high">全部 P0 / P1（推荐）</button>' +
                '<button type="button" class="s2p-aq-alert-seg-btn' + (d.min_severity === 'critical' ? ' s2p-aq-active' : '') + '" data-s2p-alert-m-sev="critical">仅 P0 紧急故障</button>' +
              '</div>' +
            '</div>' +
            routeBox(d) +
            '<div class="s2p-aq-sp-row" style="padding:4px 0;border-bottom:none;">' +
              '<div class="s2p-aq-sp-row-info">' +
                '<span class="s2p-aq-alert-field-label">' + (isEdit ? '启用该通道' : '创建后立即启用') + '</span>' +
                '<span class="s2p-aq-alert-field-hint">关闭后保留配置与密钥，但暂停向该通道外发消息。</span>' +
              '</div>' +
              '<label class="s2p-aq-switch s2p-aq-switch-sm">' +
                '<input type="checkbox" data-s2p-alert-m-field="enabled"' + (d.enabled ? ' checked' : '') + ' />' +
                '<span class="s2p-aq-switch-track"><span class="s2p-aq-switch-thumb"></span></span>' +
              '</label>' +
            '</div>' +
            renderAlertTestFeedbackHtml(m.testResult, 'data-s2p-alert-m-dismiss-test="1"') +
          '</div>' +
          '<div class="s2p-aq-alert-modal-foot">' +
            '<button type="button" class="' + testBtnCls + '" data-s2p-alert-m-test="1" data-s2p-alert-cd-key="' + escapeHtml(cdKey) + '"' + ((m.testing || m.saving || cdSec > 0) ? ' disabled' : '') + '>' + escapeHtml(testBtnText) + '</button>' +
            '<div class="s2p-aq-alert-modal-foot-right">' +
              '<button type="button" class="s2p-aq-btn" data-s2p-alert-m-close="1"' + ((m.saving || m.testing) ? ' disabled' : '') + '>取消</button>' +
              '<button type="button" class="s2p-aq-btn s2p-aq-btn-primary" data-s2p-alert-m-save="1"' + ((m.saving || m.testing || hasErrors) ? ' disabled' : '') + '>' + (m.saving ? '保存中...' : '保存通道') + '</button>' +
            '</div>' +
          '</div>' +
        '</div>';

      if (autoFocus) {
        try {
          var firstInput = m.el.querySelector('#s2p-alert-m-name');
          if (firstInput && typeof firstInput.focus === 'function') firstInput.focus();
        } catch (_) {}
      }
    }

    function updateAlertModalSaveDisabledInPlace() {
      var m = alerts.modal;
      if (!m.el || !m.draft) return;
      var hasErrors = Object.keys(validateAlertModalDraft(m.draft, m.mode === 'edit')).length > 0;
      var btn = m.el.querySelector('[data-s2p-alert-m-save="1"]');
      if (btn) btn.disabled = m.saving || m.testing || hasErrors;
    }

    function onAlertModalInput(e) {
      var m = alerts.modal;
      if (!m.open || !m.draft) return;
      var target = e.target;
      if (!target || typeof target.getAttribute !== 'function') return;

      if (target.getAttribute('data-route-add') || target.getAttribute('data-route-global')) {
        if (e.type === 'change') routeUpdate(m, target.getAttribute('data-route-add') ? 'add' : 'global', target.getAttribute('data-route-add') ? target.value : target.checked);
        return;
      }
      var clearSec = target.getAttribute('data-s2p-alert-clear-secret');
      if (clearSec) {
        if (e.type === 'input') return;
        m.draft.clear_secret = !!target.checked;
        if (m.draft.clear_secret) {
          m.draft.secret = '';
        }
        delete m.fieldErrors.secret;
        renderAlertChannelModal(false);
        return;
      }

      var f = target.getAttribute('data-s2p-alert-m-field');
      if (!f) return;
      if (f === 'enabled') {
        if (e.type === 'input') return;
        m.draft.enabled = !!target.checked;
        return;
      }
      m.draft[f] = target.value;
      if (m.fieldErrors[f]) {
        delete m.fieldErrors[f];
        target.removeAttribute('aria-invalid');
        var errNode = target.closest('.s2p-aq-alert-form-field') && target.closest('.s2p-aq-alert-form-field').querySelector('.s2p-aq-alert-field-err');
        if (errNode) errNode.remove();
      }
      updateAlertModalSaveDisabledInPlace();
    }

    function onAlertModalClick(e) {
      var m = alerts.modal;
      if (!m.open) return;
      var target = e.target;
      if (!target || typeof target.closest !== 'function') return;

      var routeBtn = target.closest('[data-route-platform]') || target.closest('[data-route-remove]');
      if (routeBtn) {
        var platform = routeBtn.getAttribute('data-route-platform');
        routeUpdate(m, platform ? 'platform' : 'remove', platform || routeBtn.getAttribute('data-route-remove'));
        return;
      }
      if (target === m.el || target.closest('[data-s2p-alert-m-close]')) {
        if (!m.saving && !m.testing) closeAlertChannelModal(false);
        return;
      }
      var typeBtn = target.closest('[data-s2p-alert-m-type]');
      if (typeBtn && m.mode === 'create') {
        var nextType = typeBtn.getAttribute('data-s2p-alert-m-type');
        if (nextType && ALERT_CHANNEL_META[nextType] && nextType !== m.draft.type) {
          m.draft.type = nextType;
          m.fieldErrors = Object.create(null);
          m.testResult = null;
          renderAlertChannelModal(false);
        }
        return;
      }
      var authBtn = target.closest('[data-s2p-alert-m-auth]');
      if (authBtn) {
        var nextAuth = authBtn.getAttribute('data-s2p-alert-m-auth');
        if (nextAuth && nextAuth !== m.draft.auth_mode) {
          m.draft.auth_mode = nextAuth;
          if (nextAuth === 'none') {
            m.draft.secret = '';
            m.draft.clear_secret = false;
          }
          delete m.fieldErrors.secret;
          renderAlertChannelModal(false);
        }
        return;
      }
      var sevBtn = target.closest('[data-s2p-alert-m-sev]');
      if (sevBtn) {
        var nextSev = sevBtn.getAttribute('data-s2p-alert-m-sev');
        if (nextSev === 'high' || nextSev === 'critical') {
          m.draft.min_severity = nextSev;
          renderAlertChannelModal(false);
        }
        return;
      }
      if (target.closest('[data-s2p-alert-m-toggle-sec]')) {
        m.secretVisible = !m.secretVisible;
        renderAlertChannelModal(false);
        return;
      }
      if (target.closest('[data-s2p-alert-m-dismiss-test]')) {
        m.testResult = null;
        renderAlertChannelModal(false);
        return;
      }
      if (target.closest('[data-s2p-alert-m-test]')) {
        testAlertChannelFromModal();
        return;
      }
      if (target.closest('[data-s2p-alert-m-save]')) {
        submitAlertChannelModal();
      }
    }

    /* -------------------- Settings Card 5 HTML Renderer -------------------- */

    function renderSettingsCard5AlertsHtml(scCfg) {
      var pol = alerts.policyDraft || cloneDefaultAlertPolicy();
      var channels = Array.isArray(alerts.channels) ? alerts.channels : [];
      var activeCount = 0;
      for (var i = 0; i < channels.length; i++) {
        if (channels[i] && channels[i].enabled) activeCount++;
      }
      var muteRem = getAlertMuteRemainingMs();
      var isMuted = muteRem > 0;
      var isDryRun = !(scCfg && scCfg.scheduling && scCfg.scheduling.mode === 'auto');

      var badgeCls = 's2p-aq-alert-st-off';
      var badgeText = '未开启';
      if (isMuted) {
        badgeCls = 's2p-aq-alert-st-mute';
        badgeText = '静默中';
      } else if (pol.enabled && activeCount > 0) {
        badgeCls = 's2p-aq-alert-st-on';
        badgeText = '运行中 · ' + activeCount + ' 通道';
      } else if (pol.enabled && activeCount === 0) {
        badgeCls = 's2p-aq-alert-st-warn';
        badgeText = '待配置通道';
      }

      // Zone A: dry_run banner + mute bar
      var dryRunHtml = isDryRun
        ? '<div class="s2p-aq-alert-dryrun-banner">' +
            '<div class="s2p-aq-alert-dryrun-main">' +
              '<svg class="s2p-aq-alert-dryrun-ico" width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="10"/><line x1="12" y1="16" x2="12" y2="12"/><line x1="12" y1="8" x2="12.01" y2="8"/></svg>' +
              '<span>当前调度处于干跑模式（dry_run）：即使处于干跑模式，开启后仍会周期只读巡检并推送高危告警，绝不自动改写 Sub2API 账号配置。</span>' +
            '</div>' +
            '<span class="s2p-aq-alert-dryrun-tag">只读巡检 · 零写副作用</span>' +
          '</div>'
        : '';

      var muteBarHtml = isMuted
        ? '<div class="s2p-aq-alert-mute-bar s2p-aq-alert-mute-active">' +
            '<div class="s2p-aq-alert-mute-info">' +
              '<div class="s2p-aq-alert-mute-title"><span>🔕 维护静默生效中 · 剩余 </span><span class="s2p-aq-alert-mute-countdown" data-s2p-alert-mute-countdown="card">' + escapeHtml(formatAlertHMS(muteRem)) + '</span></div>' +
              '<div class="s2p-aq-alert-mute-sub">将于' + escapeHtml(formatAlertUntilClock(alerts.policy.silenced_until)) + ' 自动恢复推送（静默期间触发的事件仅记录为「已抑制·静默」）</div>' +
            '</div>' +
            '<div class="s2p-aq-alert-mute-actions">' +
              '<button type="button" class="s2p-aq-btn s2p-aq-alert-unmute-btn" data-s2p-alert-unmute="1"' + (alerts.muteBusy ? ' disabled' : '') + '>' + (alerts.muteBusy === 'unmute' ? '解除中...' : '立即解除') + '</button>' +
            '</div>' +
          '</div>'
        : '<div class="s2p-aq-alert-mute-bar">' +
            '<div class="s2p-aq-alert-mute-info">' +
              '<div class="s2p-aq-alert-mute-title"><span>🔕 维护静默</span></div>' +
              '<div class="s2p-aq-alert-mute-sub">变更/发版期间临时压制外发（仍记入抑制日志）</div>' +
            '</div>' +
            '<div class="s2p-aq-alert-mute-actions">' +
              [60, 240, 1440].map(function (mins) {
                var lbl = mins === 60 ? '静默 1h' : (mins === 240 ? '静默 4h' : '静默 24h');
                var busyThis = alerts.muteBusy === String(mins);
                return '<button type="button" class="s2p-aq-btn s2p-aq-alert-mute-btn" data-s2p-alert-mute="' + mins + '"' + (alerts.muteBusy ? ' disabled' : '') + '>' + (busyThis ? '⟳ 设置中...' : lbl) + '</button>';
              }).join('') +
            '</div>' +
          '</div>';

      // Zone B: Channels List (max 5 UI)
      var atLimit = channels.length >= ALERT_MAX_UI_CHANNELS;
      var channelsBodyHtml = '';
      if (alerts.loading && !alerts.loaded) {
        channelsBodyHtml = '<div class="s2p-aq-alert-ch-list"><div class="s2p-aq-alert-ch-skel"></div><div class="s2p-aq-alert-ch-skel"></div></div>';
      } else if (alerts.error && !alerts.loaded) {
        channelsBodyHtml = '<div class="s2p-aq-audit-err-box">' +
          '<span>' + escapeHtml(alerts.error) + '</span>' +
          '<button type="button" class="s2p-aq-btn" data-s2p-alert-reload="1">重试加载</button>' +
        '</div>';
      } else if (channels.length === 0) {
        channelsBodyHtml = '<div class="s2p-aq-alert-empty-card">' +
          '<svg class="s2p-aq-alert-empty-ico" width="28" height="28" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M18 8A6 6 0 0 0 6 8c0 7-3 9-3 9h18s-3-2-3-9"/><path d="M13.73 21a2 2 0 0 1-3.46 0"/></svg>' +
          '<div class="s2p-aq-alert-empty-title">尚未配置告警推送通道</div>' +
          '<div class="s2p-aq-alert-empty-desc">接入飞书、钉钉、Telegram 或通用 Webhook，账号鉴权失效、余额耗尽或 TTFT 熔断时第一时间触达值班人员。</div>' +
          '<div class="s2p-aq-alert-quick-chips">' +
            '<button type="button" class="s2p-aq-alert-quick-chip" data-s2p-alert-add-ch="feishu">+ 飞书机器人</button>' +
            '<button type="button" class="s2p-aq-alert-quick-chip" data-s2p-alert-add-ch="dingtalk">+ 钉钉机器人</button>' +
            '<button type="button" class="s2p-aq-alert-quick-chip" data-s2p-alert-add-ch="telegram">+ Telegram</button>' +
            '<button type="button" class="s2p-aq-alert-quick-chip" data-s2p-alert-add-ch="webhook">+ 通用 Webhook</button>' +
          '</div>' +
        '</div>';
      } else {
        channelsBodyHtml = '<div class="s2p-aq-alert-ch-list">' + channels.map(function (ch) {
          var cm = ALERT_CHANNEL_META[ch.type] || ALERT_CHANNEL_META.webhook;
          var isP0 = ch.min_severity === 'critical';
          var targetStr = ch.type === 'telegram'
            ? ((ch.api_base_url || 'https://api.telegram.org') + ' · chat ' + (ch.chat_id || '—') + (ch.thread_id ? (' (topic ' + ch.thread_id + ')') : ''))
            : (ch.webhook_url_masked || '—');

          var lastHtml = '<span class="s2p-aq-alert-last-pill s2p-aq-alert-last-none">○ 尚未投递</span>';
          if (ch.last_delivery && ch.last_delivery.status) {
            var ld = ch.last_delivery;
            var rel = formatAlertRelativeTime(ld.timestamp);
            if (ld.status === 'sent') {
              lastHtml = '<span class="s2p-aq-alert-last-pill s2p-aq-alert-last-ok">● 最近送达' + (rel ? ' · ' + escapeHtml(rel) : '') + (ld.latency_ms ? ' · ' + escapeHtml(ld.latency_ms) + 'ms' : '') + '</span>';
            } else {
              var failTip = ld.error_message || (ld.http_status ? ('HTTP ' + ld.http_status) : '投递失败');
              lastHtml = '<span class="s2p-aq-alert-last-pill s2p-aq-alert-last-fail" title="' + escapeHtml(failTip) + '">● 最近失败' + (rel ? ' · ' + escapeHtml(rel) : '') + (ld.http_status ? ' · HTTP ' + escapeHtml(ld.http_status) : (ld.error_code === 'SSRF_BLOCKED' ? ' · SSRF_BLOCKED' : '')) + '</span>';
            }
          }

          var tBusy = !!alerts.testBusy[ch.id];
          var cdSec = getChannelTestCooldownSec(ch.id);
          var tBtnCls = 's2p-aq-btn s2p-aq-alert-btn s2p-aq-alert-test-btn' + (cdSec > 0 && !tBusy ? ' s2p-aq-alert-btn-cooldown' : '');
          var tBtnTxt = tBusy ? '⟳ 发送中...' : (cdSec > 0 ? ('冷却 ' + cdSec + 's') : '发送测试');

          var delConfirmHtml = alerts.confirmDeleteId === ch.id
            ? '<div class="s2p-aq-alert-del-confirm">' +
                '<span>确认删除通道「' + escapeHtml(ch.name) + '」？删除后立即停止推送，已产生的历史投递记录仍保留。</span>' +
                '<div class="s2p-aq-alert-del-btns">' +
                  '<button type="button" class="s2p-aq-btn s2p-aq-alert-btn" data-s2p-alert-del-cancel="1"' + (alerts.deleteBusyId === ch.id ? ' disabled' : '') + '>取消</button>' +
                  '<button type="button" class="s2p-aq-btn s2p-aq-alert-btn s2p-aq-btn-danger-solid" data-s2p-alert-del-confirm="' + escapeHtml(ch.id) + '"' + (alerts.deleteBusyId === ch.id ? ' disabled' : '') + '>' + (alerts.deleteBusyId === ch.id ? '删除中...' : '确认删除') + '</button>' +
                '</div>' +
              '</div>'
            : '';

          var inlineTestHtml = alerts.testResults[ch.id]
            ? renderAlertTestFeedbackHtml(alerts.testResults[ch.id], 'data-s2p-alert-dismiss-test="' + escapeHtml(ch.id) + '"')
            : '';

          return '<div class="s2p-aq-alert-ch-card' + (!ch.enabled ? ' s2p-aq-alert-ch-disabled' : '') + '" data-s2p-alert-ch-id="' + escapeHtml(ch.id) + '">' +
            '<div class="s2p-aq-alert-ch-row">' +
              '<div class="s2p-aq-alert-ch-main">' +
                '<div class="s2p-aq-alert-ch-head">' +
                  '<span class="s2p-aq-alert-ch-badge ' + cm.cls + '">' + renderAlertChannelIconSvg(ch.type) + '<span>' + escapeHtml(cm.label) + '</span></span>' +
                  '<span class="s2p-aq-alert-ch-name" title="' + escapeHtml(ch.name) + '">' + escapeHtml(ch.name) + '</span>' +
                  '<span class="s2p-aq-alert-lvl-pill ' + (isP0 ? 's2p-aq-alert-lvl-p0' : 's2p-aq-alert-lvl-all') + '">' + (isP0 ? '仅 P0' : '全部 P0/P1') + '</span>' +
                  routePill(ch.route_scope) +
                  (!ch.enabled ? '<span class="s2p-aq-alert-instant-badge">已停用</span>' : '') +
                '</div>' +
                '<div class="s2p-aq-alert-ch-meta">' +
                  '<span class="s2p-aq-alert-target" title="' + escapeHtml(targetStr) + '">' + escapeHtml(targetStr) + '</span>' +
                  lastHtml +
                '</div>' +
              '</div>' +
              '<div class="s2p-aq-alert-ch-actions">' +
                '<label class="s2p-aq-switch s2p-aq-switch-sm" title="' + (ch.enabled ? '停用该通道' : '启用该通道') + '">' +
                  '<input type="checkbox" data-s2p-alert-ch-toggle="' + escapeHtml(ch.id) + '"' + (ch.enabled ? ' checked' : '') + (alerts.toggleBusy[ch.id] ? ' disabled' : '') + ' />' +
                  '<span class="s2p-aq-switch-track"><span class="s2p-aq-switch-thumb"></span></span>' +
                '</label>' +
                '<button type="button" class="' + tBtnCls + '" data-s2p-alert-ch-test="' + escapeHtml(ch.id) + '" data-s2p-alert-cd-key="' + escapeHtml(ch.id) + '"' + ((tBusy || cdSec > 0) ? ' disabled' : '') + '>' + escapeHtml(tBtnTxt) + '</button>' +
                '<button type="button" class="s2p-aq-btn s2p-aq-alert-btn" data-s2p-alert-ch-edit="' + escapeHtml(ch.id) + '">编辑</button>' +
                '<button type="button" class="s2p-aq-btn s2p-aq-alert-btn" data-s2p-alert-ch-del="' + escapeHtml(ch.id) + '">删除</button>' +
              '</div>' +
            '</div>' +
            inlineTestHtml +
            delConfirmHtml +
          '</div>';
        }).join('') + '</div>';
      }

      // Zone D: 7 Event Rules + Storm Control + Policy Save Footer
      var rulesRowsHtml = '<div class="s2p-aq-alert-rule-group-head">可用性与调度告警 · 6 项</div>' + ALERT_RULE_DEFS.map(function (def) {
        var checked = def.isPolicyFlag
          ? !!pol.send_recovery
          : !!(pol.rules && pol.rules[def.key] && pol.rules[def.key].enabled);
        var ruleBadgeText = def.badge;
        var ruleBadgeCls = def.badgeCls;
        if (!def.isPolicyFlag) {
          var ruleSev = pol.rules && pol.rules[def.key] && pol.rules[def.key].severity;
          if (ruleSev === 'critical') {
            ruleBadgeText = 'P0';
            ruleBadgeCls = 's2p-aq-alert-sev-p0';
          } else if (ruleSev) {
            ruleBadgeText = 'P1';
            ruleBadgeCls = 's2p-aq-alert-sev-p1';
          }
        }
        return (def.isPolicyFlag ? financialRules(pol) : '') + '<div class="s2p-aq-alert-rule-row">' +
          '<div class="s2p-aq-alert-rule-info">' +
            '<span class="s2p-aq-alert-sev-badge ' + ruleBadgeCls + '">' + escapeHtml(ruleBadgeText) + '</span>' +
            '<div class="s2p-aq-alert-rule-text">' +
              '<span class="s2p-aq-alert-rule-name">' + escapeHtml(def.label) + '</span>' +
              '<span class="s2p-aq-alert-rule-desc">' + escapeHtml(def.desc) + '</span>' +
            '</div>' +
          '</div>' +
          '<label class="s2p-aq-switch s2p-aq-switch-sm">' +
            '<input type="checkbox" data-s2p-alert-rule="' + def.key + '"' + (checked ? ' checked' : '') + ' />' +
            '<span class="s2p-aq-switch-track"><span class="s2p-aq-switch-thumb"></span></span>' +
          '</label>' +
        '</div>';
      }).join('');

      var policyErr = validateAlertPolicyDraft(pol);
      var polStCls = 's2p-aq-alert-policy-status' + (policyErr || alerts.policyStatusType === 'err' ? ' s2p-aq-st-err' : (alerts.policyDirty ? ' s2p-aq-st-warn' : (alerts.policyStatusType === 'ok' ? ' s2p-aq-st-ok' : '')));
      var polStTxt = policyErr ? ('⚠ ' + policyErr) : (alerts.policyDirty ? '有未保存的策略更改' : alerts.policyStatusText);

      return '<section class="s2p-aq-sp-card s2p-aq-alert-card-root" id="s2p-alert-settings-card">' +
        '<div class="s2p-aq-sp-card-head">' +
          '<div>' +
            '<div class="s2p-aq-sp-title-row">' +
              '<h3 class="s2p-aq-sp-title">高危故障与熔断主动告警</h3>' +
              '<span class="s2p-aq-alert-status-pill ' + badgeCls + '" data-s2p-alert-card-badge="1">' +
                '<span class="s2p-aq-dot"></span><span>' + escapeHtml(badgeText) + '</span>' +
              '</span>' +
            '</div>' +
            '<p class="s2p-aq-sp-desc">周期只读巡检账号鉴权、余额、TTFT 熔断与分组容量，异常发生时主动推送至值班群或 Webhook。</p>' +
          '</div>' +
          '<button type="button" class="s2p-aq-btn s2p-aq-alert-head-link" data-s2p-alert-open-history="1">查看投递记录 ↗</button>' +
        '</div>' +

        '<div class="s2p-aq-sp-card-body">' +
        // Zone A
        '<div class="s2p-aq-alert-top-zone">' +
          '<div class="s2p-aq-sp-row">' +
            '<div class="s2p-aq-sp-row-info">' +
              '<span class="s2p-aq-sp-row-label">启用主动告警引擎</span>' +
              '<span class="s2p-aq-sp-row-desc">关闭后停止所有告警规则评估与消息外发；已配置的通道与历史记录会保留。</span>' +
            '</div>' +
            '<label class="s2p-aq-switch">' +
              '<input type="checkbox" data-s2p-alert-policy="enabled"' + (pol.enabled ? ' checked' : '') + ' />' +
              '<span class="s2p-aq-switch-track"><span class="s2p-aq-switch-thumb"></span></span>' +
            '</label>' +
          '</div>' +
          dryRunHtml +
          muteBarHtml +
        '</div>' +

        // Zone B
        '<div class="s2p-aq-alert-zone-b">' +
          '<div class="s2p-aq-alert-subhead">' +
            '<div class="s2p-aq-alert-subhead-left">' +
              '<h4 class="s2p-aq-alert-subtitle">推送通道</h4>' +
              '<span class="s2p-aq-alert-count-pill' + (atLimit ? ' s2p-aq-alert-count-full' : '') + '">' + escapeHtml(channels.length) + ' / ' + ALERT_MAX_UI_CHANNELS + '</span>' +
              '<span class="s2p-aq-alert-instant-badge">即时生效</span>' +
            '</div>' +
            '<div class="s2p-aq-alert-subhead-right">' +
              (atLimit ? '<span class="s2p-aq-alert-cap-hint">已达 ' + ALERT_MAX_UI_CHANNELS + ' 条上限</span>' : '') +
              '<button type="button" class="s2p-aq-btn s2p-aq-btn-primary" data-s2p-alert-add-ch="1"' + (atLimit ? ' disabled' : '') + '>+ 新增通道</button>' +
            '</div>' +
          '</div>' +
          channelsBodyHtml +
        '</div>' +

        // Zone D
        '<div class="s2p-aq-thresh-block s2p-aq-alert-zone-d' + (!pol.enabled ? ' s2p-aq-alert-section-muted' : '') + '">' +
          '<div class="s2p-aq-thresh-head">' +
            '<span class="s2p-aq-thresh-title">告警事件与防风暴策略</span>' +
            '<span class="s2p-aq-section-hint">修改后点击下方「保存告警策略」生效</span>' +
          '</div>' +
          '<div class="s2p-aq-alert-rules-list">' + rulesRowsHtml + '</div>' +
          '<div class="s2p-aq-alert-storm-grid">' +
            '<div class="s2p-aq-alert-storm-card">' +
              '<span class="s2p-aq-alert-storm-label">同类告警冷却时长</span>' +
              '<div class="s2p-aq-alert-unit-input">' +
                '<input type="number" min="5" max="1440" step="1" class="s2p-aq-input" data-s2p-alert-policy="cooldown_minutes" value="' + escapeHtml(pol.cooldown_minutes) + '" />' +
                '<span class="s2p-aq-alert-unit-suffix">分钟</span>' +
              '</div>' +
              '<div class="s2p-aq-alert-cd-chips">' +
                ALERT_COOLDOWN_PRESETS.map(function (m) {
                  return '<button type="button" class="s2p-aq-alert-cd-chip' + (Number(pol.cooldown_minutes) === m ? ' s2p-aq-active' : '') + '" data-s2p-alert-cd-preset="' + m + '">' + m + 'm</button>';
                }).join('') +
              '</div>' +
              '<span class="s2p-aq-alert-storm-hint">同事件同实体在冷却窗内抑制重复推送（故障恢复不受冷却阻断）。</span>' +
            '</div>' +
            '<div class="s2p-aq-alert-storm-card">' +
              '<span class="s2p-aq-alert-storm-label">每小时推送上限</span>' +
              '<div class="s2p-aq-alert-unit-input">' +
                '<input type="number" min="5" max="300" step="1" class="s2p-aq-input" data-s2p-alert-policy="max_alerts_per_hour" value="' + escapeHtml(pol.max_alerts_per_hour) + '" />' +
                '<span class="s2p-aq-alert-unit-suffix">条/h</span>' +
              '</div>' +
              '<span class="s2p-aq-alert-storm-hint">达到滑动 1 小时上限后，新告警转入「已抑制 · 限流」防止刷屏。</span>' +
            '</div>' +
            '<div class="s2p-aq-alert-storm-card">' +
              '<div class="s2p-aq-alert-storm-head">' +
                '<span class="s2p-aq-alert-storm-label">单 Tick 批量聚合</span>' +
                '<label class="s2p-aq-switch s2p-aq-switch-sm">' +
                  '<input type="checkbox" data-s2p-alert-policy="batch_aggregate"' + (pol.batch_aggregate !== false ? ' checked' : '') + ' />' +
                  '<span class="s2p-aq-switch-track"><span class="s2p-aq-switch-thumb"></span></span>' +
                '</label>' +
              '</div>' +
              '<span class="s2p-aq-alert-storm-hint">单次巡检同事件多账号异常合并为 1 条摘要卡（面板展示 Top 5 明细）。</span>' +
            '</div>' +
          '</div>' +
          policyConflict() +
          '<div class="s2p-aq-alert-rules-foot">' +
            '<span class="' + polStCls + '" data-s2p-alert-policy-status="1">' + escapeHtml(polStTxt) + '</span>' +
            '<button type="button" class="s2p-aq-btn s2p-aq-btn-primary" data-s2p-alert-policy-save="1"' + ((alerts.policySaving || !alerts.policyDirty || !!policyErr) ? ' disabled' : '') + '>' + (alerts.policySaving ? '保存中...' : '保存告警策略') + '</button>' +
          '</div>' +
        '</div>' +
        '</div>' +
      '</section>';
    }

    /* -------------------- Drawer Header Pill & 4th Tab "告警投递记录" -------------------- */

    function renderAlertDrawerHeaderPillHtml() {
      var rt = alerts.runtime || {};
      var muteRem = getAlertMuteRemainingMs();
      var failed24h = Number(rt.failed_24h) || 0;
      var activeCh = Number(rt.active_channels) || 0;
      if (activeCh === 0 && Array.isArray(alerts.channels)) {
        for (var i = 0; i < alerts.channels.length; i++) {
          if (alerts.channels[i] && alerts.channels[i].enabled) activeCh++;
        }
      }

      var cls = 's2p-aq-alert-hp-off';
      var label = alerts.policy && alerts.policy.enabled ? '○ 告警待配置' : '○ 告警未开启';
      var title = '点击查看告警投递记录';
      var dot = '';

      if (failed24h > 0) {
        cls = 's2p-aq-alert-hp-fail';
        dot = '<span class="s2p-aq-dot"></span>';
        label = '24h 失败 ' + failed24h;
        title = '最近 24 小时存在 ' + failed24h + ' 次告警投递失败' + (muteRem > 0 ? '（且当前维护静默中）' : '') + '，点击排查';
      } else if (muteRem > 0) {
        cls = 's2p-aq-alert-hp-mute';
        label = '🔕 静默中 · ' + formatAlertCompactRem(muteRem);
        title = '维护静默中，剩余 ' + formatAlertHMS(muteRem) + '，点击查看投递记录';
      } else if (alerts.policy && alerts.policy.enabled && activeCh > 0) {
        cls = 's2p-aq-alert-hp-on';
        dot = '<span class="s2p-aq-dot"></span>';
        label = '告警开启 · ' + activeCh + ' 通道';
        title = '主动告警引擎运行中（' + activeCh + ' 个启用通道），点击查看投递记录';
      }

      return '<button type="button" class="s2p-aq-alert-head-pill ' + cls + '" data-s2p-alert-jump-tab="1" title="' + escapeHtml(title) + '">' +
        dot + '<span>' + escapeHtml(label) + '</span>' +
      '</button>';
    }

    function loadAlertHistory(forceRefresh, append) {
      if (!state.mounted || !sched.open) return;
      var seq = ++alerts.histReqSeq;
      if (alerts.histAbortController) {
        try { alerts.histAbortController.abort(); } catch (_) {}
      }
      var ctrl = typeof AbortController !== 'undefined' ? new AbortController() : null;
      alerts.histAbortController = ctrl;

      var offset = 0;
      if (append && alerts.histData && Array.isArray(alerts.histData.entries)) {
        offset = alerts.histData.entries.length;
        alerts.histLoadingMore = true;
      } else {
        alerts.histLoading = true;
        if (!forceRefresh) alerts.histError = null;
      }
      renderSchedPanel();

      var statusParam = 'all';
      if (alerts.histStatus === 'delivered') statusParam = 'sent';
      else if (alerts.histStatus === 'failed') statusParam = 'failed,blocked_ssrf';
      else if (alerts.histStatus === 'suppressed') statusParam = 'suppressed';

      var qs = 'limit=30&offset=' + offset +
        '&status=' + encodeURIComponent(statusParam) +
        '&event_type=' + encodeURIComponent(alerts.histEventType || 'all');

      apiFetch('/alerts/history?' + qs, {
        ignore404: true,
        signal: ctrl ? ctrl.signal : undefined
      }).then(function (data) {
        if (!state.mounted || !sched.open || seq !== alerts.histReqSeq) return;
        alerts.histLoading = false;
        alerts.histLoadingMore = false;
        alerts.histError = null;
        var entries = (data && Array.isArray(data.entries)) ? data.entries : [];
        if (append && alerts.histData && Array.isArray(alerts.histData.entries)) {
          alerts.histData = Object.assign({}, data, {
            entries: alerts.histData.entries.concat(entries)
          });
        } else {
          alerts.histData = Object.assign({}, data, { entries: entries });
        }
        renderSchedPanel();
      }).catch(function (err) {
        if (seq !== alerts.histReqSeq) return;
        alerts.histLoading = false;
        alerts.histLoadingMore = false;
        if (!state.mounted || !sched.open) return;
        if (err && err.name === 'AbortError') return;
        alerts.histError = formatAlertActionError(err, '', '加载告警投递记录失败');
        renderSchedPanel();
      });
    }

    function renderSchedAlertsTabHtml() {
      var segItems = [
        { k: 'all', label: '全部' },
        { k: 'delivered', label: '已送达' },
        { k: 'failed', label: '失败' },
        { k: 'suppressed', label: '已抑制' }
      ];
      var segHtml = '<div class="s2p-aq-seg" role="group" aria-label="按投递状态筛选">' +
        segItems.map(function (it) {
          var act = alerts.histStatus === it.k;
          return '<button type="button" class="s2p-aq-seg-btn' + (act ? ' s2p-aq-active' : '') + '" data-s2p-alert-h-status="' + it.k + '" aria-pressed="' + (act ? 'true' : 'false') + '">' + it.label + '</button>';
        }).join('') +
      '</div>';

      var evSelectHtml = '<select class="s2p-aq-select s2p-aq-alert-event-select" data-s2p-alert-h-event="1" aria-label="按事件类型筛选">' +
        histOptions(['all', 'finops']) + '<optgroup label="FinOps 防失血告警">' + histOptions(Object.keys(finRules)) +
        '</optgroup><optgroup label="可用性与调度告警">' + histOptions(ALERT_RULE_DEFS.slice(0, 6).map(function (v) { return v.key; }).concat(['test_alert'])) + '</optgroup></select>';

      var toolbarHtml = '<div class="s2p-aq-alert-toolbar">' +
        segHtml +
        '<div class="s2p-aq-alert-toolbar-right">' +
          '<button type="button" class="s2p-aq-alert-fin-filter-pill" data-s2p-alert-h-finops="1" aria-pressed="' + (alerts.histEventType === 'finops') + '" data-child="' + !!finRules[alerts.histEventType] + '">全部财务防失血</button>' +
          evSelectHtml +
          '<button type="button" class="s2p-aq-btn" data-s2p-alert-h-refresh="1"' + (alerts.histLoading ? ' disabled' : '') + '>' +
            '<span class="' + (alerts.histLoading ? 's2p-aq-spin' : '') + '">↻</span> 刷新' +
          '</button>' +
          '<button type="button" class="s2p-aq-link-btn" data-s2p-alert-goto-settings="1">前往告警设置 ↗</button>' +
        '</div>' +
      '</div>';

      var muteRem = getAlertMuteRemainingMs();
      var muteCtxHtml = muteRem > 0
        ? '<div class="s2p-aq-alert-mute-ctx">' +
            '<span>🔕 当前处于维护静默中（剩余 <strong class="s2p-aq-alert-mute-countdown" data-s2p-alert-mute-countdown="tab">' + escapeHtml(formatAlertHMS(muteRem)) + '</strong>），期间告警将记为「已抑制·静默」。</span>' +
            '<button type="button" class="s2p-aq-alert-mute-ctx-link" data-s2p-alert-goto-settings="1">前往解除 →</button>' +
          '</div>'
        : '';

      var contentHtml = '';
      var hasFilter = alerts.histStatus !== 'all' || alerts.histEventType !== 'all';

      if (alerts.histLoading && !alerts.histData) {
        contentHtml = '<div class="s2p-aq-alert-ch-list"><div class="s2p-aq-alert-skel-card"></div><div class="s2p-aq-alert-skel-card"></div><div class="s2p-aq-alert-skel-card"></div></div>';
      } else if (alerts.histError && !alerts.histData) {
        contentHtml = '<div class="s2p-aq-audit-err-box">' +
          '<span>' + escapeHtml(alerts.histError) + '</span>' +
          '<button type="button" class="s2p-aq-btn" data-s2p-alert-h-refresh="1">重新加载</button>' +
        '</div>';
      } else {
        var entries = (alerts.histData && Array.isArray(alerts.histData.entries)) ? alerts.histData.entries : [];
        if (entries.length === 0) {
          if (hasFilter) {
            contentHtml = '<div class="s2p-aq-empty-box">' +
              '<div class="s2p-aq-alert-empty-title">当前筛选条件下无匹配记录</div>' +
              '<div class="s2p-aq-alert-empty-desc">可切换状态分段或选择「全部事件」查看完整投递历史。</div>' +
              '<button type="button" class="s2p-aq-btn" data-s2p-alert-h-reset="1">重置筛选</button>' +
            '</div>';
          } else {
            contentHtml = '<div class="s2p-aq-empty-box">' +
              '<div class="s2p-aq-alert-empty-title">暂无告警投递记录</div>' +
              '<div class="s2p-aq-alert-empty-desc">系统运行平稳，尚未触发高危告警。可前往告警设置配置推送通道并发送测试消息。</div>' +
              '<button type="button" class="s2p-aq-btn s2p-aq-btn-primary" data-s2p-alert-goto-settings="1">前往告警设置</button>' +
            '</div>';
          }
        } else {
          var cardsHtml = entries.map(function (entry) {
            var did = entry.delivery_id || '';
            var expanded = !!alerts.histExpanded[did];
            var isSent = entry.status === 'sent';
            var isSSRF = entry.status === 'blocked_ssrf' || entry.error_code === 'SSRF_BLOCKED';
            var isFailed = entry.status === 'failed' || isSSRF;
            var isSuppressed = !isSent && !isFailed;
            var isResolved = entry.action === 'resolved';

            var itemCls = 's2p-aq-alert-item' +
              (expanded ? ' s2p-aq-alert-item-expanded' : '') +
              (isFailed ? ' s2p-aq-alert-item-failed' : (isSuppressed ? ' s2p-aq-alert-item-suppressed' : (isResolved ? ' s2p-aq-alert-item-resolved' : ' s2p-aq-alert-item-sent')));

            var sevBadgeHtml = '';
            if (isResolved) {
              sevBadgeHtml = '<span class="s2p-aq-alert-sev-badge s2p-aq-alert-sev-resolved">已恢复</span>';
            } else if (entry.severity === 'critical') {
              sevBadgeHtml = '<span class="s2p-aq-alert-sev-badge s2p-aq-alert-sev-p0">P0</span>';
            } else if (entry.severity === 'high' || entry.severity === 'warning') {
              sevBadgeHtml = '<span class="s2p-aq-alert-sev-badge s2p-aq-alert-sev-p1">P1</span>';
            } else {
              sevBadgeHtml = '<span class="s2p-aq-alert-sev-badge s2p-aq-alert-sev-info">测试</span>';
            }

            var resPillHtml = '';
            if (isSent) {
              resPillHtml = '<span class="s2p-aq-alert-res-pill s2p-aq-alert-res-sent">已送达</span>';
            } else if (isFailed) {
              resPillHtml = '<span class="s2p-aq-alert-res-pill s2p-aq-alert-res-failed">失败</span>';
            } else {
              var supMeta = ALERT_SUPPRESS_META[entry.status] || { label: '已抑制' };
              resPillHtml = '<span class="s2p-aq-alert-res-pill s2p-aq-alert-res-suppressed">' + escapeHtml(supMeta.label) + '</span>';
            }

            var countChip = Number(entry.entity_count) > 1
              ? '<span class="s2p-aq-alert-batch-chip">批量聚合 · 影响 ' + escapeHtml(entry.entity_count) + ' 项</span>'
              : '<span class="s2p-aq-alert-batch-chip">影响 ' + escapeHtml(Math.max(1, Number(entry.entity_count) || 1)) + ' 项</span>';

            var chMeta = ALERT_CHANNEL_META[entry.channel_type];
            var chBadgeHtml = chMeta
              ? '<span class="s2p-aq-alert-ch-badge s2p-aq-alert-ch-badge-xs ' + chMeta.cls + '">' + escapeHtml(chMeta.label) + '</span>'
              : '';
            var retryCount = Math.max(0, (Number(entry.attempts) || 0) - 1);
            var metaParts = [];
            var routeMeta = histRoute(entry);
            if (entry.channel_name) metaParts.push('<span>' + escapeHtml(entry.channel_name) + '</span>');
            if (routeMeta) metaParts.push(routeMeta);
            if (entry.channel_target_masked) metaParts.push('<span class="s2p-aq-alert-meta-target" title="' + escapeHtml(entry.channel_target_masked) + '">' + escapeHtml(entry.channel_target_masked) + '</span>');
            if (!isSuppressed && entry.http_status) metaParts.push('<span>HTTP ' + escapeHtml(entry.http_status) + '</span>');
            if (!isSuppressed && entry.latency_ms) metaParts.push('<span>' + escapeHtml(entry.latency_ms) + 'ms</span>');
            if (retryCount > 0) metaParts.push('<span class="s2p-aq-alert-retry-pill">重试 ' + retryCount + ' 次</span>');

            var reasonStripHtml = '';
            if (isSSRF) {
              reasonStripHtml = '<div class="s2p-aq-alert-reason-strip s2p-aq-alert-reason-ssrf">' +
                '<span class="s2p-aq-alert-ssrf-tag">🛡 SSRF_BLOCKED</span>' +
                '<span>目标地址命中反 SSRF 安全拦截，请修改通道回调 URL。</span>' +
              '</div>';
            } else if (isFailed) {
              reasonStripHtml = '<div class="s2p-aq-alert-reason-strip s2p-aq-alert-reason-fail">' +
                '<span>✕ 失败原因：' + escapeHtml(entry.error_message || ('HTTP ' + (entry.http_status || '异常'))) + (retryCount > 0 ? ('（已重试 ' + retryCount + ' 次）') : '') + '</span>' +
              '</div>';
            } else if (isSuppressed) {
              var sMeta = ALERT_SUPPRESS_META[entry.status] || { desc: entry.error_message || '已按防风暴策略抑制外发。' };
              reasonStripHtml = '<div class="s2p-aq-alert-reason-strip s2p-aq-alert-reason-suppressed">' +
                '<span>ℹ ' + escapeHtml(sMeta.desc) + '</span>' +
              '</div>';
            }

            var entityExpandHtml = '';
            if (expanded) {
              var entList = Array.isArray(entry.entities) && entry.entities.length > 0
                ? entry.entities.slice(0, 5)
                : (Array.isArray(entry.entity_keys) ? entry.entity_keys.slice(0, 5).map(function (ek) {
                    return { entity_key: ek, entity_name: ek, summary: entry.title || '' };
                  }) : []);
              var totalAffected = Math.max(Number(entry.entity_count) || 0, entList.length);
              var extraCnt = Math.max(0, totalAffected - entList.length);
              entityExpandHtml = '<div class="s2p-aq-alert-entity-box">' +
                '<div class="s2p-aq-alert-entity-title">受影响实体明细（展示 Top ' + entList.length + ' / 共 ' + totalAffected + ' 项）</div>' +
                (entList.length > 0
                  ? '<div class="s2p-aq-alert-entity-list">' + entList.map(function (ent) {
                      return '<div class="s2p-aq-alert-entity-row">' +
                        '<div class="s2p-aq-alert-entity-left">' +
                          '<span class="s2p-aq-alert-entity-name">' + escapeHtml(ent.entity_name || ent.entity_key || '—') + '</span>' +
                          (ent.entity_key ? '<span class="s2p-aq-alert-entity-key">' + escapeHtml(ent.entity_key) + '</span>' : '') +
                          (ent.group_label ? '<span class="s2p-aq-alert-entity-grp">' + escapeHtml(ent.group_label) + '</span>' : (ent.platform ? '<span class="s2p-aq-alert-entity-grp">' + escapeHtml(ent.platform) + '</span>' : '')) +
                        '</div>' +
                        '<span class="s2p-aq-alert-entity-snap">' + escapeHtml(ent.summary || '—') + '</span>' + wdActions(ent, true) +
                      '</div>';
                    }).join('') + '</div>'
                  : '<div class="s2p-aq-alert-entity-more">无受影响实体明细</div>') +
                (extraCnt > 0 ? '<div class="s2p-aq-alert-entity-more">已展示受影响最严重的 Top 5 实体，另有 ' + extraCnt + ' 项未展开。</div>' : '') +
              '</div>';
            }

            return '<article class="' + itemCls + '">' +
              '<span class="s2p-aq-alert-item-dot" aria-hidden="true"></span>' +
              '<button type="button" class="s2p-aq-alert-item-head" data-s2p-alert-h-toggle="' + escapeHtml(did) + '" aria-expanded="' + (expanded ? 'true' : 'false') + '">' +
                '<div class="s2p-aq-alert-item-top">' +
                  '<div class="s2p-aq-alert-item-top-left">' +
                    '<span class="s2p-aq-alert-chev" aria-hidden="true"><svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="9 18 15 12 9 6"/></svg></span>' +
                    '<span class="s2p-aq-alert-ts" title="' + escapeHtml(formatAlertFullTs(entry.timestamp)) + '">' + escapeHtml(formatAlertShortTs(entry.timestamp)) + '</span>' +
                    sevBadgeHtml +
                    '<span class="s2p-aq-alert-ev-title">' + escapeHtml(ALERT_EVENT_LABELS[entry.event_type] || entry.event_type || '主动告警') + '</span>' +
                    countChip +
                  '</div>' +
                  resPillHtml +
                '</div>' +
                '<div class="s2p-aq-alert-meta-row">' + chBadgeHtml + metaParts.join('<span class="s2p-aq-alert-meta-sep" aria-hidden="true">·</span>') + '</div>' +
              '</button>' +
              histEvidence(entry) + reasonStripHtml +
              entityExpandHtml +
            '</article>';
          }).join('');

          var totalCount = (alerts.histData && typeof alerts.histData.total === 'number') ? alerts.histData.total : entries.length;
          var hasMore = !!(alerts.histData && alerts.histData.has_more);
          contentHtml =
            (alerts.histError ? '<div class="s2p-aq-audit-err-box" style="margin-bottom:10px;"><span>' + escapeHtml(alerts.histError) + '</span><button type="button" class="s2p-aq-btn" data-s2p-alert-h-refresh="1">重试</button></div>' : '') +
            '<div class="s2p-aq-alert-timeline' + (alerts.histLoading ? ' s2p-aq-alert-refreshing' : '') + '">' + cardsHtml + '</div>' +
            '<div class="s2p-aq-alert-pager">' +
              '<span>已加载 ' + entries.length + ' / ' + totalCount + ' 条</span>' +
              (hasMore
                ? '<button type="button" class="s2p-aq-btn" data-s2p-alert-h-more="1"' + (alerts.histLoadingMore ? ' disabled' : '') + '>' + (alerts.histLoadingMore ? '加载中...' : '加载更多') + '</button>'
                : '<span>已显示全部记录</span>') +
            '</div>';
        }
      }

      return '<div id="s2p-aq-panel-alerts" role="tabpanel">' + toolbarHtml + muteCtxHtml + contentHtml + '</div>';
    }

    function scrollAndHighlightAlertCard() {
      if (!settings.panelEl) return;
      var card = settings.panelEl.querySelector('#s2p-alert-settings-card');
      if (!card) return;
      try {
        if (typeof card.scrollIntoView === 'function') {
          card.scrollIntoView({ behavior: 'smooth', block: 'start' });
        }
      } catch (_) {}
      card.classList.add('s2p-aq-alert-card-highlight');
      if (alerts.highlightTimer) window.clearTimeout(alerts.highlightTimer);
      alerts.highlightTimer = window.setTimeout(function () {
        alerts.highlightTimer = null;
        if (card && card.isConnected) card.classList.remove('s2p-aq-alert-card-highlight');
      }, 1200);
    }

    /* -------------------- R3 Group SLA Topology & Inline Pin Helpers (Item 49) -------------------- */

    var GRP_DEFAULT_VISIBLE_COUNT = 6;
    var GRP_RISK_RANK = { critical: 0, spof: 1, warning: 2, healthy: 3 };
    var GRP_RISK_LABELS = {
      critical: '黑洞 / 无可用',
      spof: '单点风险',
      warning: '容量预警',
      healthy: '健康'
    };
    var GRP_TIER_META = [
      { key: 'T1', label: 'T1 主力', cls: 's2p-aq-grp-tier-seg-t1', varName: 'var(--s2p-grp-seg-t1)' },
      { key: 'T2', label: 'T2 次选', cls: 's2p-aq-grp-tier-seg-t2', varName: 'var(--s2p-grp-seg-t2)' },
      { key: 'T3', label: 'T3 备选', cls: 's2p-aq-grp-tier-seg-t3', varName: 'var(--s2p-grp-seg-t3)' },
      { key: 'T4', label: 'T4 降级', cls: 's2p-aq-grp-tier-seg-t4', varName: 'var(--s2p-grp-seg-t4)' },
      { key: 'T5', label: 'T5 隔离', cls: 's2p-aq-grp-tier-seg-t5', varName: 'var(--s2p-grp-seg-t5)' },
      { key: 'T6', label: 'T6 死号', cls: 's2p-aq-grp-tier-seg-t6', varName: 'var(--s2p-grp-seg-t6)' }
    ];
    var GRP_RISK_REASON_LABELS = {
      concurrency_floor_breached: '可用并发低于绝对护底',
      concurrency_ratio_critical: '可用并发占比跌穿本组护底',
      concurrency_ratio_below_default_floor: '可用并发占比低于全局护底',
      concurrency_alert_threshold_breached: '可用并发不足',
      concurrency_ratio_warning: '可用并发占比低于预警线',
      account_floor_reached: '可用账号数已触底',
      concurrency_floor_protected: '已阻断自动禁调',
      zero_available_concurrency: '已知可用并发归零',
      no_active_accounts: '组内无活跃账号',
      zero_available_accounts: '组内无可用账号（黑洞）',
      available_ratio_below_50pct: '可用账号占比低于 50%',
      single_point_of_failure: '仅剩 1 个可用账号（单点风险）',
      single_account_group: '单账号分组无冗余',
      blackout_floor_reached: '已触发组内最后 1 个保底防黑洞保护',
      cb_headroom_exhausted: '熔断安全余量已耗尽',
      circuit_break_active_or_confirming: '存在熔断生效或确认中账号',
      unavailable_accounts_present: '组内存在不可用/隔离/限流账号',
      degraded_accounts_present: '组内存在降级账号',
      available_ratio_below_75pct: '可用账号占比低于 75%'
    };

    function formatGroupRiskReason(raw) {
      var s = String(raw == null ? '' : raw).trim();
      if (!s) return '';
      if (Object.prototype.hasOwnProperty.call(GRP_RISK_REASON_LABELS, s)) {
        return GRP_RISK_REASON_LABELS[s];
      }
      return s;
    }

    function canonicalizeGroupKeyForMatch(key) {
      var s = String(key == null ? '' : key).trim();
      if (!s) return '';
      if (s.indexOf('g:') === 0) return 'group:' + s.slice(2);
      if (s.indexOf('p:') === 0) return 'platform:' + s.slice(2).toLowerCase();
      if (s.indexOf('platform:') === 0) return 'platform:' + s.slice(9).toLowerCase();
      return s;
    }

    function getOverviewEngineVersion(ov) {
      if (!ov || typeof ov !== 'object') return 'v2';
      var raw = ov.algorithm_version ||
        (ov.config_snapshot && ov.config_snapshot.algorithm_version) ||
        ov.engine_version ||
        'v2';
      return String(raw).toLowerCase();
    }

    function formatGroupRateMultiplier(val) {
      var num = Number(val);
      if (!isFinite(num) || num <= 0) return '';
      var rounded = Math.round(num * 100) / 100;
      return (rounded % 1 === 0 ? rounded.toFixed(1) : String(rounded)) + '×';
    }

    function formatShortResumeSec(sec) {
      var n = Math.max(1, Math.round(Number(sec) || 0));
      if (n < 60) return n + 's';
      var mins = Math.ceil(n / 60);
      if (mins < 60) return mins + 'm';
      var hrs = Math.floor(mins / 60);
      var remM = mins % 60;
      return remM > 0 ? (hrs + 'h' + remM + 'm') : (hrs + 'h');
    }

    function normalizeGroupTopologyItem(raw, engineVersion, defaultCapPct) {
      var item = (raw && typeof raw === 'object') ? raw : {};
      var groupKey = String(
        item.group_key ||
        (item.group_id != null ? ('group:' + item.group_id) : ('platform:' + String(item.platform || 'unknown').toLowerCase()))
      );
      var canonicalKey = canonicalizeGroupKeyForMatch(groupKey);
      var displayName = String(item.display_name || item.group_name || groupKey);
      var platform = String(item.platform || '');
      var rateMultiplier = (item.rate_multiplier != null && isFinite(Number(item.rate_multiplier)) && Number(item.rate_multiplier) > 0)
        ? Number(item.rate_multiplier)
        : null;
      var isPlatformFallback = Boolean(item.is_platform_fallback);
      var rawRisk = String(item.risk_level || '').toLowerCase();
      var riskLevel = Object.prototype.hasOwnProperty.call(GRP_RISK_RANK, rawRisk) ? rawRisk : 'healthy';

      var rawReasons = Array.isArray(item.risk_reasons) ? item.risk_reasons : [];
      var riskReasons = [];
      for (var i = 0; i < rawReasons.length; i++) {
        var rTxt = formatGroupRiskReason(rawReasons[i]);
        if (rTxt) riskReasons.push(rTxt);
      }

      var totalAccounts = Number(item.total_accounts) || 0;
      var availableAccounts = Number(item.available_accounts) || 0;

      var rawTier = item.tier_distribution || item.tier_counts || null;
      var tierCounts = (engineVersion !== 'v1' && rawTier && typeof rawTier === 'object') ? rawTier : null;

      var concurrencyKnown = false;
      if (item.concurrency_known === false) {
        concurrencyKnown = false;
      } else if (
        item.concurrency_known === true ||
        (typeof item.concurrency_known_count === 'number' &&
          item.concurrency_known_count > 0 &&
          item.total_concurrency != null &&
          item.available_concurrency != null)
      ) {
        concurrencyKnown = (
          item.total_concurrency != null &&
          item.available_concurrency != null &&
          isFinite(Number(item.total_concurrency)) &&
          isFinite(Number(item.available_concurrency))
        );
      }
      var totalConcurrency = concurrencyKnown ? Number(item.total_concurrency) : null;
      var availableConcurrency = concurrencyKnown ? Number(item.available_concurrency) : null;

      var hasCBData = (engineVersion !== 'v1') && (item.cb_max_allowed != null && isFinite(Number(item.cb_max_allowed)));
      var cbUsed = item.cb_active_count != null
        ? (Number(item.cb_active_count) || 0)
        : (item.cb_disabled_count != null ? (Number(item.cb_disabled_count) || 0) : 0);
      var cbMaxAllowed = hasCBData ? Number(item.cb_max_allowed) : null;
      var cbRemainingSlots = (item.cb_remaining_slots != null && isFinite(Number(item.cb_remaining_slots)))
        ? Number(item.cb_remaining_slots)
        : (hasCBData ? Math.max(0, cbMaxAllowed - cbUsed) : null);
      var cbCapPct = (item.cb_max_disable_pct != null && isFinite(Number(item.cb_max_disable_pct)) && Number(item.cb_max_disable_pct) >= 0)
        ? Number(item.cb_max_disable_pct)
        : ((item.cb_cap_pct != null && isFinite(Number(item.cb_cap_pct)) && Number(item.cb_cap_pct) > 0)
          ? Number(item.cb_cap_pct)
          : (defaultCapPct || 50));
      var cbCapReached = Boolean(item.cb_cap_reached);
      var blackoutProtected = Boolean(item.blackout_protected);
      var cbConfirmingCount = Number(item.cb_confirming_count) || 0;
      var cbPlannedCount = Number(item.cb_planned_count) || 0;
      var nextCBResumeSec = (item.next_cb_resume_sec != null && isFinite(Number(item.next_cb_resume_sec)) && Number(item.next_cb_resume_sec) > 0)
        ? Number(item.next_cb_resume_sec)
        : null;
      var top1TrafficSharePct = (item.top1_traffic_share_pct != null && isFinite(Number(item.top1_traffic_share_pct)) && Number(item.top1_traffic_share_pct) > 0)
        ? Number(item.top1_traffic_share_pct)
        : null;
      var accountIds = Array.isArray(item.account_ids)
        ? item.account_ids.map(function (id) { return Number(id); }).filter(function (n) { return isFinite(n) && n > 0; })
        : [];

      return {
        raw: item,
        groupKey: groupKey,
        canonicalKey: canonicalKey,
        groupId: item.group_id != null ? item.group_id : null,
        displayName: displayName,
        platform: platform,
        rateMultiplier: rateMultiplier,
        isPlatformFallback: isPlatformFallback,
        riskLevel: riskLevel,
        riskReasons: riskReasons,
        totalAccounts: totalAccounts,
        availableAccounts: availableAccounts,
        tierCounts: tierCounts,
        concurrencyKnown: concurrencyKnown,
        totalConcurrency: totalConcurrency,
        availableConcurrency: availableConcurrency,
        hasCBData: hasCBData,
        cbUsed: cbUsed,
        cbMaxAllowed: cbMaxAllowed,
        cbRemainingSlots: cbRemainingSlots,
        cbCapPct: cbCapPct,
        cbCapReached: cbCapReached,
        blackoutProtected: blackoutProtected,
        cbConfirmingCount: cbConfirmingCount,
        cbPlannedCount: cbPlannedCount,
        nextCBResumeSec: nextCBResumeSec,
        top1TrafficSharePct: top1TrafficSharePct,
        accountIds: accountIds
      };
    }

    function extractOverviewTopology(ov) {
      var engineVersion = getOverviewEngineVersion(ov);
      var defaultCapPct = (ov && ov.config_snapshot && ov.config_snapshot.v2 && Number(ov.config_snapshot.v2.ttft_circuit_break_max_group_disable_pct) > 0)
        ? Number(ov.config_snapshot.v2.ttft_circuit_break_max_group_disable_pct)
        : 50;
      var rawList = [];
      if (ov && Array.isArray(ov.groups)) rawList = ov.groups;
      else if (ov && Array.isArray(ov.group_topology)) rawList = ov.group_topology;

      var groups = rawList.map(function (g) {
        return normalizeGroupTopologyItem(g, engineVersion, defaultCapPct);
      });

      groups.sort(function (a, b) {
        var rA = Object.prototype.hasOwnProperty.call(GRP_RISK_RANK, a.riskLevel) ? GRP_RISK_RANK[a.riskLevel] : 3;
        var rB = Object.prototype.hasOwnProperty.call(GRP_RISK_RANK, b.riskLevel) ? GRP_RISK_RANK[b.riskLevel] : 3;
        var rDiff = rA - rB;
        if (rDiff !== 0) return rDiff;
        if (a.isPlatformFallback !== b.isPlatformFallback) return a.isPlatformFallback ? 1 : -1;
        if (a.availableAccounts !== b.availableAccounts) return a.availableAccounts - b.availableAccounts;
        if (a.cbConfirmingCount !== b.cbConfirmingCount) return b.cbConfirmingCount - a.cbConfirmingCount;
        var pCmp = a.platform.localeCompare(b.platform);
        if (pCmp !== 0) return pCmp;
        return a.displayName.localeCompare(b.displayName);
      });

      var byCanonicalKey = Object.create(null);
      var derived = {
        total_groups: groups.length,
        critical_groups: 0,
        spof_groups: 0,
        warning_groups: 0,
        healthy_groups: 0,
        abnormal_groups: 0,
        cb_confirming_accounts: 0
      };
      for (var i = 0; i < groups.length; i++) {
        var g = groups[i];
        byCanonicalKey[g.canonicalKey] = g;
        if (g.riskLevel === 'critical') derived.critical_groups++;
        else if (g.riskLevel === 'spof') derived.spof_groups++;
        else if (g.riskLevel === 'warning') derived.warning_groups++;
        else derived.healthy_groups++;
        derived.cb_confirming_accounts += g.cbConfirmingCount;
      }
      derived.abnormal_groups = derived.critical_groups + derived.spof_groups + derived.warning_groups;

      var rawSum = (ov && (ov.group_summary || ov.group_topology_summary)) || null;
      var summary = {
        total_groups: (rawSum && rawSum.total_groups != null) ? Number(rawSum.total_groups) : derived.total_groups,
        critical_groups: (rawSum && rawSum.critical_groups != null) ? Number(rawSum.critical_groups) : derived.critical_groups,
        spof_groups: (rawSum && rawSum.spof_groups != null) ? Number(rawSum.spof_groups) : derived.spof_groups,
        warning_groups: (rawSum && rawSum.warning_groups != null) ? Number(rawSum.warning_groups) : derived.warning_groups,
        healthy_groups: (rawSum && rawSum.healthy_groups != null) ? Number(rawSum.healthy_groups) : derived.healthy_groups,
        abnormal_groups: 0,
        cb_confirming_accounts: (rawSum && rawSum.cb_confirming_accounts != null) ? Number(rawSum.cb_confirming_accounts) : derived.cb_confirming_accounts
      };
      summary.abnormal_groups = (rawSum && rawSum.abnormal_groups != null)
        ? Number(rawSum.abnormal_groups)
        : (summary.critical_groups + summary.spof_groups + summary.warning_groups);

      var degraded = Boolean(ov && ov.group_topology_degraded);
      var degradedReason = String((ov && (ov.group_topology_warning || ov.group_topology_degraded_reason)) || '').trim();

      return {
        engineVersion: engineVersion,
        isV1: engineVersion === 'v1',
        groups: groups,
        byCanonicalKey: byCanonicalKey,
        summary: summary,
        degraded: degraded,
        degradedReason: degradedReason
      };
    }

    function extractAccountGroups(acc, topo) {
      var explicit = [];
      var fallbackKey = '';
      var byKey = (topo && topo.byCanonicalKey) || Object.create(null);
      if (acc && Array.isArray(acc.groups) && acc.groups.length > 0) {
        for (var i = 0; i < acc.groups.length; i++) {
          var g = acc.groups[i];
          if (!g || typeof g !== 'object') continue;
          var gk = String(g.group_key || (g.group_id != null ? ('group:' + g.group_id) : ''));
          if (!gk) continue;
          var ck = canonicalizeGroupKeyForMatch(gk);
          var isFb = Boolean(g.is_platform_fallback) || ck.indexOf('platform:') === 0;
          if (isFb) {
            if (!fallbackKey) fallbackKey = gk;
          } else {
            var meta = byKey[ck];
            explicit.push({
              groupKey: meta ? meta.groupKey : gk,
              canonicalKey: ck,
              groupName: String(g.group_name || g.display_name || (meta && meta.displayName) || gk)
            });
          }
        }
      } else if (acc && Array.isArray(acc.group_ids) && acc.group_ids.length > 0) {
        for (var j = 0; j < acc.group_ids.length; j++) {
          var gid = acc.group_ids[j];
          var gKey = (Array.isArray(acc.group_keys) && acc.group_keys[j]) ? String(acc.group_keys[j]) : ('group:' + gid);
          var cKey = canonicalizeGroupKeyForMatch(gKey);
          var gMeta = byKey[cKey];
          var gName = (Array.isArray(acc.group_names) && acc.group_names[j])
            ? String(acc.group_names[j])
            : ((gMeta && gMeta.displayName) || ('Group #' + gid));
          explicit.push({
            groupKey: gMeta ? gMeta.groupKey : gKey,
            canonicalKey: cKey,
            groupName: gName
          });
        }
      } else if (acc && Array.isArray(acc.group_keys) && acc.group_keys.length > 0) {
        for (var k = 0; k < acc.group_keys.length; k++) {
          var rawK = String(acc.group_keys[k] || '');
          if (!rawK) continue;
          var canK = canonicalizeGroupKeyForMatch(rawK);
          var mK = byKey[canK];
          if (canK.indexOf('platform:') === 0) {
            if (!fallbackKey) fallbackKey = mK ? mK.groupKey : rawK;
          } else {
            explicit.push({
              groupKey: mK ? mK.groupKey : rawK,
              canonicalKey: canK,
              groupName: (mK && mK.displayName) || rawK
            });
          }
        }
      }

      if (!fallbackKey && acc && acc.platform) {
        var platCan = 'platform:' + String(acc.platform).toLowerCase();
        if (byKey[platCan]) {
          fallbackKey = byKey[platCan].groupKey;
        }
      }

      return {
        explicit: explicit,
        fallbackKey: fallbackKey
      };
    }

    function accountMatchesGroupFilter(acc, selectedKey, selectedGroupObj, topo) {
      if (!selectedKey) return true;
      var targetCan = canonicalizeGroupKeyForMatch(selectedKey);
      if (selectedGroupObj && Array.isArray(selectedGroupObj.accountIds) && selectedGroupObj.accountIds.length > 0) {
        if (selectedGroupObj.accountIds.indexOf(Number(acc.account_id)) !== -1) return true;
      }
      var ag = extractAccountGroups(acc, topo);
      for (var i = 0; i < ag.explicit.length; i++) {
        if (ag.explicit[i].canonicalKey === targetCan) return true;
      }
      if (ag.explicit.length === 0) {
        if (ag.fallbackKey && canonicalizeGroupKeyForMatch(ag.fallbackKey) === targetCan) return true;
        if (acc && acc.platform && ('platform:' + String(acc.platform).toLowerCase()) === targetCan) return true;
      }
      if (acc && Array.isArray(acc.group_keys)) {
        for (var j = 0; j < acc.group_keys.length; j++) {
          if (canonicalizeGroupKeyForMatch(acc.group_keys[j]) === targetCan) return true;
        }
      }
      return false;
    }

    function filterOverviewAccounts(ov) {
      var topo = extractOverviewTopology(ov);
      var allAccs = (ov && Array.isArray(ov.accounts)) ? ov.accounts : [];
      var selectedKey = sched.overviewGroupFilter || null;
      var selectedCan = selectedKey ? canonicalizeGroupKeyForMatch(selectedKey) : '';
      var selectedGroup = selectedCan ? (topo.byCanonicalKey[selectedCan] || null) : null;

      var groupAccs = selectedKey
        ? allAccs.filter(function (a) { return accountMatchesGroupFilter(a, selectedKey, selectedGroup, topo); })
        : allAccs;
      var filteredAccs = groupAccs.filter(function (a) { return matchesAccountSearch(a, sched.overviewSearch); });

      return {
        topo: topo,
        allAccs: allAccs,
        groupAccs: groupAccs,
        filteredAccs: filteredAccs,
        selectedKey: selectedKey,
        selectedCan: selectedCan,
        selectedGroup: selectedGroup,
        hasGroupFilter: !!selectedKey,
        hasNameFilter: String(sched.overviewSearch || '').trim().length > 0
      };
    }

    function renderToolbarGroupCapacityPillHtml() {
      var ov = sched.overviewData;
      if (!ov || typeof ov !== 'object') return '';
      var topo = extractOverviewTopology(ov);
      var sum = topo.summary;
      var highRiskCount = sum.critical_groups + sum.spof_groups;
      if (sum.total_groups === 0 && !topo.degraded) return '';

      var tipParts = [];
      if (sum.critical_groups > 0) tipParts.push(sum.critical_groups + ' 组黑洞');
      if (sum.spof_groups > 0) tipParts.push(sum.spof_groups + ' 组单点风险');
      if (sum.warning_groups > 0) tipParts.push(sum.warning_groups + ' 组预警');
      if (sum.healthy_groups > 0) tipParts.push(sum.healthy_groups + ' 组健康');
      if (topo.degraded) tipParts.push('拓扑数据已降级');
      var tip = '分组 SLA 容量：' + (tipParts.length > 0 ? tipParts.join(' · ') : '暂无分组') + '（点击查看拓扑）';

      var modCls = '';
      var iconHtml = '';
      var label = '';
      if (highRiskCount > 0) {
        modCls = 's2p-aq-grp-tb-critical';
        iconHtml = '<svg class="s2p-aq-grp-tb-ico" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M8 2.2 14.2 13H1.8L8 2.2Z"/><line x1="8" y1="6.2" x2="8" y2="9.3"/><circle cx="8" cy="11.3" r="0.6" fill="currentColor" stroke="none"/></svg>';
        label = '全局 ' + highRiskCount + ' 组容量高危';
      } else if (sum.warning_groups > 0) {
        modCls = 's2p-aq-grp-tb-warning';
        iconHtml = '<span class="s2p-aq-grp-tb-dot" aria-hidden="true"></span>';
        label = '全局 ' + sum.warning_groups + ' 组容量预警';
      } else if (topo.degraded) {
        modCls = 's2p-aq-grp-tb-degraded';
        iconHtml = '<span class="s2p-aq-grp-tb-dot-hollow" aria-hidden="true"></span>';
        label = '分组拓扑降级';
      } else {
        modCls = 's2p-aq-grp-tb-healthy';
        iconHtml = '<span class="s2p-aq-grp-tb-dot" aria-hidden="true"></span>';
        label = sum.total_groups + ' 组健康';
      }

      return '<button type="button" class="s2p-aq-grp-tb-pill ' + modCls + '" data-s2p-grp-open-topology="1" title="' + escapeHtml(tip) + '" aria-label="' + escapeHtml(tip) + '">' +
        iconHtml +
        '<span>' + escapeHtml(label) + '</span>' +
      '</button>';
    }

    function loadToolbarOverviewSilent(forceRefresh) {
      if (!state.mounted || state.authPaused) return;
      var seq = ++sched.toolbarOverviewSeq;
      if (sched.toolbarOverviewAbortController) {
        try { sched.toolbarOverviewAbortController.abort(); } catch (_) {}
      }
      var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
      sched.toolbarOverviewAbortController = controller;
      var path = '/scoring/overview' + (forceRefresh ? '?refresh=true' : '');
      apiFetch(path, {
        signal: controller ? controller.signal : undefined,
        ignore404: true,
        ignoreAuthError: true
      }).then(function (data) {
        if (!state.mounted || seq !== sched.toolbarOverviewSeq) return;
        if (!data || typeof data !== 'object') return;
        syncConfigVersion(data.config_version);
        var hasPayload = Array.isArray(data.groups) || Array.isArray(data.group_topology) || Array.isArray(data.accounts) || data.group_topology_degraded === true;
        if (!hasPayload) return;
        sched.overviewData = data;
        renderToolbar();
        if (sched.open && sched.tab === 'overview') {
          renderSchedPanel();
        }
      }).catch(function () {});
    }

    function clearGroupBandFlash() {
      if (sched.groupBandFlashTimer) {
        window.clearTimeout(sched.groupBandFlashTimer);
        sched.groupBandFlashTimer = null;
      }
      sched.groupBandFlashing = false;
      if (sched.el) {
        var band = sched.el.querySelector('#s2p-grp-topology-band');
        if (band && band.classList) band.classList.remove('s2p-aq-grp-band-flash');
      }
    }

    function scrollAndFlashGroupTopologyBand() {
      if (!sched.el) return;
      var band = sched.el.querySelector('#s2p-grp-topology-band');
      if (!band) return;
      sched.pendingScrollToTopology = false;
      try {
        if (typeof band.scrollIntoView === 'function') {
          band.scrollIntoView({ behavior: 'smooth', block: 'start' });
        }
        if (typeof band.focus === 'function') {
          band.focus({ preventScroll: true });
        }
      } catch (_) {}
      sched.groupBandFlashing = true;
      band.classList.add('s2p-aq-grp-band-flash');
      if (sched.groupBandFlashTimer) window.clearTimeout(sched.groupBandFlashTimer);
      sched.groupBandFlashTimer = window.setTimeout(function () {
        sched.groupBandFlashTimer = null;
        sched.groupBandFlashing = false;
        if (band && band.isConnected) band.classList.remove('s2p-aq-grp-band-flash');
      }, 1200);
    }

    function showGroupPinToast(type, text, timeout) {
      if (sched.pinToastTimer) {
        window.clearTimeout(sched.pinToastTimer);
        sched.pinToastTimer = null;
      }
      sched.pinToast = { type: type === 'err' ? 'err' : 'ok', text: String(text || '') };
      var duration = timeout || (type === 'err' ? 5000 : 3500);
      sched.pinToastTimer = window.setTimeout(function () {
        sched.pinToastTimer = null;
        sched.pinToast = null;
        if (sched.open) renderSchedPanel();
      }, duration);
    }

    function dismissGroupPinToast() {
      if (sched.pinToastTimer) {
        window.clearTimeout(sched.pinToastTimer);
        sched.pinToastTimer = null;
      }
      sched.pinToast = null;
    }

    function renderGroupPinToastHtml() {
      if (!sched.pinToast || !sched.pinToast.text) return '';
      var isErr = sched.pinToast.type === 'err';
      var cls = isErr ? 's2p-aq-grp-toast-err' : 's2p-aq-grp-toast-ok';
      var roleAttr = isErr ? 'role="alert" aria-live="assertive"' : 'role="status" aria-live="polite"';
      return '<div class="s2p-aq-grp-toast ' + cls + '" data-s2p-grp-toast="1" ' + roleAttr + '>' +
        '<span class="s2p-aq-grp-toast-msg">' + escapeHtml(sched.pinToast.text) + '</span>' +
        '<button type="button" class="s2p-aq-grp-toast-close" data-s2p-grp-toast-close="1" aria-label="关闭提示" title="关闭">×</button>' +
      '</div>';
    }

    function withExpectedVersion(payload, version) {
      if (version > 0) payload.expected_config_version = version;
      return payload;
    }

    // A delayed overview must not undo the version returned by a newer Pin.
    function syncConfigVersion(version) {
      if (state.config && version > 0 && !(state.config.config_version > version)) {
        state.config.config_version = version;
      }
    }

    function recoverConfigConflict(err) {
      syncConfigVersion(err && err.data && err.data.current_config_version);
      apiFetch('/config', { ignore404: true }).then(function (latest) {
        if (!state.mounted || !latest || state.config.config_version > (latest.config_version || 0)) return;
        state.config = mergeConfig(latest);
        applyThresholdsFromConfig(state.config);
        renderToolbar();
      }).catch(function () {});
    }

    function toggleAccountPin(accountId, nextPinned, accountName) {
      var idNum = Number(accountId);
      if (!state.mounted || !isFinite(idNum) || idNum <= 0) return;
      var idKey = String(idNum);
      if (sched.pinPendingIds[idKey]) return;

      var pending = { controller: typeof AbortController !== 'undefined' ? new AbortController() : null };
      sched.pinPendingIds[idKey] = pending;
      if (state.drawerAccountId === idKey) renderDrawerControlSlot();
      renderSchedPanel();

      var accLabel = String(accountName || ('账号 #' + idNum));

      apiFetch('/scheduling/pin', {
        signal: pending.controller && pending.controller.signal,
        method: 'POST',
        ignore404: true,
        body: withExpectedVersion({ account_id: idNum, pinned: Boolean(nextPinned) }, state.config && state.config.config_version)
      }).then(function (res) {
        if (sched.pinPendingIds[idKey] !== pending) return;
        delete sched.pinPendingIds[idKey];
        if (!state.mounted) return;
        syncConfigVersion(res && res.config_version);
        var finalPinned = (res && typeof res.pinned === 'boolean') ? res.pinned : Boolean(nextPinned);

        if (state.config && state.config.scoring) {
          if (!state.config.scoring.scheduling) state.config.scoring.scheduling = {};
          if (res && Array.isArray(res.pinned_account_ids)) {
            state.config.scoring.scheduling.pinned_account_ids = res.pinned_account_ids.slice();
          }
          if (res && typeof res.scheduling_mode === 'string' && res.scheduling_mode) {
            state.config.scoring.scheduling.mode = res.scheduling_mode;
          }
        }

        if (sched.overviewData && Array.isArray(sched.overviewData.accounts)) {
          var pinnedCnt = 0;
          for (var i = 0; i < sched.overviewData.accounts.length; i++) {
            var a = sched.overviewData.accounts[i];
            if (Number(a.account_id) === idNum) {
              a.pinned = finalPinned;
              if (finalPinned) {
                a.hysteresis_status = 'pinned';
              } else if (a.hysteresis_status === 'pinned') {
                a.hysteresis_status = 'steady';
              }
            }
            if (a.pinned) pinnedCnt++;
          }
          if (sched.overviewData.summary && typeof sched.overviewData.summary === 'object') {
            sched.overviewData.summary.pinned_count = (res && res.pinned_count != null) ? Number(res.pinned_count) : pinnedCnt;
          }
        }

        var metric = state.metricsCache.get(idKey);
        if (metric) metric.pinned = finalPinned;
        scheduleSync();
        if (state.drawerAccountId === idKey && state.drawerData) {
          if (state.drawerData.summary) state.drawerData.summary.pinned = finalPinned;
          renderDrawerControlSlot();
          loadDrawerAudit();
        }
        if (sched.open) loadAuditList(true, false);
        else sched.auditData = null;
        var warnings = res && res.persistence_warnings;
        if (warnings && warnings.length) itvToast(idKey, warnings.join(' · '), true);
        else itvToast(idKey,
          finalPinned
            ? ('已固定「' + accLabel + '」，暂停自动调权')
            : ('已取消「' + accLabel + '」的 Pin 保护')
        );
        renderSchedPanel();
        loadScoringOverview(true, { silentRefresh: true });
      }).catch(function (err) {
        if (sched.pinPendingIds[idKey] !== pending) return;
        delete sched.pinPendingIds[idKey];
        if (!state.mounted) return;
        var errMsg = (err && (err.code === 401 || err.code === 403))
          ? '管理员会话已过期，请刷新页面重新登录'
          : ((err && err.message) ? err.message : '请求失败');
        if (err && err.reason === 'CONFIG_VERSION_CONFLICT') {
          recoverConfigConflict(err);
          errMsg = '配置已更新，请核对后重试';
        }
        if (state.drawerAccountId === idKey) renderDrawerControlSlot();
        itvToast(idKey, 'Pin 操作失败：' + errMsg, true);
        renderSchedPanel();
      });
    }

    function openSchedPanel(initialTab, opts) {
      hideTooltip();
      closePopover();
      sched.open = true;
      if (opts && opts.auditAccountId) {
        sched.auditTrigger = 'all';
        sched.auditOnlyReal = sched.auditOnlyIssues = false;
        setAuditAccount(String(opts.auditAccountId), opts.auditAccountName);
      }
      if (initialTab) sched.tab = initialTab;
      if (opts && opts.expandTopology) {
        sched.groupTopologyCollapsed = false;
      }
      sched.pendingScrollToTopology = !!(opts && opts.scrollToTopology);
      sched.confirmApplyLive = false;
      renderToolbar();
      renderSchedPanel();
      if (sched.pendingScrollToTopology && sched.tab === 'overview' && sched.overviewData) {
        scrollAndFlashGroupTopologyBand();
      }
      loadAlertConfig(true);
      if (sched.tab === 'daily') {
        loadActiveEvalReport(false);
      } else if (sched.tab === 'overview') {
        loadScoringOverview(false);
      } else if (sched.tab === 'audit') {
        loadAuditList(false, false);
      } else if (sched.tab === 'alerts') {
        loadAlertHistory(false, false);
      }
    }

    function closeSchedPanel() {
      if (sched.wdAbort) sched.wdAbort.abort();
      sched.wdAbort = null;
      clearJumpFlash();
      sched.pendingIntervention = null; sched.wdExpanded = false; sched.watchdog = null; sched.wdSeq = (sched.wdSeq || 0) + 1;
      closeRollbackModal(true);
      sched.reqSeq += 1;
      sched.auditReqSeq += 1;
      sched.applySeq += 1;
      alerts.histReqSeq += 1;
      if (sched.applyAbortController && sched.applyIsDryRun) {
        try { sched.applyAbortController.abort(); } catch (_) {}
      }
      sched.applyAbortController = null;
      sched.applyIsDryRun = false;
      sched.applying = false;
      if (sched.abortController) {
        try { sched.abortController.abort(); } catch (_) {}
        sched.abortController = null;
      }
      if (sched.auditAbortController) {
        try { sched.auditAbortController.abort(); } catch (_) {}
        sched.auditAbortController = null;
      }
      if (alerts.histAbortController) {
        try { alerts.histAbortController.abort(); } catch (_) {}
        alerts.histAbortController = null;
      }
      if (alerts.configAbortController) {
        try { alerts.configAbortController.abort(); } catch (_) {}
        alerts.configAbortController = null;
      }
      alerts.histLoading = false;
      alerts.histLoadingMore = false;
      sched.open = false;
      if (!settings.mounted) stopAlertTimers();
      clearAuditTimers();
      clearGroupTopologyTimers();
      clearFinOpsTransientState({ removeTip: true });
      sched.pendingScrollToTopology = false;
      sched.auditCopiedRunId = '';
      sched.auditHighlightedRunId = '';
      clearSchedLoadingFlags();
      sched.confirmApplyLive = false;
      if (sched.el) {
        sched.el.remove();
        sched.el = null;
      }
      renderToolbar();
    }

    function loadDailyDatesAndReport(forceRefresh) {
      if (!state.mounted || !sched.open) return;
      var seq = ++sched.reqSeq;
      if (sched.abortController) {
        try { sched.abortController.abort(); } catch (_) {}
      }
      var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
      sched.abortController = controller;
      clearSchedLoadingFlags();
      sched.dailyLoading = true;
      sched.dailyError = null;
      renderSchedPanel();

      var sig = controller ? controller.signal : undefined;
      var qs = [];
      if (sched.dailyDate) qs.push('date=' + encodeURIComponent(sched.dailyDate));
      if (forceRefresh) qs.push('refresh=true');
      var dailyPath = '/daily' + (qs.length ? '?' + qs.join('&') : '');

      var datesReq = apiFetch('/daily/dates', { signal: sig, ignore404: true }).catch(function () { return null; });
      var reportReq = apiFetch(dailyPath, { signal: sig });

      Promise.all([datesReq, reportReq]).then(function (res) {
        if (!state.mounted || !sched.open || seq !== sched.reqSeq || sched.periodPreset !== 'single') return;
        sched.dailyLoading = false;
        if (res[0] && Array.isArray(res[0].dates)) {
          sched.dailyDates = res[0].dates;
        }
        sched.dailyData = res[1];
        if (res[1] && res[1].date && !sched.dailyDate) {
          sched.dailyDate = res[1].date;
        }
        renderSchedPanel();
      }).catch(function (err) {
        if (seq !== sched.reqSeq) return;
        sched.dailyLoading = false;
        if (!state.mounted || !sched.open) return;
        if (err && (err.name === 'AbortError' || err.code === 404 || err.code === 401 || err.code === 403)) {
          renderSchedPanel();
          return;
        }
        sched.dailyError = (err && err.message) ? err.message : '加载每日充值评估报告失败';
        renderSchedPanel();
      });
    }

    function loadPeriodReport(forceRefresh) {
      if (!state.mounted || !sched.open) return;
      var preset = sched.periodPreset;
      if (preset === 'single') {
        loadDailyDatesAndReport(forceRefresh);
        return;
      }
      if (preset === 'custom') {
        var sd = String(sched.periodStartDate || '').trim();
        var ed = String(sched.periodEndDate || '').trim();
        if (!/^\d{4}-\d{2}-\d{2}$/.test(sd) || !/^\d{4}-\d{2}-\d{2}$/.test(ed) || sd > ed) {
          sched.reqSeq += 1;
          if (sched.abortController) {
            try { sched.abortController.abort(); } catch (_) {}
            sched.abortController = null;
          }
          clearSchedLoadingFlags();
          sched.periodError = '请选择有效的起止日期（开始日期不能晚于结束日期）';
          renderSchedPanel();
          return;
        }
      }
      var seq = ++sched.reqSeq;
      if (sched.abortController) {
        try { sched.abortController.abort(); } catch (_) {}
      }
      var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
      sched.abortController = controller;
      clearSchedLoadingFlags();
      sched.periodLoading = true;
      sched.periodError = null;
      renderSchedPanel();

      var sig = controller ? controller.signal : undefined;
      var qs = ['preset=' + encodeURIComponent(preset)];
      if (preset === 'custom') {
        qs.push('start_date=' + encodeURIComponent(sched.periodStartDate));
        qs.push('end_date=' + encodeURIComponent(sched.periodEndDate));
      }
      if (forceRefresh) qs.push('refresh=true');

      apiFetch('/period?' + qs.join('&'), { signal: sig }).then(function (data) {
        if (!state.mounted || !sched.open || seq !== sched.reqSeq || sched.periodPreset !== preset) return;
        sched.periodLoading = false;
        sched.periodData = data;
        if (data) {
          if (data.start_date && (!sched.periodStartDate || preset !== 'custom')) {
            sched.periodStartDate = data.start_date;
          }
          if (data.end_date && (!sched.periodEndDate || preset !== 'custom')) {
            sched.periodEndDate = data.end_date;
          }
        }
        renderSchedPanel();
      }).catch(function (err) {
        if (seq !== sched.reqSeq) return;
        sched.periodLoading = false;
        if (!state.mounted || !sched.open) return;
        if (err && (err.name === 'AbortError' || err.code === 404 || err.code === 401 || err.code === 403)) {
          renderSchedPanel();
          return;
        }
        sched.periodError = (err && err.message) ? err.message : '加载周期质量评估报告失败';
        renderSchedPanel();
      });
    }

    function loadScoringOverview(forceRefresh, opts) {
      var silentRefresh = !!(opts && opts.silentRefresh);
      if (!state.mounted || (!sched.open && !silentRefresh)) return;
      var seq = ++sched.reqSeq;
      if (sched.abortController) {
        try { sched.abortController.abort(); } catch (_) {}
      }
      var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
      sched.abortController = controller;
      if (!silentRefresh) {
        clearSchedLoadingFlags();
        sched.overviewLoading = true;
        sched.overviewError = null;
        renderSchedPanel();
      }

      var path = '/scoring/overview' + (forceRefresh ? '?refresh=true' : '');
      apiFetch(path, {
        signal: controller ? controller.signal : undefined,
        ignore404: silentRefresh
      }).then(function (data) {
        if (!state.mounted || seq !== sched.reqSeq) return;
        sched.overviewLoading = false;
        syncConfigVersion(data && data.config_version);
        sched.overviewData = data;
        renderToolbar();
        if (sched.open) {
          renderSchedPanel();
          finishWatchdogJump();
          if (sched.pendingScrollToTopology && sched.tab === 'overview') {
            scrollAndFlashGroupTopologyBand();
          }
        }
      }).catch(function (err) {
        if (seq !== sched.reqSeq) return;
        sched.overviewLoading = false;
        if (silentRefresh) return;
        if (!state.mounted || !sched.open) return;
        if (err && (err.name === 'AbortError' || err.code === 404 || err.code === 401 || err.code === 403)) {
          renderSchedPanel();
          return;
        }
        sched.overviewError = (err && err.message) ? err.message : '加载动态评分概览失败';
        renderSchedPanel();
      });
    }

    function runSchedulingApply(dryRun) {
      if (!state.mounted || sched.applying) return;
      var seq = ++sched.applySeq;

      function finalizeApply() {
        if (seq === sched.applySeq) {
          sched.applying = false;
          sched.applyAbortController = null;
          sched.applyIsDryRun = false;
        }
      }

      var req;
      try {
        if (sched.applyAbortController && sched.applyIsDryRun) {
          try { sched.applyAbortController.abort(); } catch (_) {}
        }
        var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
        sched.applyAbortController = controller;
        sched.applyIsDryRun = !!dryRun;
        sched.applying = true;
        sched.confirmApplyLive = false;
        sched.applyError = null;
        sched.applyResult = null;
        renderSchedPanel();

        req = apiFetch('/scheduling/apply', {
          method: 'POST',
          signal: controller ? controller.signal : undefined,
          body: {
            dry_run: !!dryRun,
            account_ids: [],
            force_ignore_cooldown: false,
            reason: dryRun ? 'dry-run preview from admin UI' : 'manual sync from admin UI'
          }
        });
      } catch (syncErr) {
        finalizeApply();
        if (seq === sched.applySeq && state.mounted && sched.open) {
          sched.applyError = (syncErr && syncErr.message) ? syncErr.message : '优先级同步请求失败';
          try { renderSchedPanel(); } catch (_) {}
        }
        return;
      }

      req.then(function (record) {
        finalizeApply();
        if (seq !== sched.applySeq || !state.mounted || !sched.open) return;
        sched.applyResult = record;
        if (!dryRun) {
          sched.auditData = null;
          sched.auditDefaultExpandedDone = false;
          state.metricsCache.clear();
          triggerBatchFetch(true);
          loadScoringOverview(true);
          loadDiagnosticsSilent(true);
        } else {
          renderSchedPanel();
        }
      }).catch(function (err) {
        finalizeApply();
        if (seq !== sched.applySeq || !state.mounted || !sched.open) return;
        if (err && (err.name === 'AbortError' || err.code === 404)) {
          renderSchedPanel();
          return;
        }
        if (err && (err.code === 401 || err.code === 403)) {
          sched.applyError = '管理员会话已过期，请刷新页面重新登录';
          renderSchedPanel();
          return;
        }
        sched.applyError = (err && err.message) ? err.message : '优先级同步请求失败';
        renderSchedPanel();
      });
    }

    /* -------------------- Audit Timeline & Rollback Modal Logic (Item 38) -------------------- */

    var AUDIT_PAGE_LIMIT = 20;

    function formatAuditShortRunId(runId) {
      var raw = String(runId || '').trim();
      if (!raw) return '--------';
      var idx = raw.lastIndexOf('-');
      if (idx > 0 && idx < raw.length - 1) {
        var tail = raw.slice(idx + 1);
        if (tail.length >= 6 && tail.length <= 12) return tail;
      }
      return raw.slice(0, 8);
    }

    function formatAuditTimestamp(isoStr) {
      if (!isoStr) return { shortText: '—', fullTitle: '—' };
      var d = new Date(isoStr);
      if (isNaN(d.getTime())) return { shortText: String(isoStr), fullTitle: String(isoStr) };
      var mm = pad2(d.getMonth() + 1);
      var dd = pad2(d.getDate());
      var hh = pad2(d.getHours());
      var mi = pad2(d.getMinutes());
      var ss = pad2(d.getSeconds());
      var shortText = mm + '-' + dd + ' ' + hh + ':' + mi + ':' + ss;
      var fullLocal = d.getFullYear() + '-' + shortText;
      var diffSec = Math.floor((Date.now() - d.getTime()) / 1000);
      var rel = '';
      if (diffSec >= 0 && diffSec < 60) rel = diffSec + ' 秒前';
      else if (diffSec >= 60 && diffSec < 3600) rel = Math.floor(diffSec / 60) + ' 分钟前';
      else if (diffSec >= 3600 && diffSec < 86400) rel = Math.floor(diffSec / 3600) + ' 小时前';
      else if (diffSec >= 86400) rel = Math.floor(diffSec / 86400) + ' 天前';
      return {
        shortText: shortText,
        fullTitle: rel ? (fullLocal + ' (' + rel + ')') : fullLocal
      };
    }

    function isChangeRollbackable(ch) {
      if (!ch || !(Number(ch.account_id) > 0)) return false;
      if (ch.status === 'applied') return ch.priority_applied !== false || ch.schedulable_applied === true;
      if (ch.status === 'partial_failed') {
        var prioApplied = ch.priority_applied != null ? !!ch.priority_applied : (ch.old_priority !== ch.new_priority);
        var schedApplied = ch.schedulable_applied != null ? !!ch.schedulable_applied : hasAuditSchedChange(ch);
        return prioApplied || schedApplied;
      }
      return false;
    }

    function computeAuditEntryStats(entry) {
      var changes = Array.isArray(entry && entry.changes) ? entry.changes : [];
      var prioChanged = 0;
      var circuitBreaks = 0;
      var recoveries = 0;
      var failed = 0;
      var partialFailed = 0;
      var applied = 0;
      var rollbackable = 0;
      for (var i = 0; i < changes.length; i++) {
        var ch = changes[i] || {};
        if (ch.status === 'applied') applied++;
        if (ch.status === 'failed') failed++;
        if (ch.status === 'partial_failed') {
          partialFailed++;
          failed++;
        }
        if (isChangeRollbackable(ch)) rollbackable++;
        if (entry.trigger === 'pin') continue;
        if (ch.old_priority !== ch.new_priority && ch.status !== 'skipped' && ch.priority_applied !== false) prioChanged++;
        var schedChanged = !!ch.schedulable_changed ||
          (ch.old_schedulable != null && ch.new_schedulable != null && ch.old_schedulable !== ch.new_schedulable);
        if (schedChanged && ch.schedulable_applied !== false) {
          if (ch.new_schedulable === false) circuitBreaks++;
          else if (ch.new_schedulable === true) recoveries++;
        }
      }
      if (entry && entry.summary) {
        if (typeof entry.summary.failed === 'number' && entry.summary.failed > failed) failed = entry.summary.failed;
        if (typeof entry.summary.partial_failed === 'number' && entry.summary.partial_failed > partialFailed) partialFailed = entry.summary.partial_failed;
        if (typeof entry.summary.applied === 'number' && entry.summary.applied > applied) applied = entry.summary.applied;
        if (!changes.length && applied > rollbackable) rollbackable = applied;
        if (!changes.length && partialFailed > 0 && rollbackable === 0) rollbackable = partialFailed;
      }
      return {
        prioChanged: prioChanged,
        circuitBreaks: circuitBreaks,
        recoveries: recoveries,
        failed: failed,
        partialFailed: partialFailed,
        applied: applied,
        rollbackable: rollbackable
      };
    }

    function getAuditLinkedRollbackId(entry) {
      if (!entry) return '';
      if (entry.rolled_back_by_run_id) return String(entry.rolled_back_by_run_id);
      if (Array.isArray(entry.rolled_back_by_run_ids) && entry.rolled_back_by_run_ids.length > 0) {
        return String(entry.rolled_back_by_run_ids[0]);
      }
      return '';
    }

    function loadAuditList(forceRefresh, appendMore) {
      if (!state.mounted || !sched.open) return;
      var seq = ++sched.auditReqSeq;
      if (sched.auditAbortController) {
        try { sched.auditAbortController.abort(); } catch (_) {}
      }
      var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
      sched.auditAbortController = controller;

      var existingEntries = (appendMore && sched.auditData && Array.isArray(sched.auditData.entries))
        ? sched.auditData.entries
        : [];
      var offset = appendMore ? existingEntries.length : 0;

      if (appendMore) {
        sched.auditLoadingMore = true;
      } else {
        sched.auditLoading = true;
        sched.auditLoadingMore = false;
      }
      sched.auditError = null;
      renderSchedPanel();

      var qs = 'limit=' + AUDIT_PAGE_LIMIT + '&offset=' + offset + '&trigger=' + encodeURIComponent(sched.auditTrigger || 'all');
      if (sched.auditAccountId) qs += '&account_id=' + encodeURIComponent(sched.auditAccountId);
      apiFetch('/scheduling/audit?' + qs, {
        signal: controller ? controller.signal : undefined,
        ignore404: true
      }).then(function (data) {
        if (!state.mounted || !sched.open || seq !== sched.auditReqSeq) return;
        sched.auditLoading = false;
        sched.auditLoadingMore = false;

        var incoming = (data && Array.isArray(data.entries)) ? data.entries : [];
        var merged;
        if (appendMore) {
          var seen = Object.create(null);
          merged = [];
          for (var i = 0; i < existingEntries.length; i++) {
            var e0 = existingEntries[i];
            if (e0 && e0.run_id) seen[e0.run_id] = true;
            merged.push(e0);
          }
          for (var j = 0; j < incoming.length; j++) {
            var e1 = incoming[j];
            if (e1 && e1.run_id && seen[e1.run_id]) continue;
            merged.push(e1);
          }
        } else {
          merged = incoming;
        }

        var totalAvail = (data && typeof data.total_available === 'number') ? data.total_available : merged.length;
        var hasMore = (data && typeof data.has_more === 'boolean') ? data.has_more : (merged.length < totalAvail);

        sched.auditData = {
          entries: merged,
          total_available: totalAvail,
          has_more: hasMore,
          limit: (data && data.limit) || AUDIT_PAGE_LIMIT,
          offset: offset,
          trigger: (data && data.trigger) || sched.auditTrigger || 'all'
        };

        if (!appendMore && !sched.auditDefaultExpandedDone && merged.length > 0 && merged[0] && merged[0].run_id) {
          sched.auditExpandedRuns = Object.create(null);
          sched.auditExpandedRuns[merged[0].run_id] = true;
          sched.auditDefaultExpandedDone = true;
        }
        renderSchedPanel();
      }).catch(function (err) {
        if (seq !== sched.auditReqSeq) return;
        sched.auditLoading = false;
        sched.auditLoadingMore = false;
        if (!state.mounted || !sched.open) return;
        if (err && err.name === 'AbortError') {
          renderSchedPanel();
          return;
        }
        if (err && err.code === 404) {
          sched.auditError = {
            code: 404,
            message: '后端暂未启用审计接口，请确认 plugin-host 已更新至支持变更审计的版本'
          };
          renderSchedPanel();
          return;
        }
        if (err && (err.code === 401 || err.code === 403)) {
          sched.auditError = {
            code: err.code,
            message: '当前登录态已失效或无管理员权限，请重新登录后重试'
          };
          renderSchedPanel();
          return;
        }
        sched.auditError = {
          code: (err && err.code) || 500,
          message: (err && err.message) ? err.message : '加载变更审计时间线失败'
        };
        renderSchedPanel();
      });
    }

    function copyAuditRunId(runId) {
      if (!runId) return;
      try {
        if (navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
          navigator.clipboard.writeText(runId).catch(function () {});
        }
      } catch (_) {}
      sched.auditCopiedRunId = runId;
      if (sched.auditCopyTimer) {
        window.clearTimeout(sched.auditCopyTimer);
      }
      sched.auditCopyTimer = window.setTimeout(function () {
        sched.auditCopyTimer = null;
        sched.auditCopiedRunId = '';
        if (state.mounted && sched.open && sched.tab === 'audit') {
          renderSchedPanel();
        }
      }, 1200);
      renderSchedPanel();
    }

    function jumpToAuditRunCard(runId) {
      if (!runId || !sched.el) return;
      sched.auditExpandedRuns[runId] = true;
      sched.auditHighlightedRunId = runId;
      if (sched.auditHighlightTimer) {
        window.clearTimeout(sched.auditHighlightTimer);
      }
      sched.auditHighlightTimer = window.setTimeout(function () {
        sched.auditHighlightTimer = null;
        sched.auditHighlightedRunId = '';
        if (state.mounted && sched.open && sched.tab === 'audit') {
          var prevFlash = sched.el && sched.el.querySelector('.s2p-aq-audit-card-flash');
          if (prevFlash) prevFlash.classList.remove('s2p-aq-audit-card-flash');
        }
      }, 1200);
      renderSchedPanel();
      try {
        var card = sched.el.querySelector('[data-s2p-audit-card="' + String(runId).replace(/"/g, '') + '"]');
        if (card && typeof card.scrollIntoView === 'function') {
          card.scrollIntoView({ behavior: 'smooth', block: 'center' });
        }
      } catch (_) {}
    }

    function hasAuditSchedChange(ch) {
      if (!ch) return false;
      return !!ch.schedulable_changed ||
        (ch.old_schedulable != null && ch.new_schedulable != null && ch.old_schedulable !== ch.new_schedulable);
    }

    function renderAuditSchedBadgeHtml(ch, intervention) {
      if (!hasAuditSchedChange(ch)) {
        return '<span class="s2p-aq-audit-sched-none">—</span>';
      }
      if (ch.new_schedulable === false) {
        return '<span class="s2p-aq-audit-sched-off">' + (intervention ? '手动摘流' : '熔断停用') + '</span>';
      }
      return '<span class="s2p-aq-audit-sched-on">已恢复</span>';
    }

    function renderAuditRowStatusHtml(ch) {
      var st = String(ch.status || '');
      if (st === 'applied') {
        var codeText = ch.http_status ? (String(ch.http_status) + ' 成功') : '200 成功';
        return '<span class="s2p-aq-audit-st-ok">' + escapeHtml(codeText) + '</span>';
      }
      if (st === 'dry_run') {
        return '<span class="s2p-aq-audit-st-muted">预演</span>';
      }
      if (st === 'skipped') {
        var skipTitle = ch.reason ? ('跳过：' + ch.reason) : '跳过';
        return '<span class="s2p-aq-audit-st-muted" title="' + escapeHtml(skipTitle) + '">跳过</span>';
      }
      if (st === 'partial_failed') {
        var pfReason = ch.reason || '部分步骤写入成功，支持回滚';
        var pfTip = '部分生效: ' + pfReason;
        return '<span class="s2p-aq-diag-st-partial" title="' + escapeHtml(pfTip) + '">部分生效</span>' +
          '<span class="s2p-aq-audit-st-err-msg" title="' + escapeHtml(pfTip) + '">' + escapeHtml(pfReason) + '</span>';
      }
      var errCodeLabel = ch.http_status ? ('HTTP ' + ch.http_status) : '失败';
      var errReason = ch.reason || '执行失败';
      var fullTip = errCodeLabel + ': ' + errReason;
      return '<span class="s2p-aq-audit-st-err-badge" title="' + escapeHtml(fullTip) + '">' + escapeHtml(errCodeLabel) + '</span>' +
        '<span class="s2p-aq-audit-st-err-msg" title="' + escapeHtml(fullTip) + '">' + escapeHtml(errReason) + '</span>';
    }

    function setAuditAccount(value, name) {
      var text = value.trim(), matches = Object.create(null);
      var id = /^[1-9][0-9]*$/.test(text) ? text : '';
      function match(n, key) {
        if (n && String(n).toLowerCase() === text.toLowerCase()) matches[key] = n;
      }
      if (text && !id) {
        state.accountNames.forEach(match);
        if (sched.overviewData) (sched.overviewData.accounts || []).forEach(function (a) { match(a.name, a.account_id); });
        if (Object.keys(matches).length === 1) id = Object.keys(matches)[0];
      }
      sched.auditAccountId = id;
      sched.auditQuery = text;
      sched.auditAccount = id ? ((name || matches[id] || state.accountNames.get(id) || '') + ' #' + id) : text;
      sched.auditDefaultExpandedDone = false;
      sched.auditData = null;
    }

    function renderSchedAuditTabHtml() {
      var rawEntries = (sched.auditData && Array.isArray(sched.auditData.entries)) ? sched.auditData.entries : [];
      var filteredEntries = rawEntries.filter(function (entry) {
        if (!entry) return false;
        if (sched.auditAccount && !sched.auditAccountId && !(entry.changes || []).some(function (ch) {
          return String(ch.account_name || '').toLowerCase().indexOf(sched.auditQuery.toLowerCase()) >= 0;
        })) return false;
        if (sched.auditTrigger !== 'all' && String(entry.trigger || '').toLowerCase() !== sched.auditTrigger) {
          return false;
        }
        var stats = computeAuditEntryStats(entry);
        if (sched.auditOnlyReal && (entry.dry_run || entry.trigger === 'pin' || stats.rollbackable <= 0)) {
          return false;
        }
        if (sched.auditOnlyIssues && !entry.forced_blackout_override && stats.failed <= 0 && stats.circuitBreaks <= 0) {
          return false;
        }
        return true;
      });

      var bannerHtml = '';
      if (state.authPaused) {
        bannerHtml += '<div class="s2p-aq-audit-auth-warn" role="alert">' +
          '当前处于只读/鉴权暂停状态，所有回滚写操作已禁用，请重新登录后再执行写操作。' +
        '</div>';
      }
      if (sched.auditBanner) {
        var bCls = sched.auditBanner.type === 'warn' ? 's2p-aq-apply-result s2p-aq-apply-result-dry' : 's2p-aq-apply-result s2p-aq-apply-result-ok';
        bannerHtml += '<div class="' + bCls + '" role="status" data-s2p-audit-banner="1">' +
          '<div class="s2p-aq-audit-banner-row">' +
            '<div class="s2p-aq-audit-banner-text">' +
              '<strong>' + escapeHtml(sched.auditBanner.message || '') + '</strong>' +
              (sched.auditBanner.detail ? '<span class="s2p-aq-audit-banner-sub">' + escapeHtml(sched.auditBanner.detail) + '</span>' : '') +
            '</div>' +
            '<button type="button" class="s2p-aq-audit-banner-close" data-s2p-audit-dismiss-banner="1" aria-label="关闭提示">×</button>' +
          '</div>' +
          renderResponseWarningsHtml(sched.auditBanner.persistenceWarnings, sched.auditBanner.guardrailWarnings) +
        '</div>';
      }
      var curMode = state.config && state.config.scoring && state.config.scoring.scheduling && state.config.scoring.scheduling.mode;
      if (sched.auditPausedAutoInSession && (!curMode || curMode === 'dry_run')) {
        bannerHtml += '<div class="s2p-aq-audit-paused-hint" data-s2p-audit-paused-hint="1">' +
          '后台自动同步已暂停（dry_run），恢复自动调权请前往系统设置。' +
        '</div>';
      }

      var triggers = [
        { key: 'all', label: '全部' },
        { key: 'auto', label: '自动' },
        { key: 'manual', label: '手动' },
        { key: 'intervention', label: '应急处置' },
        { key: 'config_change', label: '策略变更' },
        { key: 'pin', label: 'Pin' },
        { key: 'rollback', label: '回滚' }
      ];
      var segHtml = '<div class="s2p-aq-seg" role="group" aria-label="按触发类型筛选">' +
        triggers.map(function (t) {
          var active = sched.auditTrigger === t.key;
          return '<button type="button" class="s2p-aq-seg-btn' + (active ? ' s2p-aq-active' : '') + '" data-s2p-audit-trigger="' + t.key + '" aria-pressed="' + (active ? 'true' : 'false') + '">' + t.label + '</button>';
        }).join('') +
      '</div>';

      var toolbarHtml = '<div class="s2p-aq-audit-toolbar">' +
        segHtml +
        '<div class="s2p-aq-audit-toolbar-right">' +
          '<button type="button" class="s2p-aq-audit-filter-chip" data-s2p-audit-toggle-real="1" aria-pressed="' + (sched.auditOnlyReal ? 'true' : 'false') + '">仅真实写入</button>' +
          '<button type="button" class="s2p-aq-audit-filter-chip" data-s2p-audit-toggle-issues="1" aria-pressed="' + (sched.auditOnlyIssues ? 'true' : 'false') + '">仅失败/熔断</button>' +
          '<button type="button" class="s2p-aq-btn" data-s2p-audit-refresh="1"' + (sched.auditLoading ? ' disabled' : '') + '>' +
            '<span class="' + (sched.auditLoading ? 's2p-aq-spin' : '') + '" aria-hidden="true">↻</span> 刷新' +
          '</button>' +
        '</div>' +
      '</div>';

      var hasFilters = sched.auditAccount || sched.auditTrigger !== 'all' || sched.auditOnlyReal || sched.auditOnlyIssues;
      toolbarHtml += '<div class="s2p-aq-audit-acc-bar"><input type="search" data-s2p-audit-account="1" placeholder="按账号 ID 或名称筛选..." value="' +
        escapeHtml(sched.auditQuery) + '"><button type="button" class="s2p-aq-itv-chip" data-s2p-audit-search="1">筛选</button>' +
        (sched.auditAccount ? '<button type="button" class="s2p-aq-itv-chip s2p-aq-itv-ellipsis" data-s2p-audit-clear-account="1">账号：' +
          escapeHtml(sched.auditAccount) + ' ×</button>' : '') +
        (hasFilters ? '<button type="button" class="s2p-aq-itv-link" data-s2p-audit-reset-filters="1">重置全部筛选</button>' : '') + '</div>';
      var bodyHtml = '';
      if (sched.auditLoading && !sched.auditData) {
        bodyHtml =
          '<div class="s2p-aq-audit-timeline" data-s2p-audit-skeleton="1">' +
            '<div class="s2p-aq-audit-skel-card"><span class="s2p-aq-skeleton s2p-aq-audit-skel-bar s2p-aq-audit-skel-w-md"></span><span class="s2p-aq-skeleton s2p-aq-audit-skel-bar s2p-aq-audit-skel-w-sm"></span><span class="s2p-aq-skeleton s2p-aq-audit-skel-bar s2p-aq-audit-skel-w-lg"></span></div>' +
            '<div class="s2p-aq-audit-skel-card"><span class="s2p-aq-skeleton s2p-aq-audit-skel-bar s2p-aq-audit-skel-w-md"></span><span class="s2p-aq-skeleton s2p-aq-audit-skel-bar s2p-aq-audit-skel-w-sm"></span><span class="s2p-aq-skeleton s2p-aq-audit-skel-bar s2p-aq-audit-skel-w-lg"></span></div>' +
            '<div class="s2p-aq-audit-skel-card"><span class="s2p-aq-skeleton s2p-aq-audit-skel-bar s2p-aq-audit-skel-w-md"></span><span class="s2p-aq-skeleton s2p-aq-audit-skel-bar s2p-aq-audit-skel-w-sm"></span><span class="s2p-aq-skeleton s2p-aq-audit-skel-bar s2p-aq-audit-skel-w-lg"></span></div>' +
          '</div>';
      } else if (sched.auditError) {
        var softErr = sched.auditError.code === 404;
        bodyHtml = '<div class="s2p-aq-audit-err-box' + (softErr ? ' s2p-aq-audit-err-box-soft' : '') + '" data-s2p-audit-error="1">' +
          '<span>' + escapeHtml(sched.auditError.message || '加载失败') + '</span>' +
          '<button type="button" class="s2p-aq-btn" data-s2p-audit-refresh="1">重试</button>' +
        '</div>';
      } else if (filteredEntries.length === 0) {
        if (hasFilters) {
          bodyHtml = '<div class="s2p-aq-empty-box" data-s2p-audit-empty="filtered">' +
            '<div class="s2p-aq-empty-title">当前筛选条件下无匹配批次</div>' +
            '<div class="s2p-aq-empty-desc">尝试放宽触发来源或关闭「仅真实写入 / 仅失败/熔断」开关查看完整审计历史。</div>' +
            '<button type="button" class="s2p-aq-btn" data-s2p-audit-reset-filters="1">重置筛选</button>' +
            (sched.auditData && sched.auditData.has_more ? '<button type="button" class="s2p-aq-btn" data-s2p-audit-load-more="1"' + (sched.auditLoadingMore ? ' disabled' : '') + '>加载更多</button>' : '') +
          '</div>';
        } else {
          bodyHtml = '<div class="s2p-aq-empty-box" data-s2p-audit-empty="initial">' +
            '<div class="s2p-aq-empty-title">暂无调度变更记录</div>' +
            '<div class="s2p-aq-empty-desc">执行手动优先级同步或开启后台自动调权后，每批变更与回滚记录将实时沉淀在此。</div>' +
            '<button type="button" class="s2p-aq-btn" data-s2p-sched-tab="overview">前往实时评分</button>' +
          '</div>';
        }
      } else {
        var cardsHtml = filteredEntries.map(function (entry) {
          var runId = String(entry.run_id || '');
          var shortId = formatAuditShortRunId(runId);
          var ts = formatAuditTimestamp(entry.executed_at);
          var trigger = String(entry.trigger || 'manual').toLowerCase();
          var stats = computeAuditEntryStats(entry);
          var isExpanded = !!sched.auditExpandedRuns[runId];
          var isFlashed = sched.auditHighlightedRunId === runId;
          var isCopied = sched.auditCopiedRunId === runId;
          var linkedBy = getAuditLinkedRollbackId(entry);
          var linkedOf = entry.rollback_of_run_id ? String(entry.rollback_of_run_id) : '';

          var toneCls = 's2p-aq-audit-tone-ok';
          if (entry.dry_run) toneCls = 's2p-aq-audit-tone-dry';
          else if (stats.failed > 0 || stats.circuitBreaks > 0) toneCls = 's2p-aq-audit-tone-err';
          else if (trigger === 'rollback') toneCls = 's2p-aq-audit-tone-rb';

          var triggerLabel = trigger === 'auto' ? '自动调度' : (trigger === 'rollback' ? '回滚操作' : '手动应用');
          var triggerCls = trigger === 'auto'
            ? 's2p-aq-audit-trigger-auto'
            : (trigger === 'rollback' ? 's2p-aq-audit-trigger-rollback' : 's2p-aq-audit-trigger-manual');

          if (trigger === 'intervention' || trigger === 'pin') {
            triggerLabel = trigger === 'pin' ? 'Pin 变更' : '应急处置';
            triggerCls = 's2p-aq-audit-trigger-' + trigger;
          }
          if (entry.forced_blackout_override) toneCls = 's2p-aq-audit-tone-err';
          if (trigger === 'config_change') triggerLabel = '策略变更';
          var hideRollback = trigger === 'config_change' || trigger === 'pin' || entry.status === 'noop' || (trigger === 'intervention' && (entry.dry_run || !stats.rollbackable));
          var linkHtml = '';
          if (linkedBy) {
            var rbBadgeLabel = entry.rollback_status === 'partial'
              ? ('部分回滚 · #' + formatAuditShortRunId(linkedBy))
              : ('✓ 已回滚 · #' + formatAuditShortRunId(linkedBy));
            linkHtml += '<button type="button" class="s2p-aq-audit-link-pill" data-s2p-audit-jump-run="' + escapeHtml(linkedBy) + '" title="点击定位对应回滚批次 ' + escapeHtml(linkedBy) + '">' + escapeHtml(rbBadgeLabel) + '</button>';
          }
          if (linkedOf) {
            linkHtml += '<button type="button" class="s2p-aq-audit-link-pill s2p-aq-audit-link-pill-of" data-s2p-audit-jump-run="' + escapeHtml(linkedOf) + '" title="点击定位源批次 ' + escapeHtml(linkedOf) + '">↩ 回滚自 #' + escapeHtml(formatAuditShortRunId(linkedOf)) + '</button>';
          }

          var summaryHtml = '<div class="s2p-aq-audit-summary">' +
            '<span class="s2p-aq-audit-stat">调权 ' + escapeHtml(stats.prioChanged) + '</span>' +
            (stats.circuitBreaks > 0 ? '<span class="s2p-aq-audit-stat s2p-aq-audit-stat-cb">' + (trigger === 'intervention' ? '摘流 ' : '熔断 ') + escapeHtml(stats.circuitBreaks) + '</span>' : '') +
            (stats.recoveries > 0 ? '<span class="s2p-aq-audit-stat s2p-aq-audit-stat-rec">恢复 ' + escapeHtml(stats.recoveries) + '</span>' : '') +
            (stats.failed > 0 ? '<span class="s2p-aq-audit-stat s2p-aq-audit-stat-fail">失败 ' + escapeHtml(stats.failed) + '</span>' : '') +
          '</div>';

          var isRollbackTrigger = trigger === 'rollback';
          var batchDisabled = false;
          var batchTitle = '预览并确认回滚本批次变更';
          if (isRollbackTrigger) {
            batchDisabled = true;
            batchTitle = '回滚批次不支持递归回滚';
          } else if (entry.dry_run || (stats.applied <= 0 && stats.rollbackable <= 0)) {
            batchDisabled = true;
            batchTitle = '预演或无真实成功变更，无需回滚';
          } else if (state.authPaused) {
            batchDisabled = true;
            batchTitle = '当前无管理员写权限';
          }
          var batchBtnLabel = linkedBy ? '复检回滚' : '批次预览回滚';
          var batchBtnCls = 's2p-aq-btn s2p-aq-audit-rb-btn' + (linkedBy ? ' s2p-aq-audit-rb-btn-secondary' : '');

          var reasonHtml = entry.reason
            ? '<div class="s2p-aq-audit-reason" title="' + escapeHtml(entry.reason) + '">原因：' + escapeHtml(entry.reason) + '</div>'
            : '';

          if (entry.manual_drain_reason) reasonHtml += '<div class="s2p-aq-audit-reason">' + escapeHtml(entry.manual_drain_reason) + '</div>';
          var rowsHtml = '';
          if (isExpanded) {
            var chList = Array.isArray(entry.changes) ? entry.changes : [];
            if (chList.length === 0) {
              rowsHtml = '<div class="s2p-aq-audit-rows"><div class="s2p-aq-audit-rows-empty">本批次无逐账号变更明细</div></div>';
            } else {
              rowsHtml = '<div class="s2p-aq-audit-rows">' +
                '<div class="s2p-aq-audit-rows-head">' +
                  '<span>账号</span>' +
                  '<span>优先级变化</span>' +
                  '<span>调度启停</span>' +
                  '<span>执行状态与错误</span>' +
                  '<span>操作</span>' +
                '</div>' +
                chList.map(function (ch) {
                  var accId = ch.account_id != null ? String(ch.account_id) : '';
                  var accName = ch.account_name || ('账号 #' + accId);
                  var rowRollbackable = isChangeRollbackable(ch);
                  var rowDisabled = isRollbackTrigger || entry.dry_run || !rowRollbackable || state.authPaused;
                  var rowTitle = isRollbackTrigger
                    ? '回滚批次不支持递归回滚'
                    : (state.authPaused
                      ? '当前无管理员写权限'
                      : (entry.dry_run || !rowRollbackable ? '该行非真实成功写入，无需回滚' : '预览并回滚此账号'));
                  var schedColCls = 's2p-aq-audit-col-sched' + (hasAuditSchedChange(ch) ? '' : ' s2p-aq-audit-sched-empty');
                  return '<div class="s2p-aq-audit-row" data-s2p-audit-row-acc="' + escapeHtml(accId) + '">' +
                    '<div class="s2p-aq-audit-col-acc">' +
                      '<button type="button" class="s2p-aq-acc-link s2p-aq-audit-acc-name" data-s2p-sched-open-detail="' + escapeHtml(accId) + '" title="' + escapeHtml(accName) + '">' + escapeHtml(accName) + '</button>' +
                      '<span class="s2p-aq-audit-acc-id">#' + escapeHtml(accId) + '</span>' +
                    '</div>' +
                    '<div class="s2p-aq-audit-col-prio">' + formatPriorityProjHtml(ch.old_priority, ch.new_priority, ch.priority_delta) + '</div>' +
                    '<div class="' + schedColCls + '">' + renderAuditSchedBadgeHtml(ch, trigger === 'intervention') + '</div>' +
                    '<div class="s2p-aq-audit-col-status">' + renderAuditRowStatusHtml(ch) + '</div>' +
                    '<div class="s2p-aq-audit-col-act">' +
                      (hideRollback ? '' : '<button type="button" class="s2p-aq-btn s2p-aq-audit-row-rb-btn" data-s2p-rb-preview-row="' + escapeHtml(runId) + '" data-s2p-rb-account-id="' + escapeHtml(accId) + '" data-s2p-rb-account-name="' + escapeHtml(accName) + '"' + (rowDisabled ? ' disabled' : '') + ' title="' + escapeHtml(rowTitle) + '">单号回滚</button>') +
                    '</div>' +
                  '</div>';
                }).join('') +
              '</div>';
            }
          }

          return '<div class="s2p-aq-audit-item ' + toneCls + '">' +
            '<span class="s2p-aq-audit-dot" aria-hidden="true"></span>' +
            '<article class="s2p-aq-audit-card' + (isExpanded ? ' s2p-aq-audit-card-expanded' : '') + (isFlashed ? ' s2p-aq-audit-card-flash' : '') + '" data-s2p-audit-card="' + escapeHtml(runId) + '">' +
              '<div class="s2p-aq-audit-head">' +
                '<div class="s2p-aq-audit-head-main">' +
                  '<button type="button" class="s2p-aq-audit-toggle-area" data-s2p-audit-toggle-card="' + escapeHtml(runId) + '" aria-expanded="' + (isExpanded ? 'true' : 'false') + '">' +
                    '<span class="s2p-aq-audit-caret" aria-hidden="true">▸</span>' +
                    '<span class="s2p-aq-audit-time" title="' + escapeHtml(ts.fullTitle) + '">' + escapeHtml(ts.shortText) + '</span>' +
                  '</button>' +
                  '<button type="button" class="s2p-aq-audit-runid' + (isCopied ? ' s2p-aq-audit-runid-copied' : '') + '" data-s2p-audit-copy-run="' + escapeHtml(runId) + '" title="' + escapeHtml(runId) + '">' + escapeHtml(isCopied ? '已复制' : ('#' + shortId)) + '</button>' +
                  '<span class="s2p-aq-audit-trigger ' + triggerCls + '">' + triggerLabel + '</span>' + itvAuditTags(entry) +
                  (entry.dry_run ? '<span class="s2p-aq-audit-pill-dry">仅预演</span>' : '') +
                  linkHtml +
                '</div>' +
                '<div class="s2p-aq-audit-head-right">' +
                  summaryHtml +
                  (hideRollback ? '' : '<button type="button" class="' + batchBtnCls + '" data-s2p-rb-preview-batch="' + escapeHtml(runId) + '"' + (batchDisabled ? ' disabled' : '') + ' title="' + escapeHtml(batchTitle) + '">' + batchBtnLabel + '</button>') +
                '</div>' +
              '</div>' +
              reasonHtml +
              rowsHtml +
            '</article>' +
          '</div>';
        }).join('');

        var totalAvail = (sched.auditData && typeof sched.auditData.total_available === 'number') ? sched.auditData.total_available : rawEntries.length;
        var hasMore = !!(sched.auditData && sched.auditData.has_more);
        var pagerHtml = '<div class="s2p-aq-audit-pager">' +
          '<span>已显示 ' + escapeHtml(filteredEntries.length) + ' / ' + escapeHtml(totalAvail) + ' 条批次</span>' +
          (hasMore
            ? '<button type="button" class="s2p-aq-btn" data-s2p-audit-load-more="1"' + (sched.auditLoadingMore ? ' disabled' : '') + '>' + (sched.auditLoadingMore ? '加载中...' : '加载更多') + '</button>'
            : '') +
        '</div>';

        bodyHtml =
          '<div class="s2p-aq-audit-timeline' + (sched.auditLoading ? ' s2p-aq-audit-refreshing' : '') + '">' +
            cardsHtml +
          '</div>' +
          pagerHtml;
      }

      return '<div class="s2p-aq-audit-panel" id="s2p-aq-panel-audit" role="tabpanel">' +
        bannerHtml +
        toolbarHtml +
        bodyHtml +
      '</div>';
    }

    function openRollbackModal(runId, accountIds, label, triggerEl) {
      if (!state.mounted || !runId) return;
      var normalizedIds = [];
      if (Array.isArray(accountIds)) {
        for (var i = 0; i < accountIds.length; i++) {
          var n = parseInt(accountIds[i], 10);
          if (n > 0) normalizedIds.push(n);
        }
      }
      sched.rbLastFocusEl = triggerEl || document.activeElement || null;
      sched.rbOpen = true;
      sched.rbStage = 'preview_loading';
      sched.rbTarget = {
        runId: String(runId),
        accountIds: normalizedIds,
        label: label || (normalizedIds.length === 1 ? ('单号 #' + normalizedIds[0]) : ('整批 · #' + formatAuditShortRunId(runId))),
        isSingle: normalizedIds.length === 1
      };
      sched.rbPreviewData = null;
      sched.rbPreviewError = null;
      sched.rbPauseAuto = true;
      sched.rbPinAffected = false;
      sched.rbReason = '';
      sched.rbExecResult = null;
      renderRollbackModal(true);
      fetchRollbackPreview();
    }

    function closeRollbackModal(force) {
      if (!force && sched.rbStage === 'submitting') return;
      sched.rbReqSeq += 1;
      if (sched.rbAbortController) {
        try { sched.rbAbortController.abort(); } catch (_) {}
        sched.rbAbortController = null;
      }
      if (sched.rbModalEl) {
        sched.rbModalEl.remove();
        sched.rbModalEl = null;
      }
      var restoreEl = !force ? sched.rbLastFocusEl : null;
      sched.rbOpen = false;
      sched.rbStage = 'idle';
      sched.rbTarget = null;
      sched.rbPreviewData = null;
      sched.rbPreviewError = null;
      sched.rbPauseAuto = true;
      sched.rbPinAffected = false;
      sched.rbReason = '';
      sched.rbExecResult = null;
      sched.rbLastFocusEl = null;
      if (restoreEl && restoreEl.isConnected && typeof restoreEl.focus === 'function') {
        try { restoreEl.focus(); } catch (_) {}
      }
    }

    function fetchRollbackPreview() {
      if (!state.mounted || !sched.rbOpen || !sched.rbTarget) return;
      var seq = ++sched.rbReqSeq;
      if (sched.rbAbortController) {
        try { sched.rbAbortController.abort(); } catch (_) {}
      }
      var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
      sched.rbAbortController = controller;
      sched.rbStage = 'preview_loading';
      sched.rbPreviewError = null;
      renderRollbackModal(false);

      apiFetch('/scheduling/rollback', {
        method: 'POST',
        signal: controller ? controller.signal : undefined,
        ignore404: true,
        body: {
          run_id: sched.rbTarget.runId,
          account_ids: sched.rbTarget.accountIds,
          dry_run: true
        }
      }).then(function (data) {
        if (!state.mounted || !sched.rbOpen || seq !== sched.rbReqSeq) return;
        sched.rbPreviewData = data;
        sched.rbStage = 'preview_ready';
        renderRollbackModal(false);
      }).catch(function (err) {
        if (seq !== sched.rbReqSeq || !state.mounted || !sched.rbOpen) return;
        if (err && err.name === 'AbortError') return;
        var msg = (err && err.message) ? err.message : '回滚预演请求失败';
        if (err && err.code === 404) {
          msg = '未找到目标批次或后端暂未启用回滚接口 (404)';
        }
        sched.rbPreviewError = { code: (err && err.code) || 500, message: msg };
        sched.rbStage = 'preview_error';
        renderRollbackModal(false);
      });
    }

    function applyPostRollbackClientSync(res) {
      syncConfigVersion(res && res.config_version);
      if (state.drawerAccountId) {
        fetchDrawerDetail(state.drawerAccountId, true);
        loadDrawerAudit();
      }
      var sum = (res && res.summary) || {};
      var appliedCnt = Number(sum.applied) || 0;
      sched.overviewData = null;
      if (res && res.paused_auto_mode) {
        sched.auditPausedAutoInSession = true;
        if (state.config && state.config.scoring && state.config.scoring.scheduling) {
          state.config.scoring.scheduling.mode = res.scheduling_mode_after || 'dry_run';
        }
      }
      if (res && Array.isArray(res.pinned_account_ids) && state.config && state.config.scoring && state.config.scoring.scheduling) {
        state.config.scoring.scheduling.pinned_account_ids = res.pinned_account_ids.slice();
      }
      if (appliedCnt > 0 || (res && (res.paused_auto_mode || (Array.isArray(res.newly_pinned_account_ids) && res.newly_pinned_account_ids.length > 0)))) {
        state.metricsCache.clear();
        triggerBatchFetch(true);
        apiFetch('/config', { ignore404: true }).then(function (cfgData) {
          if (!state.mounted || !cfgData || state.config.config_version > (cfgData.config_version || 0)) return;
          state.config = mergeConfig(cfgData);
          renderToolbar();
        }).catch(function () {});
      }
    }

    function submitRollbackExecution() {
      if (!state.mounted || !sched.rbOpen || !sched.rbTarget || sched.rbStage === 'submitting') return;
      var seq = ++sched.rbReqSeq;
      if (sched.rbAbortController) {
        try { sched.rbAbortController.abort(); } catch (_) {}
      }
      var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
      sched.rbAbortController = controller;
      sched.rbStage = 'submitting';
      renderRollbackModal(false);

      apiFetch('/scheduling/rollback', {
        method: 'POST',
        signal: controller ? controller.signal : undefined,
        ignore404: true,
        body: {
          run_id: sched.rbTarget.runId,
          account_ids: sched.rbTarget.accountIds,
          dry_run: false,
          pause_auto_mode: !!sched.rbPauseAuto,
          pin_rolled_back: !!sched.rbPinAffected,
          reason: String(sched.rbReason || '').trim()
        }
      }).then(function (res) {
        if (!state.mounted || !sched.rbOpen || seq !== sched.rbReqSeq) return;
        var sum = (res && res.summary) || {};
        var failedCnt = Number(sum.failed) || 0;
        var appliedCnt = Number(sum.applied) || 0;

        applyPostRollbackClientSync(res);
        loadDiagnosticsSilent(true);

        if (failedCnt > 0 || (res && res.aborted)) {
          // Stay inside modal to show per-account failure details!
          sched.rbExecResult = res;
          sched.rbStage = 'done_partial';
          renderRollbackModal(false);
          if (sched.open && sched.tab === 'audit') {
            loadAuditList(true, false);
          }
          return;
        }

        // All succeeded: close modal cleanly, show green banner, refresh audit timeline!
        var newRunShort = res && res.run_id ? ('#' + formatAuditShortRunId(res.run_id)) : '';
        var detailParts = [];
        if (res && res.paused_auto_mode) {
          detailParts.push('后台自动同步已自动暂停（dry_run）');
        } else if (res && res.scheduling_mode_after === 'dry_run') {
          detailParts.push('当前后台同步处于只读预演模式（dry_run）');
        }
        if (res && Array.isArray(res.newly_pinned_account_ids) && res.newly_pinned_account_ids.length > 0) {
          detailParts.push('已新增 Pin 保护 ' + res.newly_pinned_account_ids.length + ' 个账号');
        }
        sched.auditBanner = {
          type: 'ok',
          message: '已回滚 ' + appliedCnt + ' 个账号' + (newRunShort ? ('（新批次 ' + newRunShort + '）') : ''),
          detail: detailParts.join(' · '),
          pausedAuto: !!(res && res.paused_auto_mode),
          runId: (res && res.run_id) || '',
          persistenceWarnings: (res && Array.isArray(res.persistence_warnings)) ? res.persistence_warnings.slice() : [],
          guardrailWarnings: (res && Array.isArray(res.guardrail_warnings)) ? res.guardrail_warnings.slice() : []
        };
        sched.auditDefaultExpandedDone = false;
        closeRollbackModal(true);
        if (sched.open && sched.tab === 'audit') {
          loadAuditList(true, false);
        }
      }).catch(function (err) {
        if (seq !== sched.rbReqSeq || !state.mounted || !sched.rbOpen) return;
        if (err && err.name === 'AbortError') return;

        // If backend returned structured rollback response on 502 abort, sync local config/cache & show per-account failure details
        if (err && err.data && Array.isArray(err.data.changes)) {
          applyPostRollbackClientSync(err.data);
          sched.rbExecResult = err.data;
          sched.rbExecResult._errorMessage = err.message || '回滚执行中止';
          sched.rbStage = 'done_partial';
          renderRollbackModal(false);
          if (sched.open && sched.tab === 'audit') {
            loadAuditList(true, false);
          }
          return;
        }

        var errMsg = (err && err.message) ? err.message : '回滚执行失败';
        if (err && err.code === 409) {
          errMsg = '幂等拦截（409）：目标批次或所选账号已被回滚，无需重复执行。' + (err.message ? (' ' + err.message) : '');
        } else if (err && err.code === 412) {
          errMsg = '缺少管理员写凭据（412）：请确认管理员登录态或已配置 Admin API Key。';
        }
        sched.rbExecResult = {
          aborted: true,
          abort_reason: (err && err.reason) || 'ROLLBACK_FAILED',
          _errorMessage: errMsg,
          summary: { applied: 0, failed: (sched.rbTarget && sched.rbTarget.accountIds.length) || 1 },
          changes: []
        };
        sched.rbStage = 'done_partial';
        renderRollbackModal(false);
      });
    }

    function renderRollbackModal(focusOnMount) {
      if (!sched.rbOpen) return;
      var portal = ensurePortal();
      if (!sched.rbModalEl || !sched.rbModalEl.isConnected) {
        sched.rbModalEl = document.createElement('div');
        sched.rbModalEl.className = 's2p-aq-modal-backdrop s2p-aq-rb-modal-backdrop';
        sched.rbModalEl.setAttribute('data-s2p-plugin', PLUGIN_ID);
        sched.rbModalEl.setAttribute('data-s2p-rb-backdrop', '1');
        sched.rbModalEl.addEventListener('click', onRollbackModalClick);
        sched.rbModalEl.addEventListener('change', onRollbackModalChange);
        sched.rbModalEl.addEventListener('input', onRollbackModalInput);
        portal.appendChild(sched.rbModalEl);
      }

      var tgt = sched.rbTarget || { runId: '', accountIds: [], label: '' };
      var isSubmitting = sched.rbStage === 'submitting';
      var titleText = sched.rbStage === 'done_partial' ? '回滚执行结果（含异常明细）' : '回滚预览与安全确认';
      var bodyHtml = '';
      var footHtml = '';

      if (sched.rbStage === 'preview_loading') {
        bodyHtml =
          '<div class="s2p-aq-rb-skel-stack" data-s2p-rb-skeleton="1">' +
            '<div class="s2p-aq-skeleton s2p-aq-rb-skel-summary"></div>' +
            '<div class="s2p-aq-skeleton s2p-aq-rb-skel-row"></div>' +
            '<div class="s2p-aq-skeleton s2p-aq-rb-skel-row"></div>' +
            '<div class="s2p-aq-skeleton s2p-aq-rb-skel-row"></div>' +
          '</div>';
        footHtml =
          '<button type="button" class="s2p-aq-btn" data-s2p-rb-close="1">取消</button>' +
          '<button type="button" class="s2p-aq-btn s2p-aq-btn-danger-solid" disabled>正在计算逆向预演...</button>';
      } else if (sched.rbStage === 'preview_error') {
        var peMsg = (sched.rbPreviewError && sched.rbPreviewError.message) || '预演加载失败';
        bodyHtml =
          '<div class="s2p-aq-rb-partial-banner" data-s2p-rb-preview-error="1">' +
            '<strong>无法生成回滚预演</strong>' +
            '<span>' + escapeHtml(peMsg) + '</span>' +
          '</div>';
        footHtml =
          '<button type="button" class="s2p-aq-btn" data-s2p-rb-close="1">关闭</button>' +
          '<button type="button" class="s2p-aq-btn" data-s2p-rb-retry-preview="1">重试预演</button>';
      } else if (sched.rbStage === 'preview_ready' || sched.rbStage === 'submitting') {
        var pv = sched.rbPreviewData || {};
        var pvChanges = Array.isArray(pv.changes) ? pv.changes : [];
        var eligibleCnt = 0;
        var prioDiffCnt = 0;
        var schedDiffCnt = 0;
        var skipCnt = 0;
        for (var i = 0; i < pvChanges.length; i++) {
          var c = pvChanges[i] || {};
          if (c.status === 'skipped') {
            skipCnt++;
            continue;
          }
          eligibleCnt++;
          if (c.old_priority !== c.new_priority) prioDiffCnt++;
          var sc = !!c.schedulable_changed || (c.old_schedulable != null && c.new_schedulable != null && c.old_schedulable !== c.new_schedulable);
          if (sc) schedDiffCnt++;
        }

        var summaryHtml = '<div class="s2p-aq-rb-summary">' +
          '<span class="s2p-aq-rb-scope-pill">' + escapeHtml(tgt.label) + '</span>' +
          '<div class="s2p-aq-rb-summary-metrics">' +
            '<span>预计恢复 <strong>' + escapeHtml(eligibleCnt) + '</strong> 个账号</span>' +
            '<span class="s2p-aq-rb-summary-sep" aria-hidden="true">·</span>' +
            '<span>调权 ' + escapeHtml(prioDiffCnt) + '</span>' +
            '<span class="s2p-aq-rb-summary-sep" aria-hidden="true">·</span>' +
            '<span>恢复启停 ' + escapeHtml(schedDiffCnt) + '</span>' +
            '<span class="s2p-aq-rb-summary-sep" aria-hidden="true">·</span>' +
            '<span>跳过 ' + escapeHtml(skipCnt) + '</span>' +
          '</div>' +
        '</div>';

        var tableHtml = '<div class="s2p-aq-rb-diff-wrap">' +
          '<table class="s2p-aq-rb-diff-table">' +
            '<thead><tr>' +
              '<th>账号</th>' +
              '<th>优先级（现→恢复）</th>' +
              '<th>调度启停</th>' +
              '<th>预检状态</th>' +
            '</tr></thead>' +
            '<tbody>' +
              pvChanges.map(function (ch) {
                var isSkipped = ch.status === 'skipped';
                var accId = ch.account_id != null ? String(ch.account_id) : '';
                var accName = ch.account_name || ('账号 #' + accId);
                var precheckHtml;
                if (isSkipped) {
                  var skipTxt = ch.reason === 'already_rolled_back' ? '已回滚（跳过）' : '已一致（跳过）';
                  precheckHtml = '<span class="s2p-aq-audit-st-muted">' + escapeHtml(skipTxt) + '</span>';
                } else {
                  precheckHtml = '<span class="s2p-aq-audit-st-ok">待恢复</span>';
                }
                var tdSchedCls = 's2p-aq-rb-td-sched' + (hasAuditSchedChange(ch) ? '' : ' s2p-aq-audit-sched-empty');
                return '<tr class="' + (isSkipped ? 's2p-aq-rb-row-dimmed' : '') + '">' +
                  '<td class="s2p-aq-rb-td-acc"><div class="s2p-aq-rb-acc-cell"><span class="s2p-aq-rb-acc-title" title="' + escapeHtml(accName) + '">' + escapeHtml(accName) + '</span><span class="s2p-aq-audit-acc-id">#' + escapeHtml(accId) + '</span></div></td>' +
                  '<td class="s2p-aq-rb-td-prio">' + formatPriorityProjHtml(ch.old_priority, ch.new_priority, ch.priority_delta) + '</td>' +
                  '<td class="' + tdSchedCls + '">' + renderAuditSchedBadgeHtml(ch) + '</td>' +
                  '<td class="s2p-aq-rb-td-status">' + precheckHtml + '</td>' +
                '</tr>';
              }).join('') +
            '</tbody>' +
          '</table>' +
        '</div>';

        var emptyDiffHtml = eligibleCnt === 0
          ? '<div class="s2p-aq-rb-empty-diff" data-s2p-rb-empty-diff="1">当前线上状态与回滚目标一致（或均已回滚），无需写入 Sub2API。</div>'
          : '';

        var guardrailHtml = '<div class="s2p-aq-rb-guardrail" data-s2p-rb-guardrail="1">' +
          '<label class="s2p-aq-rb-check-row">' +
            '<input type="checkbox" data-s2p-rb-pause-auto="1"' + (sched.rbPauseAuto ? ' checked' : '') + (isSubmitting ? ' disabled' : '') + ' />' +
            '<span class="s2p-aq-rb-check-copy">' +
              '<span class="s2p-aq-rb-check-title">回滚后自动暂停后台同步（切至只读预演 dry_run）</span>' +
              '<span class="s2p-aq-rb-check-desc">防止后台定时调度在约 60 秒后重新计算并二次覆写刚恢复的配置。</span>' +
              (!sched.rbPauseAuto ? '<span class="s2p-aq-rb-guard-warn" data-s2p-rb-uncheck-warn="1">⚠ 取消后，若后台仍处于自动模式，下一调度周期可能会覆写本次回滚结果。</span>' : '') +
            '</span>' +
          '</label>' +
          '<label class="s2p-aq-rb-check-row">' +
            '<input type="checkbox" data-s2p-rb-pin="1"' + (sched.rbPinAffected ? ' checked' : '') + (isSubmitting ? ' disabled' : '') + ' />' +
            '<span class="s2p-aq-rb-check-copy">' +
              '<span class="s2p-aq-rb-check-title-sub">将本次受影响的 ' + escapeHtml(eligibleCnt) + ' 个账号加入 Pin 保护</span>' +
              '<span class="s2p-aq-rb-check-desc-muted">锁定所选账号不参与后续自动调权，可随时在「实时评分」取消 Pin。</span>' +
            '</span>' +
          '</label>' +
        '</div>';

        var reasonHtml = '<div class="s2p-aq-rb-reason-wrap">' +
          '<label class="s2p-aq-rb-reason-label" for="s2p-aq-rb-reason-input">可选回滚备注</label>' +
          '<input id="s2p-aq-rb-reason-input" type="text" class="s2p-aq-input s2p-aq-rb-reason-input" data-s2p-rb-reason="1" maxlength="200" placeholder="可选：填写回滚原因（如：误熔断恢复）" value="' + escapeHtml(sched.rbReason || '') + '"' + (isSubmitting ? ' disabled' : '') + ' />' +
        '</div>';

        bodyHtml = summaryHtml + tableHtml + emptyDiffHtml + guardrailHtml + reasonHtml;

        var ctaHtml = isSubmitting
          ? '<button type="button" class="s2p-aq-btn s2p-aq-btn-danger-solid" disabled aria-busy="true"><span class="s2p-aq-spin" aria-hidden="true">↻</span> 回滚执行中...</button>'
          : '<button type="button" class="s2p-aq-btn s2p-aq-btn-danger-solid" data-s2p-rb-confirm="1"' + (eligibleCnt === 0 ? ' disabled' : '') + '>确认执行回滚</button>';

        footHtml =
          '<button type="button" class="s2p-aq-btn" data-s2p-rb-close="1"' + (isSubmitting ? ' disabled' : '') + '>取消</button>' +
          ctaHtml;
      } else if (sched.rbStage === 'done_partial') {
        var res = sched.rbExecResult || {};
        var rSum = res.summary || {};
        var okCnt = Number(rSum.applied) || 0;
        var failCnt = Number(rSum.failed) || 0;
        var resChanges = Array.isArray(res.changes) ? res.changes : [];
        var failedRows = resChanges.filter(function (c) { return c && (c.status === 'failed' || c.status === 'partial_failed'); });
        var succeededRows = resChanges.filter(function (c) { return c && c.status === 'applied'; });

        var headline = okCnt > 0
          ? ('部分回滚完成：成功 ' + okCnt + ' 个 · 失败 ' + failCnt + ' 个')
          : (res._errorMessage || ('回滚执行失败（失败 ' + failCnt + ' 个）'));
        var pauseNote = res.paused_auto_mode
          ? '后台自动同步已自动暂停（dry_run），已成功恢复的账号不会被二次覆写。'
          : (res.abort_reason ? ('中止原因：' + res.abort_reason) : '');

        bodyHtml =
          '<div class="s2p-aq-rb-partial-banner' + (okCnt > 0 ? ' s2p-aq-rb-partial-banner-warn' : '') + '" data-s2p-rb-partial-result="1">' +
            '<strong>' + escapeHtml(headline) + '</strong>' +
            (pauseNote ? '<span>' + escapeHtml(pauseNote) + '</span>' : '') +
            (res._errorMessage && okCnt > 0 ? '<span>' + escapeHtml(res._errorMessage) + '</span>' : '') +
          '</div>' +
          renderResponseWarningsHtml(res.persistence_warnings, res.guardrail_warnings);

        if (failedRows.length > 0 || succeededRows.length > 0) {
          var detailRows = failedRows.concat(succeededRows);
          bodyHtml += '<div class="s2p-aq-rb-diff-wrap">' +
            '<table class="s2p-aq-rb-diff-table s2p-aq-rb-fail-table">' +
              '<thead><tr>' +
                '<th>账号</th>' +
                '<th>结果</th>' +
                '<th>状态码 / 原因</th>' +
              '</tr></thead>' +
              '<tbody>' +
                detailRows.map(function (ch) {
                  var accId = ch.account_id != null ? String(ch.account_id) : '';
                  var accName = ch.account_name || ('账号 #' + accId);
                  var isPartial = ch.status === 'partial_failed';
                  var isFail = ch.status === 'failed';
                  var stBadge = isPartial
                    ? '<span class="s2p-aq-diag-st-partial">部分生效</span>'
                    : (isFail ? '<span class="s2p-aq-audit-st-err-badge">失败</span>' : '<span class="s2p-aq-audit-sched-on">已恢复</span>');
                  return '<tr>' +
                    '<td class="s2p-aq-rb-td-acc"><div class="s2p-aq-rb-acc-cell"><span class="s2p-aq-rb-acc-title">' + escapeHtml(accName) + '</span><span class="s2p-aq-audit-acc-id">#' + escapeHtml(accId) + '</span></div></td>' +
                    '<td class="s2p-aq-rb-td-status">' + stBadge + '</td>' +
                    '<td class="s2p-aq-rb-td-reason">' + escapeHtml((ch.http_status ? ('HTTP ' + ch.http_status + ' · ') : '') + (ch.reason || (isPartial ? '部分生效' : (isFail ? '执行失败' : '200 成功')))) + '</td>' +
                  '</tr>';
                }).join('') +
              '</tbody>' +
            '</table>' +
          '</div>';
        }

        footHtml = '<button type="button" class="s2p-aq-btn s2p-aq-btn-primary" data-s2p-rb-close-refresh="1">关闭并刷新审计</button>';
      }

      sched.rbModalEl.innerHTML =
        '<div class="s2p-aq-rb-modal" role="dialog" aria-modal="true" aria-label="' + escapeHtml(titleText) + '">' +
          '<div class="s2p-aq-rb-modal-head">' +
            '<div class="s2p-aq-rb-modal-title-wrap">' +
              '<span class="s2p-aq-rb-modal-title">' + escapeHtml(titleText) + '</span>' +
              '<span class="s2p-aq-rb-modal-subtitle">目标批次：' + escapeHtml(tgt.runId) + '</span>' +
            '</div>' +
            '<button type="button" class="s2p-aq-close-btn" data-s2p-rb-close="1" aria-label="关闭"' + (isSubmitting ? ' disabled' : '') + '>×</button>' +
          '</div>' +
          '<div class="s2p-aq-rb-modal-body">' + bodyHtml + '</div>' +
          '<div class="s2p-aq-rb-modal-foot">' + footHtml + '</div>' +
        '</div>';

      if (focusOnMount) {
        try {
          var closeBtn = sched.rbModalEl.querySelector('[data-s2p-rb-close="1"]');
          if (closeBtn && typeof closeBtn.focus === 'function') closeBtn.focus();
        } catch (_) {}
      }
    }

    function onRollbackModalClick(e) {
      var target = e.target;
      if (!target || typeof target.closest !== 'function') return;
      if (sched.rbStage === 'submitting') return;
      if (target === sched.rbModalEl || target.closest('[data-s2p-rb-close]')) {
        closeRollbackModal(false);
        return;
      }
      if (target.closest('[data-s2p-rb-close-refresh]')) {
        closeRollbackModal(false);
        if (sched.open && sched.tab === 'audit') {
          loadAuditList(true, false);
        }
        return;
      }
      if (target.closest('[data-s2p-rb-retry-preview]')) {
        fetchRollbackPreview();
        return;
      }
      if (target.closest('[data-s2p-rb-confirm]')) {
        submitRollbackExecution();
      }
    }

    function onRollbackModalChange(e) {
      var target = e.target;
      if (!target || typeof target.getAttribute !== 'function' || sched.rbStage === 'submitting') return;
      if (target.getAttribute('data-s2p-rb-pause-auto') === '1') {
        sched.rbPauseAuto = !!target.checked;
        renderRollbackModal(false);
        return;
      }
      if (target.getAttribute('data-s2p-rb-pin') === '1') {
        sched.rbPinAffected = !!target.checked;
        renderRollbackModal(false);
      }
    }

    function onRollbackModalInput(e) {
      var target = e.target;
      if (!target || typeof target.getAttribute !== 'function' || sched.rbStage === 'submitting') return;
      if (target.getAttribute('data-s2p-rb-reason') === '1') {
        sched.rbReason = String(target.value || '').slice(0, 200);
      }
    }

    function computeFilteredEvalStats(accounts, isPeriod, opsEnabled) {
      var list = Array.isArray(accounts) ? accounts : [];
      var opsOn = opsEnabled !== false;
      var totalAccounts = list.length;
      var activeAccounts = 0;
      var totalReqs = 0;
      var totalSuccess = 0;
      var totalErrors = 0;
      var totalExempt = 0;
      var cacheRead = 0;
      var cacheInput = 0;
      var scoreSum = 0;
      var scoreCnt = 0;
      var tierCounts = {
        strong_topup: 0,
        maintain: 0,
        reduce_observe: 0,
        stop_topup: 0,
        insufficient_data: 0,
        excluded_disabled: 0
      };

      for (var i = 0; i < list.length; i++) {
        var a = list[i];
        var tot = a.totals || {};
        var reqs = Number(tot.total_requests) || 0;
        var succ = Number(tot.success_count) || 0;
        var errs = Number(tot.error_count) || 0;
        var ex = Number(tot.exempt_error_count) || 0;
        if (reqs > 0) activeAccounts++;
        totalReqs += reqs;
        totalSuccess += succ;
        totalErrors += errs;
        totalExempt += ex;
        cacheRead += Number(tot.cache_read_tokens) || 0;
        cacheInput += Number(tot.cache_total_input_tokens) || 0;
        var rawScore = isPeriod ? a.period_score : a.daily_score;
        if (rawScore != null && isFinite(Number(rawScore))) {
          scoreSum += Number(rawScore);
          scoreCnt++;
        }
        var tier = (a.recharge_recommendation && a.recharge_recommendation.tier) || 'insufficient_data';
        tierCounts[tier] = (tierCounts[tier] || 0) + 1;
      }

      return {
        total_accounts: totalAccounts,
        active_accounts_with_usage: activeAccounts,
        total_requests: totalReqs,
        total_success: totalSuccess,
        total_errors: totalErrors,
        total_exempt_errors: totalExempt,
        overall_success_rate_pct: totalReqs > 0 ? (totalSuccess * 100 / totalReqs) : null,
        overall_error_rate_pct: (opsOn && totalReqs > 0) ? (totalErrors * 100 / totalReqs) : null,
        overall_cache_hit_rate_pct: cacheInput > 0 ? (cacheRead * 100 / cacheInput) : null,
        total_cache_read_tokens: cacheRead,
        total_cache_input_tokens: cacheInput,
        avg_score: scoreCnt > 0 ? (scoreSum / scoreCnt) : null,
        tier_counts: tierCounts
      };
    }

    function isOverviewAccountMissingSignal(a) {
      if (!a) return false;
      if (a.hysteresis_status === 'insufficient_data') return true;
      if (a.score_breakdown && a.score_breakdown.has_active_evidence === false) return true;
      return !!a.missing_active_signal;
    }

    function computeFilteredOverviewSummary(accounts, ovCfg) {
      var list = Array.isArray(accounts) ? accounts : [];
      var dims = normalizeDimensionsObj(ovCfg && ovCfg.dimensions);
      var latencyEnabled = dims.latency;
      var halfLifeHours = (ovCfg && ovCfg.latency && Number(ovCfg.latency.half_life_hours)) || 6.0;
      var staleCutoffSec = halfLifeHours * 3600;
      var sum = {
        total_accounts: list.length,
        scored_accounts: 0,
        avg_dynamic_score: 0,
        pending_changes_count: 0,
        promote_count: 0,
        demote_count: 0,
        pinned_count: 0,
        probe_recommended_count: 0,
        starvation_probe_count: 0,
        stale_latency_count: 0,
        missing_active_signal_count: 0
      };
      var scoreSum = 0;
      for (var i = 0; i < list.length; i++) {
        var a = list[i];
        var isMissingHold = isOverviewAccountMissingSignal(a);
        if (isMissingHold) {
          sum.missing_active_signal_count++;
        }
        if (a.dynamic_score != null && isFinite(Number(a.dynamic_score))) {
          sum.scored_accounts++;
          scoreSum += Number(a.dynamic_score);
        }
        if (a.pinned) sum.pinned_count++;
        if (a.probe_recommended) sum.probe_recommended_count++;
        if (a.hysteresis_status === 'starvation_probe') sum.starvation_probe_count++;
        if (latencyEnabled && (a.latency_source === 'none' || (a.latency_ms_age_sec != null && staleCutoffSec > 0 && Number(a.latency_ms_age_sec) > staleCutoffSec))) {
          sum.stale_latency_count++;
        }
        if (!a.pinned && a.hysteresis_status !== 'insufficient_data' && a.projected_priority != null && a.current_priority != null && a.projected_priority !== a.current_priority) {
          sum.pending_changes_count++;
          var delta = a.priority_delta != null ? a.priority_delta : (a.projected_priority - a.current_priority);
          if (delta < 0) sum.promote_count++;
          else if (delta > 0) sum.demote_count++;
        }
      }
      if (sum.scored_accounts > 0) {
        sum.avg_dynamic_score = scoreSum / sum.scored_accounts;
      }
      return sum;
    }

    /* -------------------- R4 FinOps Period Reconciliation Engine & Renderers (Item 52) -------------------- */

    var FIN_ACC_TABLE_COLSPAN = 7;
    var FIN_LOW_MARGIN_DEFAULT_PCT = 15.0;

    var FIN_GUARDRAIL_META = {
      deep_inversion_stop: { key: 'deep_inversion_stop', label: '深度倒挂停充', cls: 's2p-aq-fin-guard-deep', tagCls: '', isLoss: true, isRisk: true },
      negative_margin_reduce: { key: 'negative_margin_reduce', label: '负毛利拦截', cls: 's2p-aq-fin-guard-neg', tagCls: '', isLoss: true, isRisk: true },
      thin_margin_cap_maintain: { key: 'thin_margin_cap_maintain', label: '低毛利警示', cls: 's2p-aq-fin-guard-warn', tagCls: ' s2p-aq-fin-attr-tag-warn', isLoss: false, isRisk: true },
      high_roi_priority: { key: 'high_roi_priority', label: '高 ROI 优先', cls: 's2p-aq-fin-guard-roi', tagCls: ' s2p-aq-fin-attr-tag-roi', isLoss: false, isRisk: false },
      // Legacy UIUX enum fallback aliases
      deep_loss_stop: { key: 'deep_inversion_stop', label: '深度倒挂停充', cls: 's2p-aq-fin-guard-deep', tagCls: '', isLoss: true, isRisk: true },
      negative_margin_block: { key: 'negative_margin_reduce', label: '负毛利拦截', cls: 's2p-aq-fin-guard-neg', tagCls: '', isLoss: true, isRisk: true },
      low_margin_warn: { key: 'thin_margin_cap_maintain', label: '低毛利警示', cls: 's2p-aq-fin-guard-warn', tagCls: ' s2p-aq-fin-attr-tag-warn', isLoss: false, isRisk: true }
    };

    var FIN_EXPORT_ITEMS = [
      { key: 'accounts_csv', title: '账号明细 CSV', sub: '评分、实际/成本、净毛利与财务护栏', fmt: 'CSV', isCsv: true, view: 'accounts' },
      { key: 'groups_csv', title: '分组盈亏 CSV', sub: '分组倍率、请求、净毛利与毛利占比', fmt: 'CSV', isCsv: true, view: 'groups' },
      { key: 'models_csv', title: '模型盈亏 CSV', sub: '模型请求、净毛利与每千请求毛利', fmt: 'CSV', isCsv: true, view: 'models' },
      { key: 'daily_csv', title: '逐日趋势 CSV', sub: '按自然天汇总实收、成本与毛利率', fmt: 'CSV', isCsv: true, view: 'daily_trend', periodOnly: true },
      { key: 'full_json', title: '完整对账 JSON', sub: '全量周期对账快照与能力元数据', fmt: 'JSON', isCsv: false, view: 'full', sepBefore: true }
    ];

    function finNum(val) {
      if (val === null || val === undefined || val === '') return null;
      var n = Number(val);
      return isFinite(n) ? n : null;
    }

    function getFinOpsCapability(rep) {
      if (!rep || typeof rep !== 'object') return 'unavailable';
      var raw = rep.finops_capability || (rep.finops && rep.finops.capability) || '';
      var norm = String(raw).toLowerCase();
      if (norm === 'full' || norm === 'actual_only' || norm === 'unavailable') return norm;
      return 'unavailable';
    }

    function getFinLowMarginThreshold(rep) {
      var f = (rep && rep.finops) || {};
      var v = (f.guardrail_thresholds || {}).thin_margin_pct;
      if (v == null) v = f.low_margin_threshold_pct;
      if (v == null) v = (((state.config || {}).finops || {}).guardrail || {}).thin_margin_pct;
      return v == null ? FIN_LOW_MARGIN_DEFAULT_PCT : Number(v);
    }

    function getFinActualCost(obj) {
      return obj ? finNum(obj.actual_cost) : null;
    }

    function getFinAccountCost(obj) {
      return obj ? finNum(obj.account_cost) : null;
    }

    function getFinGrossMargin(obj) {
      if (!obj) return null;
      var gm = finNum(obj.gross_margin);
      if (gm !== null) return gm;
      return finNum(obj.net_margin);
    }

    function getFinGrossMarginPct(obj) {
      if (!obj) return null;
      var gp = finNum(obj.gross_margin_pct);
      if (gp !== null) return gp;
      return finNum(obj.margin_pct);
    }

    function getFinRoiPct(obj) {
      return obj ? finNum(obj.roi_pct) : null;
    }

    function formatFinCommas(absNum, decimals) {
      var fixed = Math.abs(absNum).toFixed(decimals);
      var parts = fixed.split('.');
      parts[0] = parts[0].replace(/\B(?=(\d{3})+(?!\d))/g, ',');
      return parts.length > 1 ? (parts[0] + '.' + parts[1]) : parts[0];
    }

    function formatFinUsd(val, opts) {
      opts = opts || {};
      var n = finNum(val);
      if (n === null) return '—';
      if (Math.abs(n) < 0.00005) n = 0;
      if (opts.exact4) {
        var s4 = n < 0 ? '-' : (opts.signed && n > 0 ? '+' : '');
        return s4 + '$' + formatFinCommas(n, 4);
      }
      if (n !== 0 && Math.abs(n) < 0.005) {
        if (n > 0) return opts.signed ? '+<$0.01' : '<$0.01';
        return '<-$0.01';
      }
      var sign = n < 0 ? '-' : (opts.signed && n > 0 ? '+' : '');
      return sign + '$' + formatFinCommas(n, 2);
    }

    function formatFinPct(val, exact4) {
      var n = finNum(val);
      if (n === null) return '—';
      if (Math.abs(n) < 0.00005) n = 0;
      return (exact4 ? n.toFixed(4) : n.toFixed(1)) + '%';
    }

    function getFinMarginPctTone(pct, threshold) {
      var n = finNum(pct);
      if (n === null) return 'muted';
      if (n < 0) return 'neg';
      if (n < (threshold != null ? threshold : FIN_LOW_MARGIN_DEFAULT_PCT)) return 'warn';
      return 'pos';
    }

    function getFinMarginValTone(margin) {
      var n = finNum(margin);
      if (n === null) return 'muted';
      if (n < -0.00005) return 'neg';
      if (n > 0.00005) return 'pos';
      return 'zero';
    }

    function resolveAccountFinGuardrail(a) {
      var rec = (a && a.recharge_recommendation) || {};
      var raw = rec.finops_guardrail || (a && a.finops && a.finops.guardrail) || '';
      if (raw && Object.prototype.hasOwnProperty.call(FIN_GUARDRAIL_META, raw)) {
        return FIN_GUARDRAIL_META[raw];
      }
      if (rec.roi_priority_tag === 'high_roi_priority') {
        return FIN_GUARDRAIL_META.high_roi_priority;
      }
      return null;
    }

    function extractAccountFinReason(a, guardMeta) {
      if (!a) return '';
      if (a.finops && a.finops.primary_reason) return String(a.finops.primary_reason);
      if (a.finops && Array.isArray(a.finops.reasons) && a.finops.reasons.length > 0 && a.finops.reasons[0]) {
        return String(a.finops.reasons[0]);
      }
      var rec = a.recharge_recommendation || {};
      var reasons = Array.isArray(rec.reasons) ? rec.reasons : [];
      var finRe = /毛利|倒挂|财务|亏损|ROI|成本|盈利|实收/i;
      for (var i = 0; i < reasons.length; i++) {
        if (reasons[i] && finRe.test(String(reasons[i]))) {
          return String(reasons[i]);
        }
      }
      if (rec.tier_changed_by_finops && reasons.length > 0 && reasons[0]) {
        return String(reasons[0]);
      }
      if (guardMeta && reasons.length > 0 && reasons[0]) {
        return String(reasons[0]);
      }
      return '';
    }

    function isFinRowRisk(margin, pct, cap, threshold, guardMeta) {
      if (cap !== 'full') return false;
      if (guardMeta && guardMeta.isRisk) return true;
      var m = finNum(margin);
      if (m !== null && m < -0.00005) return true;
      var p = finNum(pct);
      if (p !== null && p < (threshold != null ? threshold : FIN_LOW_MARGIN_DEFAULT_PCT)) return true;
      return false;
    }

    function matchesFinGroupSearch(g, query) {
      var q = String(query || '').trim().toLowerCase();
      if (!q) return true;
      var tokens = q.split(/\s+/).filter(Boolean);
      if (tokens.length === 0) return true;
      var gName = (g && (g.is_unassigned || Number(g.group_id) === 0)) ? '未分组 未归属分组' : String((g && g.group_name) || '');
      var hay = (
        gName + ' ' +
        String((g && g.group_name) || '') + ' ' +
        String((g && g.platform) || '') + ' ' +
        '#' + String((g && g.group_id != null) ? g.group_id : '')
      ).toLowerCase();
      for (var i = 0; i < tokens.length; i++) {
        if (hay.indexOf(tokens[i]) === -1) return false;
      }
      return true;
    }

    function matchesFinModelSearch(m, query) {
      var q = String(query || '').trim().toLowerCase();
      if (!q) return true;
      var tokens = q.split(/\s+/).filter(Boolean);
      if (tokens.length === 0) return true;
      var mName = (!m || !m.model || m.model === 'unknown') ? '未知模型 unknown' : String(m.model);
      var hay = (mName + ' ' + String((m && m.model) || '')).toLowerCase();
      for (var i = 0; i < tokens.length; i++) {
        if (hay.indexOf(tokens[i]) === -1) return false;
      }
      return true;
    }

    function compareFinNullable(va, vb, dir) {
      var a = finNum(va);
      var b = finNum(vb);
      var aNull = a === null;
      var bNull = b === null;
      if (aNull && bNull) return 0;
      if (aNull) return 1; // Nulls ALWAYS sink to bottom
      if (bNull) return -1;
      if (a === b) return 0;
      return dir === 'asc' ? (a < b ? -1 : 1) : (a > b ? -1 : 1);
    }

    function sortFinAccounts(rows, sortBy, sortDir, isPeriod, cap) {
      var arr = rows.slice();
      var key = sortBy || 'score';
      var dir = sortDir === 'asc' ? 'asc' : 'desc';
      arr.sort(function (a, b) {
        var cmp = 0;
        var ta = (a && a.totals) || {};
        var tb = (b && b.totals) || {};
        if (key === 'gross_margin' || key === 'net_margin') {
          cmp = compareFinNullable(cap === 'full' ? getFinGrossMargin(ta) : null, cap === 'full' ? getFinGrossMargin(tb) : null, dir);
        } else if (key === 'gross_margin_pct' || key === 'margin_pct') {
          cmp = compareFinNullable(cap === 'full' ? getFinGrossMarginPct(ta) : null, cap === 'full' ? getFinGrossMarginPct(tb) : null, dir);
        } else if (key === 'actual_cost') {
          cmp = compareFinNullable(cap !== 'unavailable' ? getFinActualCost(ta) : null, cap !== 'unavailable' ? getFinActualCost(tb) : null, dir);
        } else {
          var sa = isPeriod ? finNum(a && a.period_score) : finNum(a && a.daily_score);
          var sb = isPeriod ? finNum(b && b.period_score) : finNum(b && b.daily_score);
          cmp = compareFinNullable(sa, sb, dir);
        }
        if (cmp !== 0) return cmp;
        var ra = finNum(a && a.rank_overall);
        var rb = finNum(b && b.rank_overall);
        var rCmp = compareFinNullable(ra, rb, 'asc');
        if (rCmp !== 0) return rCmp;
        return (Number(a && a.account_id) || 0) - (Number(b && b.account_id) || 0);
      });
      return arr;
    }

    function sortFinRows(rows, sortBy, sortDir, cap, tieKey) {
      var arr = rows.slice();
      var key = sortBy || 'gross_margin';
      var dir = sortDir === 'asc' ? 'asc' : 'desc';
      arr.sort(function (a, b) {
        var cmp = 0;
        if (key === 'gross_margin_pct' || key === 'margin_pct') {
          cmp = compareFinNullable(cap === 'full' ? getFinGrossMarginPct(a) : null, cap === 'full' ? getFinGrossMarginPct(b) : null, dir);
        } else if (key === 'actual_cost') {
          cmp = compareFinNullable(cap !== 'unavailable' ? getFinActualCost(a) : null, cap !== 'unavailable' ? getFinActualCost(b) : null, dir);
        } else {
          cmp = compareFinNullable(cap === 'full' ? getFinGrossMargin(a) : null, cap === 'full' ? getFinGrossMargin(b) : null, dir);
        }
        if (cmp !== 0) return cmp;
        var actCmp = compareFinNullable(getFinActualCost(a), getFinActualCost(b), 'desc');
        if (actCmp !== 0) return actCmp;
        var na = String((a && a[tieKey]) || '');
        var nb = String((b && b[tieKey]) || '');
        return na < nb ? -1 : (na > nb ? 1 : 0);
      });
      return arr;
    }

    function showFinToast(type, text) {
      if (sched.finToastTimer) {
        window.clearTimeout(sched.finToastTimer);
        sched.finToastTimer = null;
      }
      sched.finToast = { type: type === 'err' ? 'err' : 'ok', text: String(text || '') };
      var duration = type === 'err' ? 5000 : 3500;
      sched.finToastTimer = window.setTimeout(function () {
        sched.finToastTimer = null;
        sched.finToast = null;
        if (sched.open) renderFinToastInPlace();
      }, duration);
      if (sched.open) renderFinToastInPlace();
    }

    function dismissFinToast() {
      if (sched.finToastTimer) {
        window.clearTimeout(sched.finToastTimer);
        sched.finToastTimer = null;
      }
      sched.finToast = null;
      if (sched.open) renderFinToastInPlace();
    }

    function renderFinToastHtml() {
      if (!sched.finToast || !sched.finToast.text) return '';
      var isErr = sched.finToast.type === 'err';
      var cls = isErr ? 's2p-aq-fin-toast-err' : 's2p-aq-fin-toast-ok';
      var roleAttr = isErr ? 'role="alert" aria-live="assertive"' : 'role="status" aria-live="polite"';
      return '<div class="s2p-aq-fin-toast ' + cls + '" data-s2p-fin-toast="1" ' + roleAttr + '>' +
        '<span class="s2p-aq-fin-toast-msg">' + escapeHtml(sched.finToast.text) + '</span>' +
        '<button type="button" class="s2p-aq-fin-toast-close" data-s2p-fin-toast-close="1" aria-label="关闭提示" title="关闭">×</button>' +
      '</div>';
    }

    function renderFinToastInPlace() {
      if (!sched.el) return;
      var slot = sched.el.querySelector('[data-s2p-fin-toast-slot="1"]');
      if (slot) {
        slot.innerHTML = renderFinToastHtml();
      } else {
        renderSchedPanel();
      }
    }

    function buildFinOpsExportSpec(exportType) {
      var item = null;
      for (var i = 0; i < FIN_EXPORT_ITEMS.length; i++) {
        if (FIN_EXPORT_ITEMS[i].key === exportType) {
          item = FIN_EXPORT_ITEMS[i];
          break;
        }
      }
      if (!item) return null;

      var isPeriod = sched.periodPreset !== 'single';
      if (!isPeriod && item.periodOnly) return null;

      var rep = isPeriod ? sched.periodData : sched.dailyData;
      var qs = [];
      if (isPeriod) {
        qs.push('scope=period');
        qs.push('preset=' + encodeURIComponent(sched.periodPreset));
        if (sched.periodPreset === 'custom') {
          var sd = String(sched.periodStartDate || (rep && rep.start_date) || '').trim();
          var ed = String(sched.periodEndDate || (rep && rep.end_date) || '').trim();
          if (sd) qs.push('start=' + encodeURIComponent(sd));
          if (ed) qs.push('end=' + encodeURIComponent(ed));
        }
      } else {
        qs.push('scope=daily');
        var curDate = String(sched.dailyDate || (rep && rep.date) || '').trim();
        if (curDate && /^\d{4}-\d{2}-\d{2}$/.test(curDate)) {
          qs.push('date=' + encodeURIComponent(curDate));
        }
      }

      if (item.isCsv) {
        qs.push('format=csv');
        qs.push('view=' + encodeURIComponent(item.view));
        qs.push('bom=1');
      } else {
        qs.push('format=json');
        qs.push('view=' + encodeURIComponent(item.view));
      }

      var tz = (rep && rep.timezone) || (state.config && state.config.scoring && state.config.scoring.daily && state.config.scoring.daily.default_timezone) || '';
      if (tz) qs.push('tz=' + encodeURIComponent(tz));

      var rangeLabel = isPeriod
        ? ((rep && rep.start_date && rep.end_date) ? (rep.start_date + '_to_' + rep.end_date) : sched.periodPreset)
        : ((rep && rep.date) || sched.dailyDate || 'daily');
      var ext = item.isCsv ? 'csv' : 'json';
      var fallbackFilename = 'sub2api-finops-' + (isPeriod ? 'period' : 'daily') + '-' + rangeLabel + '-' + item.view + '.' + ext;

      return {
        item: item,
        path: '/finops/export?' + qs.join('&'),
        fallbackFilename: fallbackFilename
      };
    }

    function updateFinExportUIInPlace() {
      if (!sched.el || sched.tab !== 'daily') return;
      var wrap = sched.el.querySelector('[data-s2p-fin-export-slot="1"]');
      if (!wrap) {
        renderSchedPanel();
        return;
      }
      var isPeriod = sched.periodPreset !== 'single';
      var rep = isPeriod ? sched.periodData : sched.dailyData;
      var cap = getFinOpsCapability(rep);
      wrap.innerHTML = renderFinExportControlInnerHtml(cap, isPeriod);
    }

    function focusFirstFinExportItem() {
      if (!sched.el) return;
      try {
        var menu = sched.el.querySelector('#s2p-fin-export-menu');
        if (!menu) return;
        var items = menu.querySelectorAll('[role="menuitem"]');
        for (var i = 0; i < items.length; i++) {
          if (!items[i].disabled && typeof items[i].focus === 'function') {
            items[i].focus();
            break;
          }
        }
      } catch (_) {}
    }

    function runFinOpsExport(exportType) {
      if (!state.mounted || !sched.open || sched.finExportBusy) return;
      var spec = buildFinOpsExportSpec(exportType);
      if (!spec) return;

      var exportSeq = ++sched.finExportSeq;
      sched.finExportOpen = false;
      sched.finExportBusy = true;
      if (sched.finExportAbortController) {
        try { sched.finExportAbortController.abort(); } catch (_) {}
      }
      var ctrl = typeof AbortController !== 'undefined' ? new AbortController() : null;
      sched.finExportAbortController = ctrl;
      updateFinExportUIInPlace();

      apiFetchFinOpsBlob(spec.path, {
        signal: ctrl ? ctrl.signal : undefined,
        timeoutMs: 30000,
        fallbackFilename: spec.fallbackFilename
      }).then(function (res) {
        if (exportSeq !== sched.finExportSeq) return;
        if (sched.finExportAbortController === ctrl) {
          sched.finExportAbortController = null;
        }
        sched.finExportBusy = false;
        if (!state.mounted || !sched.open) return;
        var downloaded = triggerFinOpsBlobDownload(res.blob, res.filename);
        updateFinExportUIInPlace();
        if (downloaded) {
          showFinToast('ok', '已开始下载 ' + res.filename);
        } else {
          showFinToast('err', '导出失败：当前浏览器环境不支持文件下载');
        }
      }).catch(function (err) {
        if (exportSeq !== sched.finExportSeq) return;
        if (sched.finExportAbortController === ctrl) {
          sched.finExportAbortController = null;
        }
        sched.finExportBusy = false;
        if (!state.mounted || !sched.open) return;
        updateFinExportUIInPlace();
        if (err && err.name === 'AbortError' && !err.isTimeout) return;
        var msg = (err && err.message) ? err.message : '导出失败，请稍后重试';
        showFinToast('err', '导出失败：' + msg);
      });
    }

    function showFinTrendTip(targetEl, dateStr) {
      if (!state.mounted || !sched.open || !targetEl || !dateStr) return;
      var rep = sched.periodData;
      if (!rep || !Array.isArray(rep.daily_trend)) return;
      var day = null;
      for (var i = 0; i < rep.daily_trend.length; i++) {
        if (rep.daily_trend[i] && rep.daily_trend[i].date === dateStr) {
          day = rep.daily_trend[i];
          break;
        }
      }
      if (!day) return;

      var cap = getFinOpsCapability(rep);
      var lowTh = getFinLowMarginThreshold(rep);
      var scoreVal = finNum(day.avg_daily_score);
      var actVal = cap !== 'unavailable' ? getFinActualCost(day) : null;
      var costVal = cap === 'full' ? getFinAccountCost(day) : null;
      var marginVal = cap === 'full' ? getFinGrossMargin(day) : null;
      var pctVal = cap === 'full' ? getFinGrossMarginPct(day) : null;

      var marginTone = getFinMarginValTone(marginVal);
      var marginCls = marginTone === 'pos' ? ' s2p-aq-fin-num-pos' : (marginTone === 'neg' ? ' s2p-aq-fin-num-neg' : (marginTone === 'muted' ? ' s2p-aq-fin-num-muted' : ''));
      var pctTone = getFinMarginPctTone(pctVal, lowTh);
      var pctCls = pctTone === 'pos' ? ' s2p-aq-fin-num-pos' : (pctTone === 'warn' ? ' s2p-aq-fin-num-warn' : (pctTone === 'neg' ? ' s2p-aq-fin-num-neg' : ' s2p-aq-fin-num-muted'));

      var portal = ensurePortal();
      if (!sched.finTrendTipEl || !sched.finTrendTipEl.isConnected) {
        sched.finTrendTipEl = document.createElement('div');
        sched.finTrendTipEl.id = 's2p-fin-trend-tip';
        sched.finTrendTipEl.className = 's2p-aq-fin-trend-tip';
        sched.finTrendTipEl.setAttribute('data-s2p-plugin', PLUGIN_ID);
        sched.finTrendTipEl.setAttribute('role', 'tooltip');
        portal.appendChild(sched.finTrendTipEl);
      }

      var footText = '请求 ' + formatCompactCount(day.total_requests || 0) + ' · 扣分错 ' + formatRate(day.error_rate_pct, false) + ' · ' +
        (cap === 'full' ? '点击查看单日' : '成本暂不可用');

      sched.finTrendTipEl.innerHTML =
        '<div class="s2p-aq-fin-tip-head">' +
          '<span class="s2p-aq-fin-tip-date-wrap">' +
            '<span class="s2p-aq-fin-tip-date">' + escapeHtml(day.date || '—') + '</span>' +
            (day.is_partial_day ? '<span class="s2p-aq-fin-tip-partial">今日实时</span>' : '') +
          '</span>' +
          '<span class="s2p-aq-fin-tip-score">均分 ' + escapeHtml(scoreVal !== null ? scoreVal.toFixed(1) : '—') + '</span>' +
        '</div>' +
        '<div class="s2p-aq-fin-tip-grid">' +
          '<span class="s2p-aq-fin-tip-k">实际收入</span><span class="s2p-aq-fin-tip-v">' + escapeHtml(formatFinUsd(actVal)) + '</span>' +
          '<span class="s2p-aq-fin-tip-k">上游成本</span><span class="s2p-aq-fin-tip-v">' + escapeHtml(formatFinUsd(costVal)) + '</span>' +
          '<span class="s2p-aq-fin-tip-k">当日净毛利</span><span class="s2p-aq-fin-tip-v' + marginCls + '">' + escapeHtml(formatFinUsd(marginVal, { signed: true })) + '</span>' +
          '<span class="s2p-aq-fin-tip-k">当日毛利率</span><span class="s2p-aq-fin-tip-v' + pctCls + '">' + escapeHtml(formatFinPct(pctVal)) + '</span>' +
        '</div>' +
        '<div class="s2p-aq-fin-tip-foot">' + escapeHtml(footText) + '</div>';

      sched.finTrendTipEl.style.display = 'flex';
      sched.finTrendTipDate = dateStr;

      try {
        var rect = targetEl.getBoundingClientRect();
        var tipW = sched.finTrendTipEl.offsetWidth || 240;
        var tipH = sched.finTrendTipEl.offsetHeight || 148;
        var winW = window.innerWidth || 1440;
        var left = Math.round(rect.left + (rect.width / 2) - (tipW / 2));
        if (left < 10) left = 10;
        if (left + tipW > winW - 10) left = Math.max(10, winW - tipW - 10);
        var top = Math.round(rect.top - tipH - 8);
        if (top < 12) {
          top = Math.round(rect.bottom + 8);
        }
        sched.finTrendTipEl.style.left = left + 'px';
        sched.finTrendTipEl.style.top = top + 'px';
      } catch (_) {}
    }

    function renderFinExportControlInnerHtml(cap, isPeriod) {
      var busy = !!sched.finExportBusy;
      var open = !!sched.finExportOpen && !busy;
      var iconHtml = busy
        ? '<span class="s2p-aq-fin-spin" aria-hidden="true"></span>'
        : '<svg class="s2p-aq-fin-export-ico" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M8 2.5v7.5"/><path d="M5 7.5L8 10.5l3-3"/><path d="M2.5 12.5h11"/></svg>';
      var btnHtml =
        '<button type="button" id="s2p-fin-export-btn" class="s2p-aq-fin-export-btn" data-s2p-fin-export-toggle="1" ' +
          'aria-haspopup="menu" aria-expanded="' + (open ? 'true' : 'false') + '" aria-controls="s2p-fin-export-menu"' +
          (busy ? ' disabled aria-busy="true"' : '') + '>' +
          iconHtml +
          '<span>' + (busy ? '导出中…' : '导出对账单') + '</span>' +
          '<span class="s2p-aq-fin-export-caret" aria-hidden="true">▾</span>' +
        '</button>';

      if (!open) return btnHtml;

      var menuItemsHtml = FIN_EXPORT_ITEMS.map(function (it) {
        var sep = it.sepBefore ? '<div class="s2p-aq-fin-export-sep" role="separator"></div>' : '';
        var disabledReason = '';
        if (it.periodOnly && !isPeriod) {
          disabledReason = '逐日趋势仅在多日周期模式可用';
        } else if (it.isCsv && cap === 'unavailable') {
          disabledReason = '当前后端成本列不可用，暂不支持导出明细 CSV';
        }
        var isDisabled = !!disabledReason;
        return sep +
          '<button type="button" role="menuitem" class="s2p-aq-fin-export-item" data-s2p-fin-export-type="' + escapeHtml(it.key) + '"' +
            (isDisabled ? ' disabled title="' + escapeHtml(disabledReason) + '"' : '') + '>' +
            '<span class="s2p-aq-fin-export-item-main">' +
              '<span class="s2p-aq-fin-export-item-title">' + escapeHtml(it.title) + '</span>' +
              '<span class="s2p-aq-fin-export-item-sub">' + escapeHtml(disabledReason || it.sub) + '</span>' +
            '</span>' +
            '<span class="s2p-aq-fin-export-fmt">' + escapeHtml(it.fmt) + '</span>' +
          '</button>';
      }).join('');

      return btnHtml +
        '<div id="s2p-fin-export-menu" class="s2p-aq-fin-export-menu" role="menu" aria-labelledby="s2p-fin-export-btn">' +
          menuItemsHtml +
        '</div>';
    }

    function renderFinOverviewStripHtml(rep, isPeriod) {
      var cap = getFinOpsCapability(rep);
      var lowTh = getFinLowMarginThreshold(rep);
      var ps = (rep && rep.pool_summary) || {};
      var finMeta = (rep && rep.finops) || {};

      var actVal = cap !== 'unavailable' ? getFinActualCost(ps) : null;
      var costVal = cap === 'full' ? getFinAccountCost(ps) : null;
      var marginVal = cap === 'full' ? getFinGrossMargin(ps) : null;
      var pctVal = cap === 'full' ? getFinGrossMarginPct(ps) : null;

      var allAccs = Array.isArray(rep && rep.accounts) ? rep.accounts : [];
      var negAccCnt = ps.negative_margin_accounts != null ? Number(ps.negative_margin_accounts) : 0;
      var lowAccCnt = 0;
      if (cap === 'full') {
        var computedNeg = 0;
        for (var i = 0; i < allAccs.length; i++) {
          var at = (allAccs[i] && allAccs[i].totals) || {};
          var am = getFinGrossMargin(at);
          var ap = getFinGrossMarginPct(at);
          if (am !== null && am < -0.00005) computedNeg += 1;
          else if (ap !== null && ap >= 0 && ap < lowTh) lowAccCnt += 1;
        }
        if (ps.negative_margin_accounts == null) negAccCnt = computedNeg;
      }

      var scopeNote = isPeriod ? '全池周期汇总' : '全池单日汇总';
      if (rep && (rep.includes_partial_today === true || rep.is_partial_day === true)) {
        scopeNote += ' · 含今日实时';
      }

      var degradedHtml = '';
      if (cap === 'actual_only') {
        var warnMsg = finMeta.warning
          ? String(finMeta.warning)
          : '当前数据库缺少上游成本倍率列（account_rate_multiplier），仅展示实际收入（actual_cost），上游成本、净毛利与毛利率诚实置空为 —，护栏与风险筛选已自动暂停。';
        degradedHtml =
          '<div class="s2p-aq-fin-degraded-banner s2p-aq-fin-degraded-warn" data-s2p-fin-degraded="actual_only" role="status">' +
            '<span class="s2p-aq-fin-degraded-ico" aria-hidden="true">⚠</span>' +
            '<span>' + escapeHtml(warnMsg) + '</span>' +
          '</div>';
      } else if (cap === 'unavailable') {
        var unavailMsg = finMeta.warning
          ? String(finMeta.warning)
          : '当前数据库 usage_logs 缺少成本列或后端暂未返回 FinOps 字段，财务指标已诚实置空为 —（不伪造 $0.00 或 100%）。';
        degradedHtml =
          '<div class="s2p-aq-fin-degraded-banner s2p-aq-fin-degraded-neutral" data-s2p-fin-degraded="unavailable" role="status">' +
            '<span class="s2p-aq-fin-degraded-ico" aria-hidden="true">ℹ</span>' +
            '<span>' + escapeHtml(unavailMsg) + '</span>' +
          '</div>';
      }

      var marginTone = getFinMarginValTone(marginVal);
      var marginCardCls = marginTone === 'pos' ? ' s2p-aq-fin-kpi-pos' : (marginTone === 'neg' ? ' s2p-aq-fin-kpi-neg' : '');
      var marginValCls = marginTone === 'pos' ? ' s2p-aq-fin-num-pos' : (marginTone === 'neg' ? ' s2p-aq-fin-num-neg' : (marginTone === 'muted' ? ' s2p-aq-fin-num-muted' : ''));
      var marginSub = '成本缺失，暂不核算';
      if (cap === 'full' && marginVal !== null) {
        if (marginTone === 'pos') marginSub = '盈利 · 实际 − 成本';
        else if (marginTone === 'neg') marginSub = '倒挂亏损 · 需排查定价/倍率';
        else marginSub = '本周期无产生费用';
      }

      var pctTone = getFinMarginPctTone(pctVal, lowTh);
      var pctValCls = pctTone === 'pos' ? ' s2p-aq-fin-num-pos' : (pctTone === 'warn' ? ' s2p-aq-fin-num-warn' : (pctTone === 'neg' ? ' s2p-aq-fin-num-neg' : ' s2p-aq-fin-num-muted'));
      var pctSub = '成本缺失，暂不计算';
      if (cap === 'full') {
        if (pctVal === null) {
          pctSub = '实收为 0 暂不计算';
        } else if (negAccCnt > 0 || lowAccCnt > 0) {
          pctSub = '倒挂 ' + negAccCnt + ' · 低毛利 ' + lowAccCnt + ' 个账号';
        } else {
          pctSub = '高于 ' + lowTh + '% 健康线';
        }
      }

      var actTitle = actVal !== null ? ('实际收入 (actual_cost): ' + formatFinUsd(actVal, { exact4: true })) : '实际收入暂不可用';
      var costTitle = costVal !== null ? ('上游成本 (account_cost): ' + formatFinUsd(costVal, { exact4: true })) : '上游成本暂不可用';
      var marginTitle = marginVal !== null ? ('净毛利 (actual - account): ' + formatFinUsd(marginVal, { signed: true, exact4: true })) : '净毛利暂不可用';
      var pctTitle = pctVal !== null ? ('毛利率: ' + formatFinPct(pctVal, true) + '（净毛利 / 实际收入）') : '实收为 0 或成本缺失，暂不计算毛利率';

      return '<section id="s2p-fin-overview" class="s2p-aq-fin-overview" data-s2p-fin-capability="' + escapeHtml(cap) + '">' +
        '<div class="s2p-aq-fin-head">' +
          '<div class="s2p-aq-fin-head-left">' +
            '<span class="s2p-aq-fin-title">FinOps 周期对账</span>' +
            '<span class="s2p-aq-fin-calibre-badge" title="严格按实际收费 (actual_cost) − 上游成本 (account_cost) 核算，不使用用户标价 (cost) 或账户余额">实际 − 成本</span>' +
            '<span class="s2p-aq-fin-scope-note">' + escapeHtml(scopeNote) + '</span>' +
          '</div>' +
          '<div class="s2p-aq-fin-export-wrap" data-s2p-fin-export-slot="1">' +
            renderFinExportControlInnerHtml(cap, isPeriod) +
          '</div>' +
        '</div>' +
        degradedHtml +
        '<div class="s2p-aq-fin-kpi-grid">' +
          '<div class="s2p-aq-fin-kpi-card" data-s2p-fin-kpi="actual">' +
            '<span class="s2p-aq-fin-kpi-label">实际收入</span>' +
            '<span class="s2p-aq-fin-kpi-val' + (actVal === null ? ' s2p-aq-fin-num-muted' : '') + '" title="' + escapeHtml(actTitle) + '">' + escapeHtml(formatFinUsd(actVal)) + '</span>' +
            '<span class="s2p-aq-fin-kpi-sub">USD · 实收 actual_cost</span>' +
          '</div>' +
          '<div class="s2p-aq-fin-kpi-card" data-s2p-fin-kpi="cost">' +
            '<span class="s2p-aq-fin-kpi-label">上游成本</span>' +
            '<span class="s2p-aq-fin-kpi-val' + (costVal === null ? ' s2p-aq-fin-num-muted' : '') + '" title="' + escapeHtml(costTitle) + '">' + escapeHtml(formatFinUsd(costVal)) + '</span>' +
            '<span class="s2p-aq-fin-kpi-sub">USD · 成本 account_cost</span>' +
          '</div>' +
          '<div class="s2p-aq-fin-kpi-card' + marginCardCls + '" data-s2p-fin-kpi="margin">' +
            '<span class="s2p-aq-fin-kpi-label">净毛利</span>' +
            '<span class="s2p-aq-fin-kpi-val' + marginValCls + '" title="' + escapeHtml(marginTitle) + '">' + escapeHtml(formatFinUsd(marginVal, { signed: true })) + '</span>' +
            '<span class="s2p-aq-fin-kpi-sub">' + escapeHtml(marginSub) + '</span>' +
          '</div>' +
          '<div class="s2p-aq-fin-kpi-card" data-s2p-fin-kpi="margin_pct">' +
            '<span class="s2p-aq-fin-kpi-label">整体毛利率</span>' +
            '<span class="s2p-aq-fin-kpi-val' + pctValCls + '" title="' + escapeHtml(pctTitle) + '">' + escapeHtml(formatFinPct(pctVal)) + '</span>' +
            '<span class="s2p-aq-fin-kpi-sub">' + escapeHtml(pctSub) + '</span>' +
          '</div>' +
        '</div>' +
      '</section>';
    }

    function countFinRiskItems(rep, view) {
      var cap = getFinOpsCapability(rep);
      if (cap !== 'full') return null;
      var lowTh = getFinLowMarginThreshold(rep);
      var count = 0;
      if (view === 'groups') {
        var gs = Array.isArray(rep && rep.by_group) ? rep.by_group : [];
        for (var i = 0; i < gs.length; i++) {
          if (isFinRowRisk(getFinGrossMargin(gs[i]), getFinGrossMarginPct(gs[i]), cap, lowTh, null)) count += 1;
        }
      } else if (view === 'models') {
        var ms = Array.isArray(rep && rep.by_model) ? rep.by_model : [];
        for (var j = 0; j < ms.length; j++) {
          if (isFinRowRisk(getFinGrossMargin(ms[j]), getFinGrossMarginPct(ms[j]), cap, lowTh, null)) count += 1;
        }
      } else {
        var accs = Array.isArray(rep && rep.accounts) ? rep.accounts : [];
        for (var k = 0; k < accs.length; k++) {
          var a = accs[k];
          var t = (a && a.totals) || {};
          var gm = resolveAccountFinGuardrail(a);
          if (isFinRowRisk(getFinGrossMargin(t), getFinGrossMarginPct(t), cap, lowTh, gm)) count += 1;
        }
      }
      return count;
    }

    function renderFinViewbarHtml(rep) {
      var cap = getFinOpsCapability(rep);
      var view = sched.finView || 'accounts';
      var accCnt = Array.isArray(rep && rep.accounts) ? rep.accounts.length : 0;
      var grpCnt = Array.isArray(rep && rep.by_group) ? rep.by_group.length : 0;
      var modCnt = Array.isArray(rep && rep.by_model) ? rep.by_model.length : 0;
      var riskCnt = countFinRiskItems(rep, view);

      var views = [
        { k: 'accounts', label: '账号充值决策', cnt: accCnt },
        { k: 'groups', label: '分组盈亏对账', cnt: grpCnt },
        { k: 'models', label: '模型盈亏对账', cnt: modCnt }
      ];
      var segBtnsHtml = views.map(function (v) {
        var active = view === v.k;
        return '<button type="button" role="tab" aria-selected="' + (active ? 'true' : 'false') + '" class="s2p-aq-fin-seg-btn' + (active ? ' s2p-aq-fin-seg-active' : '') + '" data-s2p-fin-view="' + v.k + '">' +
          '<span>' + escapeHtml(v.label) + '</span>' +
          '<span class="s2p-aq-fin-seg-cnt">(' + escapeHtml(v.cnt) + ')</span>' +
        '</button>';
      }).join('');

      var riskDisabled = cap !== 'full';
      var riskActive = !riskDisabled && !!sched.finRiskOnly;
      var riskPillHtml =
        '<button type="button" class="s2p-aq-fin-filter-pill' + (riskActive ? ' s2p-aq-fin-filter-active' : '') + '" ' +
          'data-s2p-fin-risk-only="1" aria-pressed="' + (riskActive ? 'true' : 'false') + '"' +
          (riskDisabled ? ' disabled title="成本数据不可用，暂无法按毛利风险筛选"' : ' title="筛选净毛利 < 0 或低毛利警示记录"') + '>' +
          '<span class="s2p-aq-fin-filter-dot" aria-hidden="true"></span>' +
          '<span>仅看负毛利/低毛利</span>' +
          '<span class="s2p-aq-fin-filter-cnt">(' + escapeHtml(riskDisabled ? '—' : riskCnt) + ')</span>' +
        '</button>';

      var curSort = (sched.finSortBy && sched.finSortBy[view]) || (view === 'accounts' ? 'score' : 'gross_margin');
      if (view !== 'accounts' && curSort === 'score') curSort = 'gross_margin';
      var curDir = (sched.finSortDir && sched.finSortDir[view]) === 'asc' ? 'asc' : 'desc';

      var sortOpts = [];
      if (view === 'accounts') sortOpts.push({ v: 'score', l: '综合评分' });
      sortOpts.push({ v: 'gross_margin', l: '净毛利' });
      sortOpts.push({ v: 'gross_margin_pct', l: '毛利率' });
      sortOpts.push({ v: 'actual_cost', l: '实际收入' });

      var optsHtml = sortOpts.map(function (o) {
        return '<option value="' + o.v + '"' + (curSort === o.v ? ' selected' : '') + '>' + escapeHtml(o.l) + '</option>';
      }).join('');

      return '<div class="s2p-aq-fin-viewbar" data-s2p-fin-viewbar="1">' +
        '<div class="s2p-aq-fin-seg" role="tablist" aria-label="周期对账视角">' + segBtnsHtml + '</div>' +
        '<div class="s2p-aq-fin-controls">' +
          riskPillHtml +
          '<div class="s2p-aq-fin-sort-group">' +
            '<label class="s2p-aq-fin-sort-lbl" for="s2p-fin-sort-select">排序</label>' +
            '<select id="s2p-fin-sort-select" class="s2p-aq-fin-sort-select" data-s2p-fin-sort="1" aria-label="排序字段">' + optsHtml + '</select>' +
            '<button type="button" class="s2p-aq-fin-sort-dir" data-s2p-fin-sort-dir="1" aria-label="切换升降序" title="' + (curDir === 'asc' ? '当前升序（点击切换降序）' : '当前降序（点击切换升序）') + '">' + (curDir === 'asc' ? '↑' : '↓') + '</button>' +
          '</div>' +
        '</div>' +
      '</div>';
    }

    function renderFinPctChipHtml(pctVal, lowTh) {
      var tone = getFinMarginPctTone(pctVal, lowTh);
      var txt = formatFinPct(pctVal);
      var tip = pctVal !== null ? ('毛利率: ' + formatFinPct(pctVal, true) + '（净毛利 / 实际收入）') : '实收为 0 或成本缺失，暂不计算毛利率';
      return '<span class="s2p-aq-fin-pct-chip s2p-aq-fin-pct-' + tone + '" title="' + escapeHtml(tip) + '">' + escapeHtml(txt) + '</span>';
    }

    function renderFinGroupsViewHtml(rep, allGroups, searchedGroups) {
      var cap = getFinOpsCapability(rep);
      var lowTh = getFinLowMarginThreshold(rep);
      var ps = (rep && rep.pool_summary) || {};
      var poolGrossMargin = cap === 'full' ? getFinGrossMargin(ps) : null;

      if (cap === 'unavailable') {
        return '<div class="s2p-aq-fin-empty" data-s2p-fin-empty="unavailable">' +
          '<div class="s2p-aq-fin-empty-title">暂无法展示分组盈亏对账</div>' +
          '<div class="s2p-aq-fin-empty-sub">当前后端 usage_logs 缺少成本字段，已诚实停用分组盈亏视图；升级数据库迁移后将自动启用。</div>' +
        '</div>';
      }

      if (allGroups.length === 0) {
        return '<div class="s2p-aq-fin-empty" data-s2p-fin-empty="no_spend">' +
          '<div class="s2p-aq-fin-empty-title">当前周期暂无产生费用的分组</div>' +
          '<div class="s2p-aq-fin-empty-sub">尝试切换至近 7 天 / 近 30 天等更长统计周期。</div>' +
        '</div>';
      }

      var filtered = searchedGroups.filter(function (g) {
        if (!sched.finRiskOnly || cap !== 'full') return true;
        return isFinRowRisk(getFinGrossMargin(g), getFinGrossMarginPct(g), cap, lowTh, null);
      });

      if (filtered.length === 0) {
        return '<div class="s2p-aq-fin-empty" data-s2p-fin-empty="filtered">' +
          '<div class="s2p-aq-fin-empty-title">当前筛选条件下无匹配分组</div>' +
          '<div class="s2p-aq-fin-empty-sub">可以清空搜索关键词或关闭「仅看负毛利/低毛利」筛选后重新查看。</div>' +
          '<button type="button" class="s2p-aq-fin-reset-btn" data-s2p-fin-reset-filters="1">重置筛选</button>' +
        '</div>';
      }

      var sortBy = (sched.finSortBy && sched.finSortBy.groups) || 'gross_margin';
      var sortDir = (sched.finSortDir && sched.finSortDir.groups) || 'desc';
      var sorted = sortFinRows(filtered, sortBy, sortDir, cap, 'group_name');

      var sumReqs = 0;
      var sumAct = 0;
      var hasAnyAct = false;
      var sumCost = 0;
      var hasAnyCost = false;
      var sumMargin = 0;
      var hasAnyMargin = false;

      var rowsHtml = sorted.map(function (g) {
        var isUnassigned = !!(g.is_unassigned || Number(g.group_id) === 0);
        var isDeleted = !!g.is_deleted;
        var st = String(g.status || '').toLowerCase();
        var isDisabled = !isUnassigned && !isDeleted && st && st !== 'active';

        var gNameRaw = String(g.group_name || (g.group_id != null ? ('Group #' + g.group_id) : '未归属分组'));
        var nameCellInner = isUnassigned
          ? '<span class="s2p-aq-fin-tag-ungrouped" title="历史请求未绑定路由分组 (group_id = 0)">未分组</span>'
          : ('<span class="s2p-aq-fin-group-name" title="' + escapeHtml(gNameRaw) + '">' + escapeHtml(gNameRaw) + '</span>' +
            (isDeleted ? '<span class="s2p-aq-fin-tag-disabled">已删除</span>' : (isDisabled ? '<span class="s2p-aq-fin-tag-disabled">已停用</span>' : '')));

        var platStr = String(g.platform || '').trim();
        var platHtml = platStr
          ? '<span class="s2p-aq-fin-plat-chip" title="' + escapeHtml(platStr) + '">' + escapeHtml(platStr) + '</span>'
          : '<span class="s2p-aq-fin-num-muted">—</span>';

        var rateStr = (!isUnassigned && g.rate_multiplier != null) ? formatGroupRateMultiplier(g.rate_multiplier) : '';
        var reqCnt = Number(g.requests) || 0;
        sumReqs += reqCnt;

        var actVal = getFinActualCost(g);
        var costVal = cap === 'full' ? getFinAccountCost(g) : null;
        var marginVal = cap === 'full' ? getFinGrossMargin(g) : null;
        var pctVal = cap === 'full' ? getFinGrossMarginPct(g) : null;

        if (actVal !== null) { sumAct += actVal; hasAnyAct = true; }
        if (costVal !== null) { sumCost += costVal; hasAnyCost = true; }
        if (marginVal !== null) { sumMargin += marginVal; hasAnyMargin = true; }

        var sharePct = (cap === 'full' && poolGrossMargin !== null && poolGrossMargin > 0 && marginVal !== null)
          ? (marginVal / poolGrossMargin) * 100
          : null;
        var shareTitle = sharePct !== null
          ? ('毛利占比: ' + formatFinPct(sharePct, true) + '（分组净毛利 / 全池净毛利）')
          : '整体净毛利 ≤ 0 或成本缺失时不计算占比';
        var shareBarW = sharePct !== null && sharePct > 0 ? Math.max(2, Math.min(100, Math.round(sharePct))) : 0;
        var shareHtml = sharePct !== null
          ? '<div class="s2p-aq-fin-share-cell" title="' + escapeHtml(shareTitle) + '">' +
              '<span>' + escapeHtml(formatFinPct(sharePct)) + '</span>' +
              (shareBarW > 0 ? '<span class="s2p-aq-fin-share-bar"><span class="s2p-aq-fin-share-fill" style="width:' + shareBarW + '%"></span></span>' : '') +
            '</div>'
          : '<span class="s2p-aq-fin-num-muted" title="' + escapeHtml(shareTitle) + '">—</span>';

        var mTone = getFinMarginValTone(marginVal);
        var mCls = mTone === 'pos' ? 's2p-aq-fin-num-pos' : (mTone === 'neg' ? 's2p-aq-fin-num-neg' : (mTone === 'muted' ? 's2p-aq-fin-num-muted' : ''));
        var isLossRow = cap === 'full' && marginVal !== null && marginVal < -0.00005;

        return '<tr' + (isLossRow ? ' class="s2p-aq-fin-row-loss"' : '') + '>' +
          '<td><div class="s2p-aq-fin-group-cell">' + nameCellInner + '</div></td>' +
          '<td>' + platHtml + '</td>' +
          '<td class="s2p-aq-fin-num">' + escapeHtml(rateStr || '—') + '</td>' +
          '<td class="s2p-aq-fin-num" title="' + escapeHtml(formatFinCommas(reqCnt, 0) + ' 次') + '">' + escapeHtml(formatCompactCount(reqCnt)) + '</td>' +
          '<td class="s2p-aq-fin-num" title="' + escapeHtml(actVal !== null ? ('实际收入: ' + formatFinUsd(actVal, { exact4: true })) : '—') + '">' + escapeHtml(formatFinUsd(actVal)) + '</td>' +
          '<td class="s2p-aq-fin-num" title="' + escapeHtml(costVal !== null ? ('上游成本: ' + formatFinUsd(costVal, { exact4: true })) : '—') + '">' + escapeHtml(formatFinUsd(costVal)) + '</td>' +
          '<td class="s2p-aq-fin-num ' + mCls + '" title="' + escapeHtml(marginVal !== null ? ('净毛利: ' + formatFinUsd(marginVal, { signed: true, exact4: true })) : '—') + '"><strong>' + escapeHtml(formatFinUsd(marginVal, { signed: true })) + '</strong></td>' +
          '<td class="s2p-aq-fin-num">' + renderFinPctChipHtml(pctVal, lowTh) + '</td>' +
          '<td class="s2p-aq-fin-num">' + shareHtml + '</td>' +
        '</tr>';
      }).join('');

      var totAct = hasAnyAct ? sumAct : null;
      var totCost = (cap === 'full' && hasAnyCost) ? sumCost : null;
      var totMargin = (cap === 'full' && hasAnyMargin) ? sumMargin : null;
      var totPct = (totMargin !== null && totAct !== null && totAct > 0) ? (totMargin / totAct) * 100 : null;
      var totShare = (cap === 'full' && poolGrossMargin !== null && poolGrossMargin > 0 && totMargin !== null)
        ? (totMargin / poolGrossMargin) * 100
        : null;
      var totTone = getFinMarginValTone(totMargin);
      var totMCls = totTone === 'pos' ? 's2p-aq-fin-num-pos' : (totTone === 'neg' ? 's2p-aq-fin-num-neg' : (totTone === 'muted' ? 's2p-aq-fin-num-muted' : ''));

      return '<div class="s2p-aq-fin-table-wrap" data-s2p-fin-view-panel="groups">' +
        '<table class="s2p-aq-fin-table s2p-aq-fin-groups-table">' +
          '<thead><tr>' +
            '<th class="s2p-aq-fin-g-name">分组</th>' +
            '<th class="s2p-aq-fin-g-plat">平台</th>' +
            '<th class="s2p-aq-fin-g-rate s2p-aq-fin-num">倍率</th>' +
            '<th class="s2p-aq-fin-g-req s2p-aq-fin-num">请求数</th>' +
            '<th class="s2p-aq-fin-g-act s2p-aq-fin-num">实际收入</th>' +
            '<th class="s2p-aq-fin-g-cost s2p-aq-fin-num">上游成本</th>' +
            '<th class="s2p-aq-fin-g-margin s2p-aq-fin-num">净毛利</th>' +
            '<th class="s2p-aq-fin-g-pct s2p-aq-fin-num">毛利率</th>' +
            '<th class="s2p-aq-fin-g-share s2p-aq-fin-num">毛利占比</th>' +
          '</tr></thead>' +
          '<tbody>' + rowsHtml + '</tbody>' +
          '<tfoot><tr>' +
            '<td colspan="3">合计（' + escapeHtml(sorted.length) + ' 个分组）</td>' +
            '<td class="s2p-aq-fin-num">' + escapeHtml(formatCompactCount(sumReqs)) + '</td>' +
            '<td class="s2p-aq-fin-num">' + escapeHtml(formatFinUsd(totAct)) + '</td>' +
            '<td class="s2p-aq-fin-num">' + escapeHtml(formatFinUsd(totCost)) + '</td>' +
            '<td class="s2p-aq-fin-num ' + totMCls + '">' + escapeHtml(formatFinUsd(totMargin, { signed: true })) + '</td>' +
            '<td class="s2p-aq-fin-num">' + renderFinPctChipHtml(totPct, lowTh) + '</td>' +
            '<td class="s2p-aq-fin-num">' + escapeHtml(formatFinPct(totShare)) + '</td>' +
          '</tr></tfoot>' +
        '</table>' +
      '</div>';
    }

    function renderFinModelsViewHtml(rep, allModels, searchedModels) {
      var cap = getFinOpsCapability(rep);
      var lowTh = getFinLowMarginThreshold(rep);

      if (cap === 'unavailable') {
        return '<div class="s2p-aq-fin-empty" data-s2p-fin-empty="unavailable">' +
          '<div class="s2p-aq-fin-empty-title">暂无法展示模型盈亏对账</div>' +
          '<div class="s2p-aq-fin-empty-sub">当前后端 usage_logs 缺少成本字段，已诚实停用模型盈亏视图；升级数据库迁移后将自动启用。</div>' +
        '</div>';
      }

      if (allModels.length === 0) {
        return '<div class="s2p-aq-fin-empty" data-s2p-fin-empty="no_spend">' +
          '<div class="s2p-aq-fin-empty-title">当前周期暂无产生费用的模型</div>' +
          '<div class="s2p-aq-fin-empty-sub">尝试切换至近 7 天 / 近 30 天等更长统计周期。</div>' +
        '</div>';
      }

      var filtered = searchedModels.filter(function (m) {
        if (!sched.finRiskOnly || cap !== 'full') return true;
        return isFinRowRisk(getFinGrossMargin(m), getFinGrossMarginPct(m), cap, lowTh, null);
      });

      if (filtered.length === 0) {
        return '<div class="s2p-aq-fin-empty" data-s2p-fin-empty="filtered">' +
          '<div class="s2p-aq-fin-empty-title">当前筛选条件下无匹配模型</div>' +
          '<div class="s2p-aq-fin-empty-sub">可以清空搜索关键词或关闭「仅看负毛利/低毛利」筛选后重新查看。</div>' +
          '<button type="button" class="s2p-aq-fin-reset-btn" data-s2p-fin-reset-filters="1">重置筛选</button>' +
        '</div>';
      }

      var sortBy = (sched.finSortBy && sched.finSortBy.models) || 'gross_margin';
      var sortDir = (sched.finSortDir && sched.finSortDir.models) || 'desc';
      var sorted = sortFinRows(filtered, sortBy, sortDir, cap, 'model');

      var sumReqs = 0;
      var sumAct = 0;
      var hasAnyAct = false;
      var sumCost = 0;
      var hasAnyCost = false;
      var sumMargin = 0;
      var hasAnyMargin = false;

      var rowsHtml = sorted.map(function (m) {
        var rawModel = String((m && m.model) || '').trim();
        var isUnknown = !rawModel || rawModel.toLowerCase() === 'unknown';
        var modelCellHtml = isUnknown
          ? '<span class="s2p-aq-fin-model-unknown" title="原始模型字段为空或 unknown">未知模型</span>'
          : '<span class="s2p-aq-fin-model-id" title="' + escapeHtml(rawModel) + '">' + escapeHtml(rawModel) + '</span>';

        var reqCnt = Number(m.requests) || 0;
        sumReqs += reqCnt;

        var actVal = getFinActualCost(m);
        var costVal = cap === 'full' ? getFinAccountCost(m) : null;
        var marginVal = cap === 'full' ? getFinGrossMargin(m) : null;
        var pctVal = cap === 'full' ? getFinGrossMarginPct(m) : null;

        if (actVal !== null) { sumAct += actVal; hasAnyAct = true; }
        if (costVal !== null) { sumCost += costVal; hasAnyCost = true; }
        if (marginVal !== null) { sumMargin += marginVal; hasAnyMargin = true; }

        var per1k = (cap === 'full' && reqCnt > 0 && marginVal !== null) ? (marginVal / reqCnt) * 1000 : null;
        var per1kTone = getFinMarginValTone(per1k);
        var per1kCls = per1kTone === 'pos' ? 's2p-aq-fin-num-pos' : (per1kTone === 'neg' ? 's2p-aq-fin-num-neg' : (per1kTone === 'muted' ? 's2p-aq-fin-num-muted' : ''));
        var per1kTitle = per1k !== null
          ? ('每千请求毛利: ' + formatFinUsd(per1k, { signed: true, exact4: true }) + '（净毛利 / 请求数 × 1000）')
          : '请求数为 0 或成本缺失，暂不计算每千请求毛利';

        var mTone = getFinMarginValTone(marginVal);
        var mCls = mTone === 'pos' ? 's2p-aq-fin-num-pos' : (mTone === 'neg' ? 's2p-aq-fin-num-neg' : (mTone === 'muted' ? 's2p-aq-fin-num-muted' : ''));
        var isLossRow = cap === 'full' && marginVal !== null && marginVal < -0.00005;

        return '<tr' + (isLossRow ? ' class="s2p-aq-fin-row-loss"' : '') + '>' +
          '<td>' + modelCellHtml + '</td>' +
          '<td class="s2p-aq-fin-num" title="' + escapeHtml(formatFinCommas(reqCnt, 0) + ' 次请求') + '">' + escapeHtml(formatCompactCount(reqCnt)) + '</td>' +
          '<td class="s2p-aq-fin-num" title="' + escapeHtml(actVal !== null ? ('实际收入: ' + formatFinUsd(actVal, { exact4: true })) : '—') + '">' + escapeHtml(formatFinUsd(actVal)) + '</td>' +
          '<td class="s2p-aq-fin-num" title="' + escapeHtml(costVal !== null ? ('上游成本: ' + formatFinUsd(costVal, { exact4: true })) : '—') + '">' + escapeHtml(formatFinUsd(costVal)) + '</td>' +
          '<td class="s2p-aq-fin-num ' + mCls + '" title="' + escapeHtml(marginVal !== null ? ('净毛利: ' + formatFinUsd(marginVal, { signed: true, exact4: true })) : '—') + '"><strong>' + escapeHtml(formatFinUsd(marginVal, { signed: true })) + '</strong></td>' +
          '<td class="s2p-aq-fin-num">' + renderFinPctChipHtml(pctVal, lowTh) + '</td>' +
          '<td class="s2p-aq-fin-num ' + per1kCls + '" title="' + escapeHtml(per1kTitle) + '"><strong>' + escapeHtml(formatFinUsd(per1k, { signed: true })) + '</strong></td>' +
        '</tr>';
      }).join('');

      var totAct = hasAnyAct ? sumAct : null;
      var totCost = (cap === 'full' && hasAnyCost) ? sumCost : null;
      var totMargin = (cap === 'full' && hasAnyMargin) ? sumMargin : null;
      var totPct = (totMargin !== null && totAct !== null && totAct > 0) ? (totMargin / totAct) * 100 : null;
      var totPer1k = (cap === 'full' && sumReqs > 0 && totMargin !== null) ? (totMargin / sumReqs) * 1000 : null;
      var totTone = getFinMarginValTone(totMargin);
      var totMCls = totTone === 'pos' ? 's2p-aq-fin-num-pos' : (totTone === 'neg' ? 's2p-aq-fin-num-neg' : (totTone === 'muted' ? 's2p-aq-fin-num-muted' : ''));
      var totPer1kTone = getFinMarginValTone(totPer1k);
      var totPer1kCls = totPer1kTone === 'pos' ? 's2p-aq-fin-num-pos' : (totPer1kTone === 'neg' ? 's2p-aq-fin-num-neg' : (totPer1kTone === 'muted' ? 's2p-aq-fin-num-muted' : ''));

      return '<div class="s2p-aq-fin-table-wrap" data-s2p-fin-view-panel="models">' +
        '<table class="s2p-aq-fin-table s2p-aq-fin-models-table">' +
          '<thead><tr>' +
            '<th class="s2p-aq-fin-m-name">模型</th>' +
            '<th class="s2p-aq-fin-m-req s2p-aq-fin-num">请求数</th>' +
            '<th class="s2p-aq-fin-m-act s2p-aq-fin-num">实际收入</th>' +
            '<th class="s2p-aq-fin-m-cost s2p-aq-fin-num">上游成本</th>' +
            '<th class="s2p-aq-fin-m-margin s2p-aq-fin-num">净毛利</th>' +
            '<th class="s2p-aq-fin-m-pct s2p-aq-fin-num">毛利率</th>' +
            '<th class="s2p-aq-fin-m-per1k s2p-aq-fin-num">每千请求毛利</th>' +
          '</tr></thead>' +
          '<tbody>' + rowsHtml + '</tbody>' +
          '<tfoot><tr>' +
            '<td>合计（' + escapeHtml(sorted.length) + ' 个模型）</td>' +
            '<td class="s2p-aq-fin-num">' + escapeHtml(formatCompactCount(sumReqs)) + '</td>' +
            '<td class="s2p-aq-fin-num">' + escapeHtml(formatFinUsd(totAct)) + '</td>' +
            '<td class="s2p-aq-fin-num">' + escapeHtml(formatFinUsd(totCost)) + '</td>' +
            '<td class="s2p-aq-fin-num ' + totMCls + '">' + escapeHtml(formatFinUsd(totMargin, { signed: true })) + '</td>' +
            '<td class="s2p-aq-fin-num">' + renderFinPctChipHtml(totPct, lowTh) + '</td>' +
            '<td class="s2p-aq-fin-num ' + totPer1kCls + '">' + escapeHtml(formatFinUsd(totPer1k, { signed: true })) + '</td>' +
          '</tr></tfoot>' +
        '</table>' +
      '</div>';
    }

    function getFinDailySearchCopy() {
      if (sched.finView === 'groups') {
        return { placeholder: '按分组名 / 平台过滤...', unit: '个分组' };
      }
      if (sched.finView === 'models') {
        return { placeholder: '按模型 ID 过滤...', unit: '个模型' };
      }
      return { placeholder: '按账号名 / 平台 / #ID 过滤...', unit: '个账号' };
    }

    function renderSchedSearchMetaHtml(tabKey, query, matchedCount, totalCount, unitLabel) {
      var hasQuery = String(query || '').trim().length > 0;
      if (!hasQuery) return '';
      var unit = unitLabel || '个账号';
      return '<button type="button" class="s2p-aq-search-clear" data-s2p-sched-search-clear="' + tabKey + '" title="清除过滤" aria-label="清除过滤">×</button>' +
        '<span class="s2p-aq-filter-badge" data-s2p-filter-badge="' + tabKey + '">' +
          '筛选命中 <strong>' + escapeHtml(matchedCount) + '</strong> / ' + escapeHtml(totalCount) + ' ' + escapeHtml(unit) +
          '<button type="button" class="s2p-aq-filter-reset" data-s2p-sched-search-clear="' + tabKey + '">重置</button>' +
        '</span>';
    }

    function renderSchedSearchBarHtml(tabKey, query, matchedCount, totalCount, placeholder, unitLabel) {
      var ph = placeholder || '按账号名 / 平台 / #ID 过滤...';
      return '<div class="s2p-aq-search-bar" data-s2p-sched-search-bar="' + tabKey + '">' +
        '<div class="s2p-aq-search-input-wrap">' +
          '<span class="s2p-aq-search-ico" aria-hidden="true">⌕</span>' +
          '<input type="text" class="s2p-aq-search-input" data-s2p-sched-search="' + tabKey + '" autocomplete="off" spellcheck="false" placeholder="' + escapeHtml(ph) + '" value="' + escapeHtml(query || '') + '" />' +
        '</div>' +
        '<div class="s2p-aq-search-meta" data-s2p-search-meta="' + tabKey + '">' +
          renderSchedSearchMetaHtml(tabKey, query, matchedCount, totalCount, unitLabel) +
        '</div>' +
      '</div>';
    }

    function renderSchedPanel() {
      if (!sched.open) return;
      var portal = ensurePortal();
      if (!sched.el || !sched.el.isConnected) {
        sched.el = document.createElement('div');
        sched.el.className = 's2p-aq-drawer-backdrop';
        sched.el.setAttribute('data-s2p-plugin', PLUGIN_ID);
        sched.el.addEventListener('click', onSchedPanelClick);
        sched.el.addEventListener('change', onSchedPanelChange);
        sched.el.addEventListener('input', onSchedPanelInput);
        sched.el.addEventListener('keydown', onSchedPanelKeyDown);
        sched.el.addEventListener('mouseover', onSchedPanelMouseOver);
        sched.el.addEventListener('mouseout', onSchedPanelMouseOut);
        sched.el.addEventListener('focusin', onSchedPanelFocusIn);
        sched.el.addEventListener('focusout', onSchedPanelFocusOut);
        sched.el.addEventListener('scroll', onSchedPanelScroll, true);
        portal.appendChild(sched.el);
      }

      // Preserve search focus, selection, and scroll positions across full panel re-renders
      var activeSearchTab = null;
      var selStart = null;
      var selEnd = null;
      var prevBodyScrollTop = 0;
      var prevTableScrollLeft = 0;
      try {
        var prevBodyEl = sched.el.querySelector('.s2p-aq-sched-body');
        if (prevBodyEl && typeof prevBodyEl.scrollTop === 'number') {
          prevBodyScrollTop = prevBodyEl.scrollTop;
        }
        var prevTableWrap = sched.el.querySelector('.s2p-aq-eval-table-wrap') || sched.el.querySelector('.s2p-aq-fin-table-wrap');
        if (prevTableWrap && typeof prevTableWrap.scrollLeft === 'number') {
          prevTableScrollLeft = prevTableWrap.scrollLeft;
        }
        var ae = document.activeElement;
        if (ae && sched.el.contains(ae) && typeof ae.getAttribute === 'function') {
          var st = ae.getAttribute('data-s2p-sched-search');
          if (st) {
            activeSearchTab = st;
            selStart = ae.selectionStart;
            selEnd = ae.selectionEnd;
          }
        }
      } catch (_) {}

      var tabBodyHtml = sched.tab === 'daily'
        ? renderSchedDailyTabHtml()
        : (sched.tab === 'audit'
          ? renderSchedAuditTabHtml()
          : (sched.tab === 'alerts' ? renderSchedAlertsTabHtml() : renderSchedOverviewTabHtml()));

      var failed24hBadge = (alerts.runtime && Number(alerts.runtime.failed_24h) > 0)
        ? '<span class="s2p-aq-alert-tab-badge">' + escapeHtml(alerts.runtime.failed_24h) + '</span>'
        : '';

      sched.el.innerHTML =
        '<div class="s2p-aq-sched-drawer" role="dialog" aria-label="智能调度与周期质量评估">' +
          '<div class="s2p-aq-drawer-header">' +
            '<div class="s2p-aq-drawer-head-top">' +
              '<div class="s2p-aq-drawer-title-wrap">' +
                '<div class="s2p-aq-drawer-title-row">' +
                  '<span class="s2p-aq-drawer-name">智能调度与周期质量评估</span>' +
                  '<span class="s2p-aq-sp-ver-badge">v' + escapeHtml(PLUGIN_VERSION) + '</span>' +
                  renderAlertDrawerHeaderPillHtml() +
                '</div>' +
                '<span class="s2p-aq-section-hint">只读遥测聚合 · 非线性优先级投影 · 日 / 周 / 月周期稳定性与变更审计回滚</span>' +
              '</div>' +
              '<button type="button" class="s2p-aq-close-btn" data-s2p-sched-close="1" aria-label="关闭">×</button>' +
            '</div>' +
          '</div>' +
          '<div class="s2p-aq-sched-tabs" role="tablist">' +
            '<button type="button" role="tab" aria-selected="' + (sched.tab === 'daily' ? 'true' : 'false') + '" aria-controls="s2p-aq-panel-daily" class="s2p-aq-sched-tab' + (sched.tab === 'daily' ? ' s2p-aq-active' : '') + '" data-s2p-sched-tab="daily">周期评估（日 / 周 / 月）</button>' +
            '<button type="button" role="tab" aria-selected="' + (sched.tab === 'overview' ? 'true' : 'false') + '" aria-controls="s2p-aq-panel-overview" class="s2p-aq-sched-tab' + (sched.tab === 'overview' ? ' s2p-aq-active' : '') + '" data-s2p-sched-tab="overview">实时动态评分与优先级调度</button>' +
            '<button type="button" role="tab" aria-selected="' + (sched.tab === 'audit' ? 'true' : 'false') + '" aria-controls="s2p-aq-panel-audit" class="s2p-aq-sched-tab' + (sched.tab === 'audit' ? ' s2p-aq-active' : '') + '" data-s2p-sched-tab="audit">变更审计与回滚</button>' +
            '<button type="button" role="tab" aria-selected="' + (sched.tab === 'alerts' ? 'true' : 'false') + '" aria-controls="s2p-aq-panel-alerts" class="s2p-aq-sched-tab' + (sched.tab === 'alerts' ? ' s2p-aq-active' : '') + '" data-s2p-sched-tab="alerts"><span>告警投递记录</span>' + failed24hBadge + '</button>' +
          '</div>' +
          '<div class="s2p-aq-sched-body">' + tabBodyHtml + '</div>' +
          renderGroupPinToastHtml() +
          '<div data-s2p-fin-toast-slot="1">' + renderFinToastHtml() + '</div>' +
        '</div>';

      try {
        if (prevBodyScrollTop > 0) {
          var nextBodyEl = sched.el.querySelector('.s2p-aq-sched-body');
          if (nextBodyEl) nextBodyEl.scrollTop = prevBodyScrollTop;
        }
        if (prevTableScrollLeft > 0) {
          var nextTableWrap = sched.el.querySelector('.s2p-aq-eval-table-wrap') || sched.el.querySelector('.s2p-aq-fin-table-wrap');
          if (nextTableWrap) nextTableWrap.scrollLeft = prevTableScrollLeft;
        }
      } catch (_) {}

      if (sched.tab === 'alerts') {
        try {
          var tabsBarEl = sched.el.querySelector('.s2p-aq-sched-tabs');
          if (tabsBarEl && tabsBarEl.scrollWidth > tabsBarEl.clientWidth) {
            tabsBarEl.scrollLeft = tabsBarEl.scrollWidth;
          }
        } catch (_) {}
      }

      if (activeSearchTab) {
        try {
          var nextInput = sched.el.querySelector('[data-s2p-sched-search="' + activeSearchTab + '"]');
          if (nextInput && typeof nextInput.focus === 'function') {
            nextInput.focus();
            if (selStart != null && typeof nextInput.setSelectionRange === 'function') {
              nextInput.setSelectionRange(selStart, selEnd != null ? selEnd : selStart);
            }
          }
        } catch (_) {}
      }
    }

    function updateSchedResultsInPlace(tabKey) {
      if (!sched.el) return;
      var resultsEl = sched.el.querySelector('[data-s2p-sched-results="' + tabKey + '"]');
      var metaEl = sched.el.querySelector('[data-s2p-search-meta="' + tabKey + '"]');
      if (!resultsEl) {
        renderSchedPanel();
        return;
      }
      if (tabKey === 'daily') {
        var isPeriod = sched.periodPreset !== 'single';
        var rep = isPeriod ? sched.periodData : sched.dailyData;
        if (!rep) return;
        hideFinTrendTip(false);
        var viewbarSlot = sched.el.querySelector('[data-s2p-fin-viewbar-slot="1"]');
        if (viewbarSlot) {
          viewbarSlot.innerHTML = renderFinViewbarHtml(rep);
        }
        var searchCopy = getFinDailySearchCopy();
        var searchInp = sched.el.querySelector('[data-s2p-sched-search="daily"]');
        if (searchInp && typeof searchInp.setAttribute === 'function') {
          searchInp.setAttribute('placeholder', searchCopy.placeholder);
        }
        var view = sched.finView || 'accounts';
        if (view === 'groups') {
          var allGroups = Array.isArray(rep.by_group) ? rep.by_group : [];
          var searchedGroups = allGroups.filter(function (g) { return matchesFinGroupSearch(g, sched.dailySearch); });
          if (metaEl) {
            metaEl.innerHTML = renderSchedSearchMetaHtml('daily', sched.dailySearch, searchedGroups.length, allGroups.length, searchCopy.unit);
          }
          resultsEl.innerHTML = renderFinGroupsViewHtml(rep, allGroups, searchedGroups);
        } else if (view === 'models') {
          var allModels = Array.isArray(rep.by_model) ? rep.by_model : [];
          var searchedModels = allModels.filter(function (m) { return matchesFinModelSearch(m, sched.dailySearch); });
          if (metaEl) {
            metaEl.innerHTML = renderSchedSearchMetaHtml('daily', sched.dailySearch, searchedModels.length, allModels.length, searchCopy.unit);
          }
          resultsEl.innerHTML = renderFinModelsViewHtml(rep, allModels, searchedModels);
        } else {
          var allAccounts = Array.isArray(rep.accounts) ? rep.accounts : [];
          var nameFiltered = allAccounts.filter(function (a) { return matchesAccountSearch(a, sched.dailySearch); });
          if (metaEl) {
            metaEl.innerHTML = renderSchedSearchMetaHtml('daily', sched.dailySearch, nameFiltered.length, allAccounts.length, searchCopy.unit);
          }
          resultsEl.innerHTML = renderSchedEvalResultsHtml(rep, isPeriod, allAccounts, nameFiltered);
        }
      } else if (tabKey === 'overview') {
        var ov = sched.overviewData;
        if (!ov) return;
        var fCtx = filterOverviewAccounts(ov);
        if (metaEl) {
          metaEl.innerHTML = renderSchedSearchMetaHtml('overview', sched.overviewSearch, fCtx.filteredAccs.length, fCtx.groupAccs.length);
        }
        var filterSlotEl = sched.el.querySelector('[data-s2p-grp-active-filter-slot="1"]');
        if (filterSlotEl) {
          filterSlotEl.innerHTML = renderActiveGroupFilterBarHtml(fCtx);
        }
        resultsEl.innerHTML = renderSchedOverviewResultsHtml(ov, fCtx.allAccs, fCtx.filteredAccs, fCtx);
      }
    }

    function renderPeriodPoolTrendStripHtml(dailyTrend, rep) {
      var days = Array.isArray(dailyTrend) ? dailyTrend : [];
      if (days.length === 0) return '';
      var cap = getFinOpsCapability(rep);

      var barsHtml = days.map(function (d) {
        var scoreVal = d.avg_daily_score != null && isFinite(Number(d.avg_daily_score)) ? Number(d.avg_daily_score) : null;
        var barH = scoreVal != null ? Math.max(5, Math.round((Math.max(0, Math.min(100, scoreVal)) / 100) * 42)) : 3;
        var barCol = scoreVal != null ? getScoreColor(scoreVal) : 'var(--s2p-border)';
        var shortDate = d.date ? String(d.date).slice(5) : '—';
        var exemptCnt = Number(d.exempt_error_count) || 0;
        var tipLines = [
          '日期: ' + (d.date || '—') + (d.is_partial_day ? ' (进行中)' : ''),
          '均分: ' + (scoreVal != null ? scoreVal.toFixed(1) : '—'),
          '请求数: ' + (d.total_requests || 0),
          '扣分错率: ' + formatRate(d.error_rate_pct, false),
          '已豁免错: ' + exemptCnt,
          'TTFT P95: ' + formatLatency(d.ttft_p95_ms),
          '活跃账号: ' + (d.active_accounts || 0)
        ];
        var dotHtml = '';
        if (cap === 'full') {
          var dAct = getFinActualCost(d);
          var dCost = getFinAccountCost(d);
          var dMargin = getFinGrossMargin(d);
          var dPct = getFinGrossMarginPct(d);
          tipLines.push('实收: ' + formatFinUsd(dAct));
          tipLines.push('成本: ' + formatFinUsd(dCost));
          tipLines.push('净毛利: ' + formatFinUsd(dMargin, { signed: true }));
          tipLines.push('毛利率: ' + formatFinPct(dPct));
          if ((dAct !== null && dAct > 0) || (dCost !== null && dCost > 0)) {
            var dTone = getFinMarginValTone(dMargin);
            var dDotCls = dTone === 'pos' ? 's2p-aq-fin-trend-dot-pos' : (dTone === 'neg' ? 's2p-aq-fin-trend-dot-neg' : 's2p-aq-fin-trend-dot-zero');
            dotHtml = '<span class="s2p-aq-fin-trend-dot ' + dDotCls + '" aria-hidden="true"></span>';
          }
        } else if (cap === 'actual_only') {
          tipLines.push('实收: ' + formatFinUsd(getFinActualCost(d)));
          tipLines.push('成本/毛利: 暂不可用');
        }
        var scoreLabel = scoreVal != null ? String(Math.round(scoreVal)) : '—';
        return '<button type="button" class="s2p-aq-trend-day' + (d.is_partial_day ? ' s2p-aq-trend-day-partial' : '') + '" data-s2p-jump-date="' + escapeHtml(d.date || '') + '" title="' + escapeHtml(tipLines.join(' | ')) + '">' +
          '<span class="s2p-aq-trend-score" style="color:' + barCol + '">' + escapeHtml(scoreLabel) + '</span>' +
          '<span class="s2p-aq-trend-bar-track"><span class="s2p-aq-trend-bar-fill" style="height:' + barH + 'px;background:' + barCol + '"></span></span>' +
          '<span class="s2p-aq-trend-date">' + escapeHtml(shortDate) + '</span>' +
          '<span class="s2p-aq-trend-reqs">' + escapeHtml(formatCompactCount(d.total_requests || 0)) + '</span>' +
          dotHtml +
        '</button>';
      }).join('');

      return '<div class="s2p-aq-trend-strip-box" data-s2p-pool-trend="1">' +
        '<div class="s2p-aq-trend-strip-head">' +
          '<span class="s2p-aq-trend-strip-title">按自然天聚合走势（共 ' + escapeHtml(days.length) + ' 天）</span>' +
          '<span class="s2p-aq-trend-strip-hint">悬停查看当日盈亏 · 点击任意日期柱跳转至单日详情</span>' +
        '</div>' +
        '<div class="s2p-aq-trend-bars">' + barsHtml + '</div>' +
      '</div>';
    }

    function formatTrendBadgeHtml(stab) {
      if (!stab) return '';
      var dir = stab.trend_direction || 'stable';
      var delta = stab.trend_delta != null && isFinite(Number(stab.trend_delta)) ? Number(stab.trend_delta) : null;
      var deltaStr = delta != null ? ((delta > 0 ? '+' : '') + delta.toFixed(1) + '分') : '';
      if (dir === 'improving') {
        return '<span class="s2p-aq-trend-badge s2p-aq-trend-up" title="' + escapeHtml('后半周期较前半周期改善 ' + deltaStr) + '">↑</span>';
      }
      if (dir === 'declining') {
        return '<span class="s2p-aq-trend-badge s2p-aq-trend-down" title="' + escapeHtml('后半周期较前半周期下滑 ' + deltaStr) + '">↓</span>';
      }
      return '<span class="s2p-aq-trend-badge s2p-aq-trend-flat" title="' + escapeHtml('周期走势平稳' + (deltaStr ? ' (' + deltaStr + ')' : '')) + '">→</span>';
    }

    function renderAccountDailySeriesSubrowHtml(a, cacheTh, finCap) {
      var series = Array.isArray(a.daily_series) ? a.daily_series : [];
      var stab = a.cross_day_stability || {};
      var showFinCol = finCap === 'full';
      var seriesColspan = showFinCol ? 10 : 9;
      var metaBits = [];
      if (stab.stability_score != null && isFinite(Number(stab.stability_score))) {
        metaBits.push('稳定分 ' + Number(stab.stability_score).toFixed(1));
      }
      if (stab.score_mean != null && isFinite(Number(stab.score_mean))) {
        metaBits.push('均分 ' + Number(stab.score_mean).toFixed(1) + (stab.score_stddev != null ? (' ± ' + Number(stab.score_stddev).toFixed(1)) : ''));
      }
      if (stab.best_day) {
        metaBits.push('最佳 ' + stab.best_day.slice(5) + (stab.best_day_score != null ? (' (' + Number(stab.best_day_score).toFixed(0) + ')') : ''));
      }
      if (stab.worst_day) {
        metaBits.push('最差 ' + stab.worst_day.slice(5) + (stab.worst_day_score != null ? (' (' + Number(stab.worst_day_score).toFixed(0) + ')') : ''));
      }

      var rowsHtml = series.length === 0
        ? '<tr><td colspan="' + seriesColspan + '" style="text-align:center;color:var(--s2p-text-muted);padding:10px">暂无逐日明细数据</td></tr>'
        : series.map(function (pt) {
            var dScore = pt.daily_score != null && isFinite(Number(pt.daily_score)) ? Number(pt.daily_score) : null;
            var dCol = getScoreColor(dScore);
            var dTier = getRechargeTierMeta(pt.tier);
            var exCnt = Number(pt.exempt_error_count) || 0;
            var cRate = pt.cache_hit_rate_pct != null && isFinite(Number(pt.cache_hit_rate_pct)) ? Number(pt.cache_hit_rate_pct) : null;
            var dTps = pt.tps_avg != null && isFinite(Number(pt.tps_avg)) ? Number(pt.tps_avg) : null;
            var dTpsTh = getTPSThresholds();
            var dTpsCls = dTps != null ? getTPSVisualTier(dTps, dTpsTh.min_samples, dTpsTh).valCls : 's2p-aq-val-muted';
            var err429Str = (pt.error_429_count || 0) > 0 ? (' · 429:' + pt.error_429_count) : '';
            var errCell = formatRate(pt.error_rate_pct, false) + err429Str;
            var gradeTag = pt.daily_grade ? (' <span class="s2p-aq-day-grade">' + escapeHtml(pt.daily_grade) + '</span>') : '';
            var cCls = cRate != null ? getCacheRateColorClassRaw(cRate, cacheTh.min_input_tokens, cacheTh) : 's2p-aq-val-muted';
            var finTdHtml = '';
            if (showFinCol) {
              var ptM = getFinGrossMargin(pt);
              var ptP = getFinGrossMarginPct(pt);
              var ptTone = getFinMarginValTone(ptM);
              var ptCls = ptTone === 'pos' ? 's2p-aq-fin-num-pos' : (ptTone === 'neg' ? 's2p-aq-fin-num-neg' : 's2p-aq-fin-num-muted');
              var ptTip = '实收 ' + formatFinUsd(getFinActualCost(pt), { exact4: true }) + ' · 成本 ' + formatFinUsd(getFinAccountCost(pt), { exact4: true });
              finTdHtml = '<td class="s2p-aq-num ' + ptCls + '" title="' + escapeHtml(ptTip) + '">' +
                escapeHtml(formatFinUsd(ptM, { signed: true })) +
                (ptP !== null ? (' <span class="s2p-aq-val-muted">(' + escapeHtml(formatFinPct(ptP)) + ')</span>') : '') +
              '</td>';
            }
            return '<tr>' +
              '<td><button type="button" class="s2p-aq-day-jump-btn" data-s2p-jump-date="' + escapeHtml(pt.date || '') + '" title="点击跳转至 ' + escapeHtml(pt.date || '') + ' 单日评估">' + escapeHtml(pt.date || '—') + ' →</button></td>' +
              '<td><strong style="color:' + dCol + '">' + escapeHtml(dScore != null ? dScore.toFixed(1) : '—') + '</strong>' + gradeTag + '</td>' +
              '<td class="s2p-aq-num">' + escapeHtml(String(pt.total_requests || 0)) + '</td>' +
              '<td class="s2p-aq-num">' + escapeHtml(errCell) + '</td>' +
              '<td class="s2p-aq-num">' + (exCnt > 0 ? '<span class="s2p-aq-exempt-inline">' + escapeHtml(exCnt) + '</span>' : '<span class="s2p-aq-val-muted">0</span>') + '</td>' +
              '<td class="s2p-aq-num">' + escapeHtml(formatLatency(pt.ttft_p95_ms)) + '</td>' +
              '<td class="s2p-aq-num ' + dTpsCls + '">' + escapeHtml(dTps != null ? dTps.toFixed(1) : '—') + '</td>' +
              '<td class="s2p-aq-num ' + cCls + '">' + escapeHtml(cRate != null ? (cRate.toFixed(1) + '%') : '—') + '</td>' +
              '<td><span class="s2p-aq-tier-badge ' + dTier.cls + '">' + escapeHtml(dTier.short) + '</span></td>' +
              finTdHtml +
            '</tr>';
          }).join('');

      return '<tr class="s2p-aq-period-subrow" data-s2p-period-subrow="' + escapeHtml(a.account_id) + '">' +
        '<td colspan="' + FIN_ACC_TABLE_COLSPAN + '">' +
          '<div class="s2p-aq-subrow-box">' +
            '<div class="s2p-aq-subrow-head">' +
              '<span class="s2p-aq-subrow-title">' + escapeHtml(a.name || ('账号 #' + a.account_id)) + ' · 逐日明细走势</span>' +
              (metaBits.length ? '<span class="s2p-aq-subrow-meta">' + escapeHtml(metaBits.join(' · ')) + '</span>' : '') +
            '</div>' +
            '<table class="s2p-aq-mini-table s2p-aq-series-table">' +
              '<thead><tr><th>日期</th><th>日分 / 等级</th><th class="s2p-aq-num">请求</th><th class="s2p-aq-num">扣分错率 / 429</th><th class="s2p-aq-num">已豁免错</th><th class="s2p-aq-num">TTFT P95</th><th class="s2p-aq-num">TPS</th><th class="s2p-aq-num">缓存率</th><th>当日建议</th>' + (showFinCol ? '<th class="s2p-aq-num">净毛利 / 毛利率</th>' : '') + '</tr></thead>' +
              '<tbody>' + rowsHtml + '</tbody>' +
            '</table>' +
          '</div>' +
        '</td>' +
      '</tr>';
    }

    function renderSchedEvalResultsHtml(rep, isPeriod, allAccounts, nameFiltered) {
      var hasNameFilter = String(sched.dailySearch || '').trim().length > 0;
      var opsEnabled = !rep.data_completeness || rep.data_completeness.ops_monitoring_enabled !== false;
      var computed = hasNameFilter ? computeFilteredEvalStats(nameFiltered, isPeriod, opsEnabled) : null;
      var ps = rep.pool_summary || {};
      var tc = hasNameFilter ? computed.tier_counts : (ps.tier_counts || {});

      var avgScore = hasNameFilter ? computed.avg_score : (isPeriod ? ps.avg_period_score : ps.avg_daily_score);
      var totalReqs = hasNameFilter ? computed.total_requests : (ps.total_requests || 0);
      var totalErrors = hasNameFilter ? computed.total_errors : (ps.total_errors || 0);
      var totalExempt = hasNameFilter
        ? computed.total_exempt_errors
        : (Number(ps.total_exempt_errors != null ? ps.total_exempt_errors : ps.exempt_error_count) || 0);
      var activeUsage = hasNameFilter ? computed.active_accounts_with_usage : (ps.active_accounts_with_usage || 0);
      var totalAccs = hasNameFilter ? computed.total_accounts : (ps.total_accounts || allAccounts.length);
      var successRate = hasNameFilter ? computed.overall_success_rate_pct : ps.overall_success_rate_pct;
      var errRate = !opsEnabled
        ? null
        : (hasNameFilter
            ? computed.overall_error_rate_pct
            : (ps.overall_error_rate_pct != null ? ps.overall_error_rate_pct : (totalReqs > 0 ? (totalErrors * 100 / totalReqs) : null)));

      var dailyCacheTh = getCacheThresholds();
      var poolCacheTot = hasNameFilter ? computed.total_cache_input_tokens : (Number(ps.total_cache_input_tokens) || 0);
      var poolCacheRead = hasNameFilter ? computed.total_cache_read_tokens : (Number(ps.total_cache_read_tokens) || 0);
      var poolCacheRate = hasNameFilter ? computed.overall_cache_hit_rate_pct : ps.overall_cache_hit_rate_pct;
      var hasPoolCache = poolCacheTot > 0 && poolCacheRate != null && isFinite(Number(poolCacheRate));
      var poolCacheCls = getCacheRateColorClassRaw(poolCacheRate, poolCacheTot, dailyCacheTh);
      var poolCacheVal = hasPoolCache ? (Number(poolCacheRate).toFixed(1) + '%') : '—';
      var poolCacheSub = hasPoolCache
        ? ('读 ' + formatCompactTokens(poolCacheRead) + ' / 总 ' + formatCompactTokens(poolCacheTot))
        : (isPeriod ? '周期内无缓存数据' : '当日无缓存数据');

      var scoreLabel = isPeriod ? (hasNameFilter ? '筛选周期均分' : '周期均分') : (hasNameFilter ? '筛选日均分' : '日均综合分');
      var scoreSub = isPeriod
        ? ((rep.start_date && rep.end_date) ? (rep.start_date.slice(5) + ' ~ ' + rep.end_date.slice(5) + ' (' + (rep.days_count || (rep.daily_trend ? rep.daily_trend.length : 0)) + '天)') : '多日聚合评估')
        : (rep.is_finalized ? '已固化快照' : (rep.is_partial_day ? '当日实时进行中' : '最新评估'));

      var errSubText = !opsEnabled
        ? 'Ops 监控未开（错误率暂缺）'
        : ('扣分错 ' + totalErrors + ' (' + formatRate(errRate, false) + ')' +
            (totalExempt > 0 ? (' · 已豁免 ' + totalExempt) : ''));

      var kpiHtml =
        '<div class="s2p-aq-kpi-strip" data-s2p-eval-kpis="1">' +
          '<div class="s2p-aq-kpi-mini"><span class="s2p-aq-kpi-mini-k">' + escapeHtml(scoreLabel) + '</span><span class="s2p-aq-kpi-mini-v">' +
            escapeHtml(avgScore != null ? Number(avgScore).toFixed(1) : '—') + '</span><span class="s2p-aq-kpi-mini-sub">' +
            escapeHtml(scoreSub) + '</span></div>' +
          '<div class="s2p-aq-kpi-mini"><span class="s2p-aq-kpi-mini-k">可用率 / 扣分错率</span><span class="s2p-aq-kpi-mini-v">' +
            escapeHtml(formatRate(successRate, true)) + '</span><span class="s2p-aq-kpi-mini-sub" title="' + escapeHtml(totalExempt > 0 ? ('已自动豁免 ' + totalExempt + ' 条非上游错误，不计入扣分错率') : '') + '">' + escapeHtml(errSubText) + '</span></div>' +
          '<div class="s2p-aq-kpi-mini"><span class="s2p-aq-kpi-mini-k">' + (isPeriod ? '周期总请求' : '当日总请求') + '</span><span class="s2p-aq-kpi-mini-v">' +
            escapeHtml(String(totalReqs)) + '</span><span class="s2p-aq-kpi-mini-sub">有流量账号 ' + activeUsage + '/' + totalAccs + '</span></div>' +
          '<div class="s2p-aq-kpi-mini"><span class="s2p-aq-kpi-mini-k">' + (hasNameFilter ? '筛选缓存命中率' : '全池缓存命中率') + '</span><span class="s2p-aq-kpi-mini-v ' + poolCacheCls + '">' +
            escapeHtml(poolCacheVal) + '</span><span class="s2p-aq-kpi-mini-sub">' + escapeHtml(poolCacheSub) + '</span></div>' +
        '</div>';

      // 6 clickable tier filter pills (linked to name-filtered set!)
      var tierOrder = [
        { k: 'all', l: '全部', cnt: nameFiltered.length, cls: 's2p-aq-tier-insuff' },
        { k: 'strong_topup', l: '强烈推荐加仓', cnt: tc.strong_topup || 0, cls: 's2p-aq-tier-strong' },
        { k: 'maintain', l: '正常维持', cnt: tc.maintain || 0, cls: 's2p-aq-tier-maintain' },
        { k: 'reduce_observe', l: '降额观察', cnt: tc.reduce_observe || 0, cls: 's2p-aq-tier-observe' },
        { k: 'stop_topup', l: '建议停充', cnt: tc.stop_topup || 0, cls: 's2p-aq-tier-stop' },
        { k: 'insufficient_data', l: '样本不足', cnt: tc.insufficient_data || 0, cls: 's2p-aq-tier-insuff' }
      ];
      var pillsHtml = '<div class="s2p-aq-tier-filters" data-s2p-tier-filters="1">' +
        tierOrder.map(function (t) {
          var active = sched.dailyTierFilter === t.k ? ' s2p-aq-pill-active' : '';
          return '<button type="button" class="s2p-aq-tier-badge s2p-aq-tier-pill ' + t.cls + active + '" data-s2p-daily-tier="' + t.k + '">' +
            escapeHtml(t.l + ' ' + t.cnt) +
          '</button>';
        }).join('') +
      '</div>';

      // Strip: single-day shows 4-period pool stability strip; multi-day shows Pool Daily Trend Strip
      var middleStripHtml = '';
      if (isPeriod) {
        middleStripHtml = renderPeriodPoolTrendStripHtml(rep.daily_trend, rep);
      } else {
        var periods = Array.isArray(rep.period_summary) ? rep.period_summary : [];
        if (periods.length > 0) {
          middleStripHtml = '<div class="s2p-aq-period-strip">' + periods.map(function (p) {
            var pScore = p.period_score != null ? Number(p.period_score).toFixed(0) + '分' : '—';
            var pCol = getScoreColor(p.period_score);
            return '<div class="s2p-aq-period-card">' +
              '<div class="s2p-aq-period-card-top"><span>' + escapeHtml(p.label || p.period) + '</span><span style="color:' + pCol + '">' + escapeHtml(pScore) + '</span></div>' +
              '<div class="s2p-aq-period-card-sub">请求 ' + (p.total_requests || 0) + ' · 错率 ' + escapeHtml(formatRate(p.error_rate_pct, false)) + '</div>' +
            '</div>';
          }).join('') + '</div>';
        }
      }

      var finCap = getFinOpsCapability(rep);
      var finLowTh = getFinLowMarginThreshold(rep);

      var filtered = nameFiltered.filter(function (a) {
        if (sched.dailyTierFilter !== 'all') {
          if (!a.recharge_recommendation || a.recharge_recommendation.tier !== sched.dailyTierFilter) return false;
        }
        if (sched.finRiskOnly && finCap === 'full') {
          var t = (a && a.totals) || {};
          var gm = resolveAccountFinGuardrail(a);
          if (!isFinRowRisk(getFinGrossMargin(t), getFinGrossMarginPct(t), finCap, finLowTh, gm)) return false;
        }
        return true;
      });

      var accSortBy = (sched.finSortBy && sched.finSortBy.accounts) || 'score';
      var accSortDir = (sched.finSortDir && sched.finSortDir.accounts) || 'desc';
      if (accSortBy !== 'score' || accSortDir !== 'desc') {
        filtered = sortFinAccounts(filtered, accSortBy, accSortDir, isPeriod, finCap);
      }

      var rowsHtml = filtered.length === 0
        ? '<tr><td colspan="' + FIN_ACC_TABLE_COLSPAN + '" style="text-align:center;padding:24px;color:var(--s2p-text-muted)">当前筛选条件下无账号记录' +
            ((sched.finRiskOnly || sched.dailySearch || sched.dailyTierFilter !== 'all')
              ? ' <button type="button" class="s2p-aq-fin-reset-btn" style="margin-left:8px;margin-top:0" data-s2p-fin-reset-filters="1">重置筛选</button>'
              : '') +
          '</td></tr>'
        : filtered.map(function (a) {
            var rec = a.recharge_recommendation || {};
            var tierMeta = getRechargeTierMeta(rec.tier);
            var tot = a.totals || {};
            var attr = a.anomaly_attribution || {};
            var rankText = a.rank_overall != null
              ? ('#' + a.rank_overall + (a.rank_in_platform != null ? (' · 同平台 #' + a.rank_in_platform) : ''))
              : '未排名';
            var scoreVal = isPeriod ? a.period_score : a.daily_score;
            var scoreText = scoreVal != null ? Number(scoreVal).toFixed(1) : '—';
            var scoreCol = getScoreColor(scoreVal);

            var reasonsTip = Array.isArray(rec.reasons) && rec.reasons.length > 0
              ? rec.reasons.join('；')
              : (attr.summary || '');

            // R4 FinOps account money cell, guardrail, & financial attribution
            var actVal = finCap !== 'unavailable' ? getFinActualCost(tot) : null;
            var costVal = finCap === 'full' ? getFinAccountCost(tot) : null;
            var marginVal = finCap === 'full' ? getFinGrossMargin(tot) : null;
            var pctVal = finCap === 'full' ? getFinGrossMarginPct(tot) : null;
            var guardMeta = finCap === 'full' ? resolveAccountFinGuardrail(a) : null;
            var isLossRow = finCap === 'full' && (
              (marginVal !== null && marginVal < -0.00005) ||
              (guardMeta && guardMeta.isLoss)
            );

            var moneyPairTitle = (actVal !== null ? ('实收: ' + formatFinUsd(actVal, { exact4: true })) : '实收: —') +
              ' | ' + (costVal !== null ? ('成本: ' + formatFinUsd(costVal, { exact4: true })) : '成本: —');
            var marginTone = getFinMarginValTone(marginVal);
            var marginNumCls = marginTone === 'pos' ? 's2p-aq-fin-num-pos' : (marginTone === 'neg' ? 's2p-aq-fin-num-neg' : (marginTone === 'muted' ? 's2p-aq-fin-num-muted' : ''));
            var moneyCellHtml =
              '<div class="s2p-aq-fin-cell" data-s2p-fin-acc-money="' + escapeHtml(a.account_id) + '">' +
                '<div class="s2p-aq-fin-cell-pair" title="' + escapeHtml(moneyPairTitle) + '">实 ' + escapeHtml(formatFinUsd(actVal)) + ' / 本 ' + escapeHtml(formatFinUsd(costVal)) + '</div>' +
                '<div class="s2p-aq-fin-cell-margin">' +
                  '<span class="' + marginNumCls + '" title="' + escapeHtml(marginVal !== null ? ('净毛利: ' + formatFinUsd(marginVal, { signed: true, exact4: true })) : '净毛利暂不可用') + '">' + escapeHtml(formatFinUsd(marginVal, { signed: true })) + '</span>' +
                  renderFinPctChipHtml(pctVal, finLowTh) +
                '</div>' +
              '</div>';

            var finReason = (finCap === 'full' && (rec.tier_changed_by_finops || guardMeta))
              ? extractAccountFinReason(a, guardMeta)
              : '';
            var attrCellHtml = '';
            if (finReason) {
              var tagCls = guardMeta ? guardMeta.tagCls : '';
              var techSummary = attr.summary || '';
              attrCellHtml =
                '<div class="s2p-aq-fin-attr-wrap">' +
                  '<div class="s2p-aq-fin-attr-row" title="' + escapeHtml(finReason) + '">' +
                    '<span class="s2p-aq-fin-attr-tag' + tagCls + '">财务</span>' +
                    '<span class="s2p-aq-fin-attr-msg" title="' + escapeHtml(finReason) + '">' + escapeHtml(finReason) + '</span>' +
                  '</div>' +
                  (techSummary ? '<div class="s2p-aq-fin-attr-tech-one" title="' + escapeHtml(techSummary) + '">' + escapeHtml(techSummary) + '</div>' : '') +
                '</div>';
            } else {
              attrCellHtml = '<div class="s2p-aq-attr-text" title="' + escapeHtml(attr.summary || '') + '">' + escapeHtml(attr.summary || '运行稳定') + '</div>';
            }

            var guardBadgeHtml = guardMeta
              ? '<span class="s2p-aq-fin-guard-badge ' + guardMeta.cls + '" data-s2p-fin-guard="' + escapeHtml(guardMeta.key) + '" title="' + escapeHtml(finReason || reasonsTip || guardMeta.label) + '">' +
                  '<span class="s2p-aq-fin-guard-dot" aria-hidden="true"></span>' +
                  escapeHtml(guardMeta.label) +
                '</span>'
              : '';
            var tierShiftHtml = '';
            if (rec.tier_changed_by_finops && rec.base_quality_tier && rec.base_quality_tier !== rec.tier) {
              var baseTierMeta = getRechargeTierMeta(rec.base_quality_tier);
              var baseShortLabel = rec.base_quality_tier === 'strong_topup' ? '强加仓' : baseTierMeta.short;
              var shiftTip = '财务护栏降档：原质量建议「' + baseTierMeta.label + '」→ 当前「' + (rec.label || tierMeta.label) + '」';
              tierShiftHtml = '<span class="s2p-aq-fin-tier-shift" title="' + escapeHtml(shiftTip) + '">原: ' + escapeHtml(baseShortLabel) + ' →</span>';
            }

            var dTot = Number(tot.cache_total_input_tokens) || 0;
            var dRead = Number(tot.cache_read_tokens) || 0;
            var dCreate = Number(tot.cache_creation_tokens) || 0;
            var dUncached = Number(tot.input_tokens) || Math.max(0, dTot - dRead - dCreate);
            var hasDElig = tot.cache_eligible_hit_rate_pct != null && isFinite(Number(tot.cache_eligible_hit_rate_pct));
            var hasDTotRate = dTot > 0 && tot.cache_hit_rate_pct != null && isFinite(Number(tot.cache_hit_rate_pct));
            var dDisplayRate = hasDElig ? Number(tot.cache_eligible_hit_rate_pct) : (hasDTotRate ? Number(tot.cache_hit_rate_pct) : null);
            var dColorVol = hasDElig && (Number(tot.cache_eligible_input_tokens) || 0) > 0 ? Number(tot.cache_eligible_input_tokens) : dTot;
            var dCacheInline = '';
            if (dDisplayRate !== null && dTot > 0) {
              var dCacheCls = getCacheRateColorClassRaw(dDisplayRate, dColorVol, dailyCacheTh);
              var dTipParts = [];
              if (hasDElig) dTipParts.push('可缓存口径 (评分基准) ' + Number(tot.cache_eligible_hit_rate_pct).toFixed(1) + '%');
              if (hasDTotRate) dTipParts.push('全量口径 ' + Number(tot.cache_hit_rate_pct).toFixed(1) + '%');
              dTipParts.push('读 ' + formatCompactTokens(dRead) + ' / 写 ' + formatCompactTokens(dCreate) + ' / 未命中 ' + formatCompactTokens(dUncached) + ' (总 ' + formatCompactTokens(dTot) + '，分母含写缓存)');
              var dScopeTag = hasDElig ? '可缓存 ' : '缓存 ';
              dCacheInline = ' · <span class="' + dCacheCls + '" style="font-weight:600" title="' + escapeHtml(dTipParts.join(' · ')) + '">' + dScopeTag + escapeHtml(dDisplayRate.toFixed(1) + '%') + '</span>';
            }

            var dTpsInline = '';
            var dTpsN = Number(tot.tps_sample_count) || 0;
            var dTpsVal = tot.tps_effective != null ? tot.tps_effective : tot.tps_avg;
            var dTpsPen = Number(tot.tps_penalty) || 0;
            if (dTpsN > 0 && dTpsVal != null && isFinite(Number(dTpsVal))) {
              var dTpsThRow = getTPSThresholds();
              var dTpsTierRow = getTPSVisualTier(dTpsVal, dTpsN, dTpsThRow);
              var dTpsTip = '输出速度 ' + formatTPS(dTpsVal) + ' · P50 ' + formatTPS(tot.tps_p50, false) + ' · 均值 ' + formatTPS(tot.tps_avg, false) + ' · ' + dTpsN + '样本' +
                (dTpsPen > 0 ? (' · 低速扣分 -' + dTpsPen.toFixed(1) + ' 分（<25 阻断加仓，<18 触发降额观察）') : '');
              var dTpsPenTag = dTpsPen > 0
                ? '<span class="s2p-aq-tps-pen-tag" title="' + escapeHtml(dTpsTip) + '">-' + escapeHtml(dTpsPen.toFixed(1)) + '分</span>'
                : '';
              dTpsInline = ' · <span class="' + dTpsTierRow.valCls + '" style="font-weight:600" title="' + escapeHtml(dTpsTip) + '">TPS ' + escapeHtml(Number(dTpsVal).toFixed(1)) + '</span>' + dTpsPenTag;
            }

            var dModelRatioInline = '';
            if (tot.model_ttft_ratio != null && isFinite(Number(tot.model_ttft_ratio)) && Number(tot.model_ttft_ratio) > 0) {
              var mRatioVal = Number(tot.model_ttft_ratio);
              var mRatioCls = mRatioVal > 1.35 ? 's2p-aq-model-ratio-slow' : 's2p-aq-model-ratio-ok';
              var mRatioTip = '同模型 TTFT 相对比值 ' + mRatioVal.toFixed(2) + 'x（≤1.35x 满足强加仓标准，自动消除思考模型绝对耗时偏置）';
              dModelRatioInline = ' <span class="s2p-aq-model-ratio-tag ' + mRatioCls + '" title="' + escapeHtml(mRatioTip) + '">' + escapeHtml(mRatioVal.toFixed(2) + 'x') + '</span>';
            }
            var dTtftPen = Number(tot.ttft_penalty) || 0;
            if (dTtftPen > 0) {
              var dTtftPenTip = '首字 TTFT 均值 ' + formatLatency(tot.ttft_avg_ms) + ' 超过 10s 红线，已强制扣分 -' + dTtftPen.toFixed(1) + ' 分并阻断强烈加仓';
              dModelRatioInline += ' <span class="s2p-aq-tps-pen-tag" title="' + escapeHtml(dTtftPenTip) + '">TTFT -' + escapeHtml(dTtftPen.toFixed(1)) + '分</span>';
            }

            var exemptCnt = Number(tot.exempt_error_count) || 0;
            var exemptInlineHtml = exemptCnt > 0
              ? ' <span class="s2p-aq-exempt-inline" title="' + escapeHtml('已豁免 ' + exemptCnt + ' 条非上游错误，不计入扣分错率') + '">已豁免 ' + escapeHtml(exemptCnt) + '</span>'
              : '';

            var metricsHtml = '';
            var col4Html = '';
            var expandBtnHtml = '';
            var subrowHtml = '';

            if (isPeriod) {
              var errParts = ['扣分错 ' + formatRate(tot.error_rate_pct, false)];
              if (tot.rate_429_pct != null && Number(tot.rate_429_pct) > 0) {
                errParts.push('429 ' + formatRate(tot.rate_429_pct, false));
              }
              if (tot.hard_error_rate_pct != null && Number(tot.hard_error_rate_pct) > 0) {
                errParts.push('硬错 ' + formatRate(tot.hard_error_rate_pct, false));
              }
              metricsHtml =
                '<div class="s2p-aq-metrics-line">' + escapeHtml(errParts.join(' · ')) + exemptInlineHtml + '</div>' +
                '<div style="color:var(--s2p-text-muted);font-size:10.5px">TTFT ' + escapeHtml(formatLatency(tot.ttft_p95_ms)) + dModelRatioInline + ' · ' + (tot.total_requests || 0) + '次' + dTpsInline + dCacheInline + '</div>';

              var stab = a.cross_day_stability || {};
              var totDays = stab.total_days || (Array.isArray(a.daily_series) ? a.daily_series.length : 0);
              var actDays = stab.active_days || 0;
              var ratioRaw = stab.healthy_day_ratio != null && isFinite(Number(stab.healthy_day_ratio)) ? Number(stab.healthy_day_ratio) : 0;
              var passPct = ratioRaw <= 1 ? Math.round(ratioRaw * 100) : Math.round(ratioRaw);
              var seriesArr = Array.isArray(a.daily_series) ? a.daily_series : [];
              var sparkBars = seriesArr.map(function (pt) {
                var sc = pt.daily_score != null && isFinite(Number(pt.daily_score)) ? Number(pt.daily_score) : null;
                var h = sc != null ? Math.max(4, Math.round((Math.max(0, Math.min(100, sc)) / 100) * 18)) : 3;
                var col = sc != null ? getScoreColor(sc) : 'var(--s2p-border)';
                var tip = (pt.date || '') + ': ' + (sc != null ? sc.toFixed(0) + '分' : '无样本') +
                  ' (请求 ' + (pt.total_requests || 0) + ', 扣分错率 ' + formatRate(pt.error_rate_pct, false) +
                  ((pt.exempt_error_count || 0) > 0 ? (', 已豁免 ' + pt.exempt_error_count) : '') + ')';
                return '<span class="s2p-aq-spark-bar" style="height:' + h + 'px;background:' + col + '" title="' + escapeHtml(tip) + '"></span>';
              }).join('');

              col4Html =
                '<div class="s2p-aq-stab-cell">' +
                  '<div class="s2p-aq-stab-top">' +
                    '<span>活跃' + escapeHtml(actDays + '/' + totDays) + '天 · 达标' + escapeHtml(passPct) + '%</span>' +
                    formatTrendBadgeHtml(stab) +
                  '</div>' +
                  '<div class="s2p-aq-spark-bars">' + (sparkBars || '—') + '</div>' +
                '</div>';

              var isExpanded = !!sched.periodExpandedIds[String(a.account_id)];
              expandBtnHtml = '<button type="button" class="s2p-aq-expand-btn' + (isExpanded ? ' s2p-aq-expanded' : '') + '" data-s2p-period-expand="' + escapeHtml(a.account_id) + '" aria-expanded="' + (isExpanded ? 'true' : 'false') + '" title="' + (isExpanded ? '收起逐日明细' : '展开逐日明细走势') + '">' + (isExpanded ? '▾' : '▸') + '</button>';
              if (isExpanded) {
                subrowHtml = renderAccountDailySeriesSubrowHtml(a, dailyCacheTh, finCap);
              }
            } else {
              metricsHtml =
                '<div>TTFT ' + escapeHtml(formatLatency(tot.ttft_p95_ms)) + dModelRatioInline + ' · 测速 ' + escapeHtml(formatLatency(tot.latency_ms_p95 != null ? tot.latency_ms_p95 : tot.latency_ms_avg)) + '</div>' +
                '<div style="color:var(--s2p-text-muted);font-size:10.5px">扣分错 ' + escapeHtml(formatRate(tot.error_rate_pct, false)) + ' · 可用 ' + escapeHtml(formatRate(tot.availability_pct, false)) + ' (' + (tot.total_requests || 0) + '次)' + dTpsInline + dCacheInline + exemptInlineHtml + '</div>';

              var accPeriods = Array.isArray(a.periods) ? a.periods : [];
              var miniBars = accPeriods.map(function (p) {
                var h = p.period_score != null ? Math.max(4, Math.round((Number(p.period_score) / 100) * 18)) : 3;
                var col = p.period_score != null ? getScoreColor(p.period_score) : 'var(--s2p-border)';
                var tip = (p.label || p.period) + ': ' + (p.period_score != null ? Number(p.period_score).toFixed(0) + '分' : '无样本') +
                  ' (请求 ' + (p.total_requests || 0) + ', 错率 ' + formatRate(p.error_rate_pct, false) + ')';
                return '<span class="s2p-aq-period-bar" style="height:' + h + 'px;background:' + col + '" title="' + escapeHtml(tip) + '"></span>';
              }).join('');
              col4Html = '<div class="s2p-aq-period-bars" title="4 时段稳定性：凌晨/上午/下午高峰/晚间高峰">' + (miniBars || '—') + '</div>';
            }

            var isDeletedAcc = !!(a.is_deleted || a.status === 'deleted');
            var deletedTagHtml = isDeletedAcc
              ? ' <span class="s2p-aq-chip s2p-aq-chip-other" title="该账号已软删除，历史流量计入全池对账，不参与充值推荐">已删除</span>'
              : '';
            var accNameElHtml = isDeletedAcc
              ? '<span class="s2p-aq-acc-name-deleted" style="font-weight:600;color:var(--s2p-text-muted);cursor:default" title="该账号已软删除，无法查看实时详情">' + escapeHtml(a.name || ('账号 #' + a.account_id)) + '</span>'
              : '<button type="button" class="s2p-aq-acc-link" data-s2p-sched-open-detail="' + escapeHtml(a.account_id) + '" title="' + escapeHtml(a.name || ('#' + a.account_id)) + '">' + escapeHtml(a.name || ('账号 #' + a.account_id)) + '</button>';
            return '<tr' + (isLossRow ? ' class="s2p-aq-fin-row-loss"' : '') + '>' +
              '<td>' +
                '<div class="s2p-aq-acc-cell-row">' +
                  expandBtnHtml +
                  '<div class="s2p-aq-acc-cell-info">' +
                    accNameElHtml +
                    '<div style="font-size:10.5px;color:var(--s2p-text-muted)">#' + escapeHtml(a.account_id) + ' · ' + escapeHtml(a.platform || '') + deletedTagHtml + '</div>' +
                  '</div>' +
                '</div>' +
              '</td>' +
              '<td class="s2p-aq-fin-td-score">' +
                '<div style="font-weight:700;font-size:13px;color:' + scoreCol + '">' + escapeHtml(scoreText) + '</div>' +
                '<div style="font-size:10.5px;color:var(--s2p-text-muted)">' + escapeHtml(rankText) + '</div>' +
              '</td>' +
              '<td>' + moneyCellHtml + '</td>' +
              '<td>' + metricsHtml + '</td>' +
              '<td>' + col4Html + '</td>' +
              '<td>' + attrCellHtml + '</td>' +
              '<td>' +
                '<div class="s2p-aq-fin-decision-stack">' +
                  '<span class="s2p-aq-tier-badge ' + tierMeta.cls + '" title="' + escapeHtml(reasonsTip) + '">' + escapeHtml(rec.label || tierMeta.label) + '</span>' +
                  guardBadgeHtml +
                  tierShiftHtml +
                '</div>' +
              '</td>' +
            '</tr>' + subrowHtml;
          }).join('');

      var thCol2 = isPeriod ? '评分 / 排名' : '日分 / 排名';
      var thCol4 = isPeriod ? '跨天走势' : '4时段';

      return kpiHtml + pillsHtml + middleStripHtml +
        '<div class="s2p-aq-eval-table-wrap" data-s2p-fin-view-panel="accounts">' +
          '<table class="s2p-aq-eval-table s2p-aq-fin-acc-table">' +
            '<thead><tr>' +
              '<th class="s2p-aq-fin-col-acc">账号 / 平台</th>' +
              '<th class="s2p-aq-fin-col-score">' + thCol2 + '</th>' +
              '<th class="s2p-aq-fin-col-money">实际 / 成本 &amp; 毛利</th>' +
              '<th class="s2p-aq-fin-col-metrics">核心指标</th>' +
              '<th class="s2p-aq-fin-col-trend">' + thCol4 + '</th>' +
              '<th class="s2p-aq-fin-col-attr">异常 / 财务归因</th>' +
              '<th class="s2p-aq-fin-col-decision">充值决策 / 护栏</th>' +
            '</tr></thead>' +
            '<tbody>' + rowsHtml + '</tbody>' +
          '</table>' +
        '</div>';
    }

    function renderSchedDailyTabHtml() {
      var isPeriod = sched.periodPreset !== 'single';
      var rep = isPeriod ? sched.periodData : sched.dailyData;
      var isLoading = isPeriod ? sched.periodLoading : sched.dailyLoading;
      var errMsg = isPeriod ? sched.periodError : sched.dailyError;
      var curDate = sched.dailyDate || (!isPeriod && rep && rep.date) || '';

      var exemptPolicyOn = !(state.config && state.config.scoring && state.config.scoring.reliability && state.config.scoring.reliability.exempt_non_upstream === false);
      var exemptScopeNote = exemptPolicyOn ? '已自动豁免非上游错误' : '当前已关闭非上游错误豁免';
      var scopeBannerHtml =
        '<div class="s2p-aq-daily-scope-banner">' +
          '<span class="s2p-aq-daily-scope-ico">🛡</span>' +
          '<span>' + (isPeriod
            ? '周期评估口径：独立全维风控基准 · 逐日聚合与跨天稳定度（不受实时调度维度开关影响，' + exemptScopeNote + '）'
            : '日评口径：独立全维风控基准（不受实时调度维度开关影响，' + exemptScopeNote + '）') + '</span>' +
        '</div>';

      var presetBtnsHtml = PERIOD_PRESETS.map(function (p) {
        var active = sched.periodPreset === p.key ? ' s2p-aq-active' : '';
        return '<button type="button" class="s2p-aq-seg-btn' + active + '" data-s2p-period-preset="' + p.key + '">' + escapeHtml(p.label) + '</button>';
      }).join('');

      var presetBarHtml =
        '<div class="s2p-aq-period-preset-bar">' +
          '<div class="s2p-aq-seg" role="group" aria-label="评估周期">' + presetBtnsHtml + '</div>' +
          '<button type="button" class="s2p-aq-btn" data-s2p-daily-refresh="1"' + (isLoading ? ' disabled' : '') + '>' +
            '<span class="' + (isLoading ? 's2p-aq-spin' : '') + '">↻</span><span>重新计算</span>' +
          '</button>' +
        '</div>';

      var tzTagHtml = rep && rep.timezone
        ? '<span class="s2p-aq-drawer-meta-tag" title="统计时区">' + escapeHtml(rep.timezone) + '</span>'
        : '';

      var dateControlHtml = '';
      if (!isPeriod) {
        var dateChipsHtml = (sched.dailyDates || []).slice(0, 5).map(function (d) {
          var active = d.date === curDate ? ' s2p-aq-active' : '';
          return '<button type="button" class="s2p-aq-preset-chip' + active + '" data-s2p-daily-date-chip="' + escapeHtml(d.date) + '">' +
            escapeHtml(d.date.slice(5)) + (d.is_finalized ? '' : '·实时') +
          '</button>';
        }).join('');
        dateControlHtml =
          '<div class="s2p-aq-date-bar">' +
            '<div class="s2p-aq-date-left">' +
              '<input type="date" class="s2p-aq-date-input" data-s2p-daily-date-input="1" value="' + escapeHtml(curDate) + '" />' +
              dateChipsHtml +
              tzTagHtml +
            '</div>' +
          '</div>';
      } else if (sched.periodPreset === 'custom') {
        dateControlHtml =
          '<div class="s2p-aq-date-bar">' +
            '<div class="s2p-aq-date-left">' +
              '<input type="date" class="s2p-aq-date-input" data-s2p-period-start-input="1" value="' + escapeHtml(sched.periodStartDate || '') + '" />' +
              '<span class="s2p-aq-date-sep">至</span>' +
              '<input type="date" class="s2p-aq-date-input" data-s2p-period-end-input="1" value="' + escapeHtml(sched.periodEndDate || '') + '" />' +
              '<button type="button" class="s2p-aq-btn s2p-aq-btn-primary" data-s2p-period-custom-query="1"' + (isLoading ? ' disabled' : '') + '>查询</button>' +
              tzTagHtml +
            '</div>' +
          '</div>';
      } else if (rep && rep.start_date && rep.end_date) {
        var dCnt = rep.days_count || (Array.isArray(rep.daily_trend) ? rep.daily_trend.length : 0);
        dateControlHtml =
          '<div class="s2p-aq-date-bar">' +
            '<div class="s2p-aq-date-left">' +
              '<span class="s2p-aq-period-range-pill">' + escapeHtml(rep.start_date + ' ~ ' + rep.end_date + (dCnt ? (' · 共 ' + dCnt + ' 天') : '')) + '</span>' +
              tzTagHtml +
            '</div>' +
          '</div>';
      }

      var topControlsHtml = scopeBannerHtml + presetBarHtml + dateControlHtml;

      if (isLoading && !rep) {
        return '<div id="s2p-aq-panel-daily" class="s2p-aq-fin-panel">' + topControlsHtml + watchdogBar() + '<div class="s2p-aq-empty-box">' + (isPeriod
          ? '正在聚合周期内逐日指标、跨天稳定度与长期充值建议...'
          : '正在聚合当日 24 小时分桶、4 时段稳定性与充值决策...') + '</div></div>';
      }
      if (errMsg && !rep) {
        return '<div id="s2p-aq-panel-daily" class="s2p-aq-fin-panel">' + topControlsHtml + watchdogBar() + '<div class="s2p-aq-empty-box">' + escapeHtml(errMsg) + '</div></div>';
      }
      if (!rep) {
        return '<div id="s2p-aq-panel-daily" class="s2p-aq-fin-panel">' + topControlsHtml + watchdogBar() + '<div class="s2p-aq-empty-box">暂无周期评估数据</div></div>';
      }

      var errInlineHtml = errMsg ? '<div class="s2p-aq-form-err">' + escapeHtml(errMsg) + '</div>' : '';
      var finOverviewHtml = renderFinOverviewStripHtml(rep, isPeriod);
      var finViewbarHtml = '<div data-s2p-fin-viewbar-slot="1">' + renderFinViewbarHtml(rep) + '</div>';
      var searchCopy = getFinDailySearchCopy();
      var view = sched.finView || 'accounts';

      var matchedCount = 0;
      var totalCount = 0;
      var resultsHtml = '';
      if (view === 'groups') {
        var allGroups = Array.isArray(rep.by_group) ? rep.by_group : [];
        var searchedGroups = allGroups.filter(function (g) { return matchesFinGroupSearch(g, sched.dailySearch); });
        matchedCount = searchedGroups.length;
        totalCount = allGroups.length;
        resultsHtml = renderFinGroupsViewHtml(rep, allGroups, searchedGroups);
      } else if (view === 'models') {
        var allModels = Array.isArray(rep.by_model) ? rep.by_model : [];
        var searchedModels = allModels.filter(function (m) { return matchesFinModelSearch(m, sched.dailySearch); });
        matchedCount = searchedModels.length;
        totalCount = allModels.length;
        resultsHtml = renderFinModelsViewHtml(rep, allModels, searchedModels);
      } else {
        var allAccounts = Array.isArray(rep.accounts) ? rep.accounts : [];
        var nameFiltered = allAccounts.filter(function (a) { return matchesAccountSearch(a, sched.dailySearch); });
        matchedCount = nameFiltered.length;
        totalCount = allAccounts.length;
        resultsHtml = renderSchedEvalResultsHtml(rep, isPeriod, allAccounts, nameFiltered);
      }

      return '<div id="s2p-aq-panel-daily" class="s2p-aq-fin-panel">' +
        topControlsHtml +
        errInlineHtml +
        finOverviewHtml + watchdogBar() +
        finViewbarHtml +
        renderSchedSearchBarHtml('daily', sched.dailySearch, matchedCount, totalCount, searchCopy.placeholder, searchCopy.unit) +
        '<div class="s2p-aq-sched-results" data-s2p-sched-results="daily">' +
          resultsHtml +
        '</div>' +
      '</div>';
    }

    function renderGroupTopologyCardHtml(g, isV1, selectedCan) {
      var isSelected = !!(selectedCan && g.canonicalKey === selectedCan);
      var riskLabel = g.riskLevel==='critical' && g.availableAccounts>0 ? '高危' : GRP_RISK_LABELS[g.riskLevel] || '健康';
      var rateLabel = g.rateMultiplier != null ? formatGroupRateMultiplier(g.rateMultiplier) : '';

      var metaBadgesHtml = '';
      if (g.platform) {
        metaBadgesHtml += '<span class="s2p-aq-grp-plat-badge">' + escapeHtml(g.platform) + '</span>';
      }
      if (rateLabel) {
        metaBadgesHtml += '<span class="s2p-aq-grp-rate-badge" title="' + escapeHtml('分组费率倍率 ' + rateLabel) + '">' + escapeHtml(rateLabel) + '</span>';
      }
      if (g.isPlatformFallback) {
        metaBadgesHtml += '<span class="s2p-aq-grp-fallback-badge" title="未配置显式路由分组，按平台兜底聚合">未分组兜底</span>';
      }

      // Section B1: T1-T6 stacked bar (strictly hidden on v1 or missing tier_counts)
      var tierZoneHtml = '';
      if (!isV1 && g.tierCounts) {
        var segsHtml = '';
        var legHtml = '';
        var tipParts = [];
        var tierSum = 0;
        for (var ti = 0; ti < GRP_TIER_META.length; ti++) {
          var tm = GRP_TIER_META[ti];
          var cnt = Number(g.tierCounts[tm.key] || g.tierCounts[tm.key.toLowerCase()] || 0) || 0;
          if (cnt > 0) {
            tierSum += cnt;
            segsHtml += '<span class="s2p-aq-grp-tier-seg ' + tm.cls + '" style="flex:' + cnt + ' 0 auto"></span>';
            legHtml += '<span class="s2p-aq-grp-tier-leg-item"><span class="s2p-aq-grp-tier-leg-dot" style="background-color:' + tm.varName + '"></span>' + escapeHtml(tm.key + ' ' + cnt) + '</span>';
            tipParts.push(tm.label + ' ' + cnt);
          }
        }
        var barTitle = tipParts.length > 0 ? tipParts.join(' · ') : '暂无已分档账号';
        tierZoneHtml =
          '<div class="s2p-aq-grp-tier-zone" data-s2p-grp-tier-zone="1">' +
            '<div class="s2p-aq-grp-zone-row">' +
              '<span>分档分布 (T1–T6)</span>' +
              '<span class="s2p-aq-grp-zone-val">可用 ' + escapeHtml(g.availableAccounts) + ' / 共 ' + escapeHtml(g.totalAccounts) + '</span>' +
            '</div>' +
            '<div class="s2p-aq-grp-tier-bar" title="' + escapeHtml(barTitle) + '">' + segsHtml + '</div>' +
            '<div class="s2p-aq-grp-tier-legend">' + (tierSum > 0 ? legHtml : '<span>暂无已分档账号</span>') + '</div>' +
          '</div>';
      }

      // Section B2: Available accounts + Concurrency (strictly hide concurrency when concurrencyKnown === false)
      var availCls = '';
      if (g.availableAccounts === 0) availCls = ' s2p-aq-grp-num-critical';
      else if (g.availableAccounts === 1 && g.totalAccounts >= 2) availCls = ' s2p-aq-grp-num-spof';

      var capRowHtml = '';
      if (g.concurrencyKnown) {
        var concTotal = Math.max(0, Number(g.totalConcurrency) || 0);
        var concAvail = Math.max(0, Number(g.availableConcurrency) || 0);
        var concPct = concTotal > 0 ? Math.max(0, Math.min(100, Math.round((concAvail / concTotal) * 100))) : 0;
        var concTone = concPct >= 50 ? 's2p-aq-grp-mini-good' : (concPct >= 20 ? 's2p-aq-grp-mini-warn' : 's2p-aq-grp-mini-crit');
        capRowHtml =
          '<div class="s2p-aq-grp-cap-row" data-s2p-grp-cap-row="1">' +
            '<div class="s2p-aq-grp-cap-cell">' +
              '<span class="s2p-aq-grp-cap-lbl">可用账号</span>' +
              '<span class="s2p-aq-grp-cap-num' + availCls + '">' + escapeHtml(g.availableAccounts) + ' / ' + escapeHtml(g.totalAccounts) + '</span>' +
            '</div>' +
            '<div class="s2p-aq-grp-cap-cell" data-s2p-grp-concurrency="1">' +
              '<div class="s2p-aq-grp-conc-head">' +
                '<span class="s2p-aq-grp-cap-lbl">并发余量</span>' +
                '<span class="s2p-aq-grp-cap-num">' + escapeHtml(concAvail) + ' / ' + escapeHtml(concTotal) + '</span>' +
              '</div>' +
              '<div class="s2p-aq-grp-mini-bar" title="' + escapeHtml('可用并发 ' + concAvail + ' / 总并发 ' + concTotal + ' (' + concPct + '%)') + '">' +
                '<span class="s2p-aq-grp-mini-bar-fill ' + concTone + '" style="width:' + concPct + '%"></span>' +
              '</div>' +
            '</div>' +
          '</div>';
      } else {
        capRowHtml =
          '<div class="s2p-aq-grp-cap-row s2p-aq-grp-cap-row-single" data-s2p-grp-cap-row="1">' +
            '<div class="s2p-aq-grp-cap-cell">' +
              '<span class="s2p-aq-grp-cap-lbl">可用账号</span>' +
              '<span class="s2p-aq-grp-cap-num' + availCls + '">' + escapeHtml(g.availableAccounts) + ' / ' + escapeHtml(g.totalAccounts) + '</span>' +
            '</div>' +
          '</div>';
      }

      // Section B3: Circuit Breaker Headroom (v2 only; strictly hidden when v1 or cb_max_allowed missing)
      var cbZoneHtml = '';
      if (!isV1 && g.hasCBData) {
        var cbMax = Math.max(0, g.cbMaxAllowed || 0);
        var cbUsed = Math.max(0, g.cbUsed || 0);
        var cbRem = Math.max(0, g.cbRemainingSlots || 0);
        var cbTagCls = 's2p-aq-grp-cb-tag-safe';
        var cbTagText = '';
        var cbTagTitle = '';
        var cbTrackCls = 's2p-aq-grp-cb-track';
        var cbFillHtml = '';

        if ((cbMax === 0 && cbUsed === 0) || (g.blackoutProtected && !g.cbCapReached && cbUsed === 0)) {
          cbTagCls = 's2p-aq-grp-cb-tag-floor';
          cbTagText = '保底保护 · 不可自动停用';
          cbTagTitle = '组内可用基数不足以允许自动停用调度，受保底防黑洞保护';
          cbTrackCls = 's2p-aq-grp-cb-track s2p-aq-grp-cb-track-floor';
        } else if (g.cbCapReached || cbRem <= 0) {
          cbTagCls = 's2p-aq-grp-cb-tag-capped';
          cbTagText = '🛡 已达 ' + g.cbCapPct + '% 封顶保护';
          cbTagTitle = '已触达组级熔断上限或保底保护，后续异常账号仅降档不自动停用调度';
          cbFillHtml = '<span class="s2p-aq-grp-cb-fill s2p-aq-grp-cb-fill-capped" style="width:100%"></span>';
        } else if (cbRem === 1) {
          var tightPct = cbMax > 0 ? Math.max(cbUsed > 0 ? Math.round((cbUsed / cbMax) * 100) : 18, 18) : 50;
          if (tightPct > 100) tightPct = 100;
          cbTagCls = 's2p-aq-grp-cb-tag-tight';
          cbTagText = '余 1 槽（已熔断 ' + cbUsed + '/' + cbMax + '）';
          cbTagTitle = '仅剩 1 个熔断安全槽位（上限 ' + g.cbCapPct + '%）';
          cbFillHtml = '<span class="s2p-aq-grp-cb-fill s2p-aq-grp-cb-fill-tight" style="width:' + tightPct + '%"></span>';
        } else {
          var safePct = cbMax > 0 ? Math.min(100, Math.round((cbUsed / cbMax) * 100)) : 0;
          cbTagCls = 's2p-aq-grp-cb-tag-safe';
          cbTagText = '余 ' + cbRem + ' 槽（已熔断 ' + cbUsed + '/' + cbMax + '）';
          cbTagTitle = '当前熔断安全余量充裕（上限 ' + g.cbCapPct + '%）';
          cbFillHtml = safePct > 0 ? ('<span class="s2p-aq-grp-cb-fill s2p-aq-grp-cb-fill-safe" style="width:' + safePct + '%"></span>') : '';
        }

        var resumeSuffix = g.nextCBResumeSec != null ? (' · 最早 ' + formatShortResumeSec(g.nextCBResumeSec) + ' 后恢复') : '';

        cbZoneHtml =
          '<div class="s2p-aq-grp-cb-zone" data-s2p-grp-cb-zone="1">' +
            '<div class="s2p-aq-grp-cb-head">' +
              '<span>熔断安全余量（上限 ' + escapeHtml(g.cbCapPct) + '%）' + escapeHtml(resumeSuffix) + '</span>' +
              '<span class="s2p-aq-grp-cb-tag ' + cbTagCls + '" title="' + escapeHtml(cbTagTitle) + '">' + escapeHtml(cbTagText) + '</span>' +
            '</div>' +
            '<div class="' + cbTrackCls + '">' + cbFillHtml + '</div>' +
          '</div>';
      }

      // Section C: Risk Strip (only when there are risk signals)
      var riskStripHtml = '';
      var hasRiskSignals = g.cbConfirmingCount > 0 || g.cbPlannedCount > 0 || g.top1TrafficSharePct != null || g.riskReasons.length > 0;
      if (hasRiskSignals) {
        var chipsHtml = '';
        if (g.cbConfirmingCount > 0) {
          chipsHtml += '<span class="s2p-aq-grp-mini-chip s2p-aq-grp-mini-chip-cb">CB 确认中 ' + escapeHtml(g.cbConfirmingCount) + '</span>';
        }
        if (g.cbPlannedCount > 0) {
          chipsHtml += '<span class="s2p-aq-grp-mini-chip s2p-aq-grp-mini-chip-cb">待熔断 ' + escapeHtml(g.cbPlannedCount) + '</span>';
        }
        if (g.top1TrafficSharePct != null) {
          var sharePct = Math.round(g.top1TrafficSharePct);
          var shareCls = sharePct >= 70 ? 's2p-aq-grp-mini-chip-share-high' : 's2p-aq-grp-mini-chip-share';
          chipsHtml += '<span class="s2p-aq-grp-mini-chip ' + shareCls + '">Top1 流量占比 ' + escapeHtml(sharePct) + '%</span>';
        }

        var reasonsHtml = '';
        if (g.riskReasons.length > 0) {
          var shownReasons = g.riskReasons.slice(0, 2);
          var extraCnt = g.riskReasons.length - shownReasons.length;
          var fullReasonTip = g.riskReasons.join('；');
          reasonsHtml = '<div class="s2p-aq-grp-risk-text" title="' + escapeHtml(fullReasonTip) + '">' +
            escapeHtml(shownReasons.join('；')) +
            (extraCnt > 0 ? '<span class="s2p-aq-grp-risk-more">+' + escapeHtml(extraCnt) + ' 项</span>' : '') +
          '</div>';
        }

        var stripTone = g.riskLevel === 'critical'
          ? ' s2p-aq-grp-risk-strip-critical'
          : (g.riskLevel === 'spof'
            ? ' s2p-aq-grp-risk-strip-spof'
            : (g.riskLevel === 'warning' ? ' s2p-aq-grp-risk-strip-warning' : ''));
        riskStripHtml =
          '<div class="s2p-aq-grp-risk-strip' + stripTone + '">' +
            (chipsHtml ? '<div class="s2p-aq-grp-risk-chips">' + chipsHtml + '</div>' : '') +
            reasonsHtml +
          '</div>';
      }

      if (g.raw.effective_policy) {
        capRowHtml=slaCapacity(g);
        metaBadgesHtml+=slaBadge(g.raw.sla_tier,g.raw.policy_note);
      }
      return '<div role="button" tabindex="0" class="s2p-aq-grp-card s2p-aq-grp-risk-' + escapeHtml(g.riskLevel) + (isSelected ? ' s2p-aq-grp-card-selected' : '') + '" data-s2p-grp-select="' + escapeHtml(g.groupKey) + '" aria-pressed="' + (isSelected ? 'true' : 'false') + '" aria-label="' + escapeHtml('分组 ' + g.displayName + '，状态 ' + riskLabel + (isSelected ? '，已筛选' : '，点击筛选')) + '">' +
        '<div class="s2p-aq-grp-card-head">' +
          '<div class="s2p-aq-grp-card-title-wrap">' +
            '<span class="s2p-aq-grp-card-name" title="' + escapeHtml(g.displayName) + '">' + escapeHtml(g.displayName) + '</span>' +
            (metaBadgesHtml ? '<div class="s2p-aq-grp-card-meta">' + metaBadgesHtml + '</div>' : '') +
          '</div>' +
          '<div class="s2p-aq-grp-card-badges">' +
            '<span class="s2p-aq-grp-risk-badge s2p-aq-grp-risk-badge-' + escapeHtml(g.riskLevel) + '">' + escapeHtml(riskLabel) + '</span>' +
            (g.raw.effective_policy?'<button type="button" class="s2p-aq-grp-sla-btn" data-s2p-grp-open-sla="'+escapeHtml(g.groupKey)+'">⚙ SLA<span> 策略</span></button>':'') +
            (isSelected ? '<span class="s2p-aq-grp-selected-tag">✓ 已筛选</span>' : '') +
          '</div>' +
        '</div>' +
        tierZoneHtml +
        capRowHtml +
        cbZoneHtml +
        riskStripHtml +
      '</div>';
    }

    function renderGroupTopologyBandHtml(ov, filterCtx) {
      var topo = filterCtx ? filterCtx.topo : extractOverviewTopology(ov);
      var sum = topo.summary;
      var collapsed = !!sched.groupTopologyCollapsed;
      var onlyAbnormal = !!sched.groupTopologyOnlyAbnormal && sum.abnormal_groups > 0;
      var selectedCan = filterCtx ? filterCtx.selectedCan : (sched.overviewGroupFilter ? canonicalizeGroupKeyForMatch(sched.overviewGroupFilter) : '');

      var statsHtml = '';
      if (sum.abnormal_groups > 0) {
        statsHtml += '<span class="s2p-aq-grp-stat-pill s2p-aq-grp-stat-alert">异常 ' + escapeHtml(sum.abnormal_groups) + ' / 共 ' + escapeHtml(sum.total_groups) + ' 组</span>';
      } else if (sum.total_groups > 0) {
        statsHtml += '<span class="s2p-aq-grp-stat-pill s2p-aq-grp-stat-healthy">全部 ' + escapeHtml(sum.total_groups) + ' 组健康</span>';
      }
      if (sum.cb_confirming_accounts > 0) {
        statsHtml += '<span class="s2p-aq-grp-stat-pill s2p-aq-grp-stat-cb">CB 确认中 ' + escapeHtml(sum.cb_confirming_accounts) + '</span>';
      }
      if (topo.isV1) {
        statsHtml += '<span class="s2p-aq-grp-stat-pill s2p-aq-grp-stat-v1">v1 兼容模式</span>';
      }

      var abnBtnDisabled = sum.abnormal_groups === 0;
      var abnBtnTitle = abnBtnDisabled ? '当前所有分组均健康' : '仅显示黑洞、单点风险与预警分组';

      var chevronSvg = '<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="9 18 15 12 9 6"/></svg>';

      var headHtml =
        '<div class="s2p-aq-grp-band-head">' +
          '<button type="button" class="s2p-aq-grp-band-toggle" data-s2p-grp-toggle-band="1" aria-expanded="' + (collapsed ? 'false' : 'true') + '" aria-controls="s2p-grp-topology-body">' +
            '<span class="s2p-aq-grp-chevron" aria-hidden="true">' + chevronSvg + '</span>' +
            '<span class="s2p-aq-grp-band-title">分组 SLA 容量拓扑</span>' +
            '<span class="s2p-aq-grp-band-stats">' + statsHtml + '</span>' +
          '</button>' +
          '<div class="s2p-aq-grp-band-actions">' +
            '<button type="button" class="s2p-aq-grp-only-abn-btn" data-s2p-grp-only-abnormal="1" aria-pressed="' + (onlyAbnormal ? 'true' : 'false') + '" title="' + escapeHtml(abnBtnTitle) + '"' + (abnBtnDisabled ? ' disabled' : '') + '>' +
              '仅看异常组 <span class="s2p-aq-grp-only-abn-cnt">' + escapeHtml(sum.abnormal_groups) + '</span>' +
            '</button>' +
            '<button type="button" class="s2p-aq-grp-collapse-btn" data-s2p-grp-toggle-band="1" aria-expanded="' + (collapsed ? 'false' : 'true') + '" aria-controls="s2p-grp-topology-body">' +
              (collapsed ? '展开拓扑' : '收起拓扑') +
            '</button>' +
          '</div>' +
        '</div>';

      var bodyHtml = '';
      if (!collapsed) {
        var degradedHtml = topo.degraded
          ? '<div class="s2p-aq-grp-degraded-banner" data-s2p-grp-degraded-banner="1" role="status">' +
              '<span class="s2p-aq-grp-degraded-ico" aria-hidden="true">⚠</span>' +
              '<span>分组拓扑数据已降级（' + escapeHtml(topo.degradedReason || '已自动回退按平台聚合') + '），下方实时评分、调权与 Pin 操作不受影响。</span>' +
            '</div>'
          : '';

        if (topo.groups.length === 0) {
          bodyHtml =
            '<div id="s2p-grp-topology-body" class="s2p-aq-grp-band-body">' +
              degradedHtml +
              '<div class="s2p-aq-grp-empty" data-s2p-grp-empty="1">暂无活跃分组容量拓扑数据，刷新或产生调度数据后自动呈现</div>' +
            '</div>';
        } else {
          var abnormalList = [];
          var healthyList = [];
          for (var i = 0; i < topo.groups.length; i++) {
            if (topo.groups[i].riskLevel === 'healthy') healthyList.push(topo.groups[i]);
            else abnormalList.push(topo.groups[i]);
          }

          var visibleGroups = [];
          var hiddenHealthyCount = 0;
          var collapsibleHealthyCount = 0;

          if (onlyAbnormal) {
            visibleGroups = abnormalList;
          } else {
            var healthyQuota = Math.max(0, GRP_DEFAULT_VISIBLE_COUNT - abnormalList.length);
            collapsibleHealthyCount = Math.max(0, healthyList.length - healthyQuota);
            if (topo.groups.length > GRP_DEFAULT_VISIBLE_COUNT && !sched.groupTopologyShowAllHealthy && collapsibleHealthyCount > 0) {
              var keptHealthy = healthyList.slice(0, healthyQuota);
              var tailHealthy = healthyList.slice(healthyQuota);
              var extraSelected = null;
              if (selectedCan) {
                for (var hi = 0; hi < tailHealthy.length; hi++) {
                  if (tailHealthy[hi].canonicalKey === selectedCan) {
                    extraSelected = tailHealthy[hi];
                    break;
                  }
                }
              }
              visibleGroups = abnormalList.concat(keptHealthy);
              if (extraSelected) {
                visibleGroups.push(extraSelected);
                hiddenHealthyCount = Math.max(0, tailHealthy.length - 1);
              } else {
                hiddenHealthyCount = tailHealthy.length;
              }
            } else {
              visibleGroups = topo.groups;
            }
          }

          var cardsHtml = visibleGroups.map(function (g) {
            return renderGroupTopologyCardHtml(g, topo.isV1, selectedCan);
          }).join('');

          var moreBarHtml = '';
          if (!onlyAbnormal && collapsibleHealthyCount > 0) {
            if (!sched.groupTopologyShowAllHealthy && hiddenHealthyCount > 0) {
              moreBarHtml =
                '<div class="s2p-aq-grp-more-bar">' +
                  '<button type="button" class="s2p-aq-grp-more-btn" data-s2p-grp-toggle-more="1" aria-expanded="false">展开其余 ' + escapeHtml(hiddenHealthyCount) + ' 个健康组 ▾</button>' +
                '</div>';
            } else if (sched.groupTopologyShowAllHealthy) {
              moreBarHtml =
                '<div class="s2p-aq-grp-more-bar">' +
                  '<button type="button" class="s2p-aq-grp-more-btn" data-s2p-grp-toggle-more="1" aria-expanded="true">收起其余 ' + escapeHtml(collapsibleHealthyCount) + ' 个健康组 ▴</button>' +
                '</div>';
            }
          }

          bodyHtml =
            '<div id="s2p-grp-topology-body" class="s2p-aq-grp-band-body">' +
              degradedHtml +
              '<div class="s2p-aq-grp-grid" data-s2p-grp-grid="1">' + cardsHtml + '</div>' +
              moreBarHtml +
            '</div>';
        }
      }

      return '<section id="s2p-grp-topology-band" class="s2p-aq-grp-band" data-s2p-grp-collapsed="' + (collapsed ? '1' : '0') + '" tabindex="-1" aria-label="分组 SLA 容量拓扑">' +
        headHtml +
        bodyHtml +
      '</section>';
    }

    function renderActiveGroupFilterBarHtml(filterCtx) {
      if (!filterCtx || !filterCtx.hasGroupFilter) return '';
      var g = filterCtx.selectedGroup;
      var groupName = g ? g.displayName : String(filterCtx.selectedKey || '');
      var matchedCount = filterCtx.filteredAccs.length;
      var groupTotal = filterCtx.groupAccs.length;
      var hiddenByOnlyAbn = !!(sched.groupTopologyOnlyAbnormal && g && g.riskLevel === 'healthy');
      var hintText = hiddenByOnlyAbn
        ? '当前选中为健康组（已在拓扑中折叠），可点 × 清除'
        : '可与上方搜索框叠加筛选';

      return '<div class="s2p-aq-grp-active-filter-bar" data-s2p-grp-active-filter="1">' +
        '<span class="s2p-aq-grp-filter-chip">' +
          '<span class="s2p-aq-grp-filter-chip-lbl">已筛选分组：</span>' +
          '<strong class="s2p-aq-grp-filter-chip-name" title="' + escapeHtml(groupName) + '">' + escapeHtml(groupName) + '</strong>' +
          '<span class="s2p-aq-grp-filter-chip-cnt">(' + escapeHtml(matchedCount) + ' / ' + escapeHtml(groupTotal) + ')</span>' +
          '<button type="button" class="s2p-aq-grp-filter-chip-x" data-s2p-grp-clear-filter="1" aria-label="清除分组筛选" title="清除分组筛选">×</button>' +
        '</span>' +
        '<span class="s2p-aq-grp-filter-hint">' + escapeHtml(hintText) + '</span>' +
      '</div>';
    }

    function renderAccountInlineGroupTagsHtml(acc, topo, selectedCan) {
      var ag = extractAccountGroups(acc, topo);
      if (ag.explicit.length > 0) {
        var shown = ag.explicit.slice(0, 2);
        var overflow = ag.explicit.length - shown.length;
        var tagsHtml = shown.map(function (g) {
          var activeCls = (selectedCan && g.canonicalKey === selectedCan) ? ' s2p-aq-grp-row-tag-active' : '';
          return '<button type="button" class="s2p-aq-grp-row-tag' + activeCls + '" data-s2p-grp-select="' + escapeHtml(g.groupKey) + '" title="' + escapeHtml('点击筛选分组：' + g.groupName) + '">' + escapeHtml(g.groupName) + '</button>';
        }).join('');
        var moreHtml = '';
        if (overflow > 0) {
          var allTip = '全部所属分组：\n' + ag.explicit.map(function (x) { return '• ' + x.groupName; }).join('\n');
          moreHtml = '<span class="s2p-aq-grp-row-tag-more" title="' + escapeHtml(allTip) + '">+' + escapeHtml(overflow) + '</span>';
        }
        return '<div class="s2p-aq-grp-row-tags" data-s2p-grp-row-tags="1">' + tagsHtml + moreHtml + '</div>';
      }

      if (ag.fallbackKey) {
        var fbActive = (selectedCan && canonicalizeGroupKeyForMatch(ag.fallbackKey) === selectedCan) ? ' s2p-aq-grp-row-tag-active' : '';
        return '<div class="s2p-aq-grp-row-tags" data-s2p-grp-row-tags="1">' +
          '<button type="button" class="s2p-aq-grp-row-tag-fallback' + fbActive + '" data-s2p-grp-select="' + escapeHtml(ag.fallbackKey) + '" title="点击筛选未分组平台兜底桶">未分组</button>' +
        '</div>';
      }
      return '<div class="s2p-aq-grp-row-tags" data-s2p-grp-row-tags="1">' +
        '<span class="s2p-aq-grp-row-tag-fallback" title="该账号尚未加入显式路由分组">未分组</span>' +
      '</div>';
    }

    function renderAccountPinButtonHtml(acc, ovIsDeleted) {
      var aid = Number(acc && acc.account_id);
      var idKey = String(aid);
      var isPinned = Boolean(acc && acc.pinned);
      var isLoading = Boolean(sched.pinPendingIds[idKey]);
      var accName = String((acc && acc.name) || ('账号 #' + aid));

      if (isLoading) {
        return '<button type="button" class="s2p-aq-grp-pin-btn s2p-aq-grp-pin-btn-loading' + (isPinned ? ' s2p-aq-grp-pin-btn-active' : '') + '" data-s2p-grp-pin-id="' + escapeHtml(idKey) + '" data-s2p-grp-pinned="' + (isPinned ? '1' : '0') + '" data-s2p-grp-pin-name="' + escapeHtml(accName) + '" aria-busy="true" disabled>' +
          '<span class="s2p-aq-grp-spin" aria-hidden="true"></span>' +
          '<span>处理中</span>' +
        '</button>';
      }

      var pinOutlineSvg = itvPinIcon(false);
      var pinFilledSvg = '<svg class="s2p-aq-grp-pin-ico" viewBox="0 0 16 16" fill="currentColor" aria-hidden="true"><path d="M9.8 1.9a.7.7 0 0 1 1 0l3.3 3.3a.7.7 0 0 1 0 1l-1.1 1.1a.7.7 0 0 1-.7.17l-.84-.28-2.2 2.2.4 1.44a.7.7 0 0 1-.18.68l-.9.9a.7.7 0 0 1-1 0L5.6 10.42l-2.76 2.77a.65.65 0 0 1-.92-.92L4.68 9.5 2.7 7.52a.7.7 0 0 1 0-1l.9-.9a.7.7 0 0 1 .68-.18l1.44.4 2.2-2.2-.28-.84a.7.7 0 0 1 .17-.7L8.8 1.9Z"/></svg>';

      if (ovIsDeleted && !isPinned) {
        return '<button type="button" class="s2p-aq-grp-pin-btn s2p-aq-grp-pin-btn-disabled" data-s2p-grp-pin-id="' + escapeHtml(idKey) + '" data-s2p-grp-pinned="0" data-s2p-grp-pin-name="' + escapeHtml(accName) + '" aria-pressed="false" title="已删除账号不支持新增 Pin" disabled>' +
          pinOutlineSvg +
          '<span>Pin</span>' +
        '</button>';
      }

      if (isPinned) {
        var pinnedTip = ovIsDeleted
          ? '该已删除账号仍保留历史 Pin 保护，点击取消 Pin 清理配置'
          : '当前已固定优先级（不参与自动调权），点击取消 Pin';
        return '<button type="button" class="s2p-aq-grp-pin-btn s2p-aq-grp-pin-btn-active" data-s2p-grp-pin-id="' + escapeHtml(idKey) + '" data-s2p-grp-pinned="1" data-s2p-grp-pin-name="' + escapeHtml(accName) + '" aria-pressed="true" title="' + escapeHtml(pinnedTip) + '" aria-label="' + escapeHtml('取消固定账号 ' + accName) + '">' +
          pinFilledSvg +
          '<span class="s2p-aq-grp-pin-lbl-default">已 Pin</span>' +
          '<span class="s2p-aq-grp-pin-lbl-hover">取消 Pin</span>' +
        '</button>';
      }

      return '<button type="button" class="s2p-aq-grp-pin-btn" data-s2p-grp-pin-id="' + escapeHtml(idKey) + '" data-s2p-grp-pinned="0" data-s2p-grp-pin-name="' + escapeHtml(accName) + '" aria-pressed="false" title="锁定当前优先级，暂停该账号参与自动调权" aria-label="' + escapeHtml('固定保护账号 ' + accName) + '">' +
        pinOutlineSvg +
        '<span>Pin</span>' +
      '</button>';
    }

    function renderSchedOverviewResultsHtml(ov, allAccs, filteredAccs, filterCtx) {
      var ovCfg = (ov.config_snapshot && typeof ov.config_snapshot === 'object')
        ? ov.config_snapshot
        : (state.config && state.config.scoring ? state.config.scoring : DEFAULT_SCORING_CONFIG);
      var topo = filterCtx ? filterCtx.topo : extractOverviewTopology(ov);
      var selectedCan = filterCtx ? filterCtx.selectedCan : (sched.overviewGroupFilter ? canonicalizeGroupKeyForMatch(sched.overviewGroupFilter) : '');
      var hasGroupFilter = !!(filterCtx ? filterCtx.hasGroupFilter : sched.overviewGroupFilter);
      var hasNameFilter = String(sched.overviewSearch || '').trim().length > 0;
      var hasAnyFilter = hasNameFilter || hasGroupFilter;
      var computed = hasAnyFilter ? computeFilteredOverviewSummary(filteredAccs, ovCfg) : null;
      var sum = hasAnyFilter ? computed : (ov.summary || {});

      var missingSignalCount = 0;
      if (hasAnyFilter) {
        missingSignalCount = computed.missing_active_signal_count;
      } else if (ov.missing_active_signal_count != null) {
        missingSignalCount = Number(ov.missing_active_signal_count) || 0;
      } else if (sum.missing_active_signal_count != null) {
        missingSignalCount = Number(sum.missing_active_signal_count) || 0;
      } else {
        for (var mc = 0; mc < filteredAccs.length; mc++) {
          if (isOverviewAccountMissingSignal(filteredAccs[mc])) {
            missingSignalCount++;
          }
        }
      }
      var totalPoolCount = hasAnyFilter
        ? filteredAccs.length
        : ((sum.total_accounts != null && sum.total_accounts > 0) ? sum.total_accounts : allAccs.length);
      var missingWarnHtml = missingSignalCount > 0
        ? '<div class="s2p-aq-missing-warn-banner">' +
            '<span class="s2p-aq-missing-warn-ico">⚠</span>' +
            '<span>' + (hasAnyFilter ? '当前筛选命中 ' : '池内 ') + '<strong>' + escapeHtml(missingSignalCount) + ' / ' + escapeHtml(totalPoolCount) + '</strong> 个账号缺少激活维度有效数据，已自动跳过调权并保持原优先级。</span>' +
          '</div>'
        : '';

      var avgScoreVal = (hasAnyFilter && computed.scored_accounts === 0)
        ? '—'
        : Number(sum.avg_dynamic_score || 0).toFixed(1);

      var kpiHtml =
        '<div class="s2p-aq-kpi-strip" data-s2p-ov-kpis="1">' +
          '<div class="s2p-aq-kpi-mini"><span class="s2p-aq-kpi-mini-k">待调优账号</span><span class="s2p-aq-kpi-mini-v">' + (sum.pending_changes_count || 0) + '</span><span class="s2p-aq-kpi-mini-sub">' + (hasAnyFilter ? '筛选均分 ' : '池均分 ') + escapeHtml(avgScoreVal) + '</span></div>' +
          '<div class="s2p-aq-kpi-mini"><span class="s2p-aq-kpi-mini-k">建议提权 (↑)</span><span class="s2p-aq-kpi-mini-v s2p-aq-val-healthy">' + (sum.promote_count || 0) + '</span><span class="s2p-aq-kpi-mini-sub">固定保护 ' + (sum.pinned_count || 0) + '</span></div>' +
          '<div class="s2p-aq-kpi-mini"><span class="s2p-aq-kpi-mini-k">建议降权 (↓)</span><span class="s2p-aq-kpi-mini-v s2p-aq-val-degraded">' + (sum.demote_count || 0) + '</span><span class="s2p-aq-kpi-mini-sub">反饥饿探测 ' + (sum.starvation_probe_count || 0) + '</span></div>' +
          '<div class="s2p-aq-kpi-mini"><span class="s2p-aq-kpi-mini-k">待复检账号</span><span class="s2p-aq-kpi-mini-v">' + (sum.probe_recommended_count || 0) + '</span><span class="s2p-aq-kpi-mini-sub">陈旧测速 ' + (sum.stale_latency_count || 0) + '</span></div>' +
        '</div>';

      var emptyRowHtml = '';
      if (filteredAccs.length === 0) {
        if (hasGroupFilter && hasNameFilter) {
          emptyRowHtml = '<tr><td colspan="7" style="text-align:center;padding:22px;color:var(--s2p-text-muted)">' +
            '<div>当前分组与搜索条件下无匹配账号</div>' +
            '<div class="s2p-aq-grp-empty-actions">' +
              '<button type="button" class="s2p-aq-btn" data-s2p-grp-clear-filter="1">清除分组筛选</button>' +
              '<button type="button" class="s2p-aq-btn" data-s2p-grp-reset-all-filters="1">重置全部筛选</button>' +
            '</div>' +
          '</td></tr>';
        } else if (hasGroupFilter) {
          emptyRowHtml = '<tr><td colspan="7" style="text-align:center;padding:22px;color:var(--s2p-text-muted)">' +
            '<div>当前筛选分组下暂无匹配账号</div>' +
            '<div class="s2p-aq-grp-empty-actions">' +
              '<button type="button" class="s2p-aq-btn" data-s2p-grp-clear-filter="1">清除分组筛选</button>' +
            '</div>' +
          '</td></tr>';
        } else {
          emptyRowHtml = '<tr><td colspan="7" style="text-align:center;padding:24px;color:var(--s2p-text-muted)">' + (hasNameFilter ? '当前筛选条件下无匹配账号' : '暂无活跃账号数据') + '</td></tr>';
        }
      }

      var rowsHtml = filteredAccs.length === 0
        ? emptyRowHtml
        : filteredAccs.map(function (a) {
            var bd = a.score_breakdown || {};
            var hyst = formatHysteresisStatus(a.hysteresis_status, a.cooldown_remaining_sec, a.dwell_progress);
            var isMissingHold = a.hysteresis_status === 'insufficient_data';
            var latSrc = formatLatencySource(a.latency_source);
            var latVal = a.latency_ms_latest != null ? formatLatency(a.latency_ms_latest) : '—';
            var latAge = a.latency_ms_age_sec != null ? formatRelativeAge(a.latency_ms_age_sec) : '';
            var deltaLabel = (!isMissingHold && a.priority_delta != null && a.priority_delta !== 0)
              ? (' (' + (a.priority_delta > 0 ? '+' : '') + a.priority_delta + ')')
              : '';
            var scoreCol = isMissingHold ? 'var(--s2p-text-muted)' : getScoreColor(a.dynamic_score);
            var ovTierMeta = getV2TierMeta(a.assigned_tier || bd.assigned_tier);
            var ovHsMeta = getV2HealthStateMeta(a.health_state || bd.health_state);

            var dimRows = extractDimBreakdownRows(bd, ovCfg);
            var subPillsHtml = dimRows.map(function (dr) {
              if (!dr.enabled) {
                return '<span class="s2p-aq-sub-pill s2p-aq-sub-pill-off" title="' + escapeHtml(dr.label + '：已关闭，未参与实时评分') + '">' + escapeHtml(dr.shortLabel) + ' 关</span>';
              }
              if (!dr.available) {
                return '<span class="s2p-aq-sub-pill s2p-aq-sub-pill-nodata" title="' + escapeHtml(dr.label + '：已启用但当前无有效数据') + '">' + escapeHtml(dr.shortLabel) + ' —</span>';
              }
              var pillTitle = dr.label + '子分 ' + Math.round(dr.score || 0);
              if (dr.key === 'cache_rate') {
                var cParts = [];
                if (a.cache_hit_rate_pct != null && isFinite(Number(a.cache_hit_rate_pct)) && (Number(a.cache_total_input_tokens) || 0) > 0) {
                  cParts.push('6h全量缓存率 ' + Number(a.cache_hit_rate_pct).toFixed(1) + '% (读 ' + formatCompactTokens(a.cache_read_tokens) + ' / 总 ' + formatCompactTokens(a.cache_total_input_tokens) + ', 分母含写缓存)');
                }
                if (a.scoring_cache_hit_rate_pct != null && isFinite(Number(a.scoring_cache_hit_rate_pct))) {
                  cParts.push('评分窗(15m/1h/6h)可缓存率 ' + Number(a.scoring_cache_hit_rate_pct).toFixed(1) + '%');
                }
                cParts.push('子分 ' + Math.round(dr.score || 0));
                pillTitle = cParts.join(' · ');
              }
              return '<span class="s2p-aq-sub-pill" title="' + escapeHtml(pillTitle) + '">' + escapeHtml(dr.shortLabel + ' ' + Math.round(dr.score || 0)) + '</span>';
            }).join('');
            if (a.tps_effective != null && isFinite(Number(a.tps_effective)) && (Number(a.tps_sample_count) || 0) > 0) {
              var ovTpsPen = Number(a.tps_penalty) || Number(bd.tps_penalty) || 0;
              var ovTpsCls = ovTpsPen > 0 ? ' s2p-aq-sub-pill-tps-warn' : '';
              var ovTpsTip = '输出速度 ' + formatTPS(a.tps_effective) + ' (' + (a.tps_sample_count || 0) + ' 样本)' + (ovTpsPen > 0 ? (' · 低速扣分 -' + ovTpsPen.toFixed(1) + ' 分') : ' · 正常不扣分');
              subPillsHtml += '<span class="s2p-aq-sub-pill' + ovTpsCls + '" title="' + escapeHtml(ovTpsTip) + '">TPS ' + escapeHtml(Number(a.tps_effective).toFixed(1)) + (ovTpsPen > 0 ? (' (-' + escapeHtml(ovTpsPen.toFixed(1)) + ')') : '') + '</span>';
            }
            var ovModelRatio = a.model_ttft_ratio != null ? a.model_ttft_ratio : bd.model_ttft_ratio;
            if (ovModelRatio != null && isFinite(Number(ovModelRatio)) && Number(ovModelRatio) > 0) {
              var ovRatioNum = Number(ovModelRatio);
              var ovRatioCls = ovRatioNum > 1.35 ? ' s2p-aq-sub-pill-tps-warn' : '';
              subPillsHtml += '<span class="s2p-aq-sub-pill' + ovRatioCls + '" title="' + escapeHtml('同模型 TTFT 相对比值 ' + ovRatioNum.toFixed(2) + 'x（1.0x = 同模型池中位数）') + '">相对TTFT ' + escapeHtml(ovRatioNum.toFixed(2) + 'x') + '</span>';
            }
            if (a.short_ttft_avg_ms != null && isFinite(Number(a.short_ttft_avg_ms)) && Number(a.short_ttft_avg_ms) > 0) {
              var cbAvgThresh = (ovCfg && ovCfg.v2 && Number(ovCfg.v2.ttft_circuit_break_avg_ms) > 0) ? Number(ovCfg.v2.ttft_circuit_break_avg_ms) : 15000;
              var tpWarnThresh = (ovCfg && ovCfg.ttft_penalty && Number(ovCfg.ttft_penalty.warn_ms) > 0) ? Number(ovCfg.ttft_penalty.warn_ms) : 10000;
              var shortAvgCls = Number(a.short_ttft_avg_ms) > tpWarnThresh ? ' s2p-aq-sub-pill-tps-warn' : '';
              subPillsHtml += '<span class="s2p-aq-sub-pill' + shortAvgCls + '" title="' + escapeHtml('近15分钟 TTFT 均值 ' + formatLatency(a.short_ttft_avg_ms) + '（扣分红线 ' + formatLatency(tpWarnThresh) + ' · 硬熔断 ' + formatLatency(cbAvgThresh) + '）') + '">15m均值 ' + escapeHtml(formatLatency(a.short_ttft_avg_ms)) + '</span>';
            }
            var ovTtftPen = Number(a.ttft_penalty) || Number(bd.ttft_penalty) || 0;
            if (ovTtftPen > 0) {
              var ovTtftAvgSrc = bd.ttft_penalty_avg_ms != null ? formatLatency(bd.ttft_penalty_avg_ms) : formatLatency(a.short_ttft_avg_ms);
              subPillsHtml += '<span class="s2p-aq-sub-pill s2p-aq-sub-pill-tps-warn" title="' + escapeHtml('首字 TTFT 均值 ' + ovTtftAvgSrc + ' 超过强制扣分红线，已从综合分直接扣除 -' + ovTtftPen.toFixed(1) + ' 分（并禁止占 T1 主力）') + '">TTFT扣分 (-' + escapeHtml(ovTtftPen.toFixed(1)) + ')</span>';
            }

            var shortboardDims = [];
            var hasUnverifiedOnline = false;
            if (Array.isArray(a.reasons)) {
              for (var ri = 0; ri < a.reasons.length; ri++) {
                var rc = a.reasons[ri];
                if (rc === 't1_unverified_online') hasUnverifiedOnline = true;
                else if (rc === 't1_shortboard_reliability') shortboardDims.push('可靠性');
                else if (rc === 't1_shortboard_cache_rate') shortboardDims.push('缓存');
                else if (rc === 't1_shortboard_ttft') shortboardDims.push('首字');
                else if (rc === 't1_shortboard_latency') shortboardDims.push('延迟');
                else if (rc === 't1_shortboard_stability') shortboardDims.push('稳定性');
              }
            }
            var shortboardChipHtml = (shortboardDims.length > 0
              ? '<span class="s2p-aq-sub-pill s2p-aq-sub-pill-tps-warn" title="' + escapeHtml('四维短板门控：' + shortboardDims.join(' / ') + ' 未达 T1 高线或落后同组中位数，限制在 T2') + '">短板:' + escapeHtml(shortboardDims.join('/')) + '</span>'
              : '') + (hasUnverifiedOnline
              ? '<span class="s2p-aq-sub-pill" title="T1 实战门控：仅测速无真实流量，在已有实战主力分组中先放 T2 待验证">待实战验证</span>'
              : '');
            var ovTierRowHtml = ovTierMeta
              ? '<div style="margin-top:3px;display:flex;flex-wrap:wrap;gap:4px;align-items:center">' +
                  '<span class="s2p-aq-v2-tier-chip ' + ovTierMeta.cls + '" title="Engine v2 同组池分位离散档位">' + escapeHtml(ovTierMeta.label) + '</span>' +
                  (Number(a.group_rank) > 0 && Number(a.group_pool_size) > 0 ? '<span style="font-size:10px;color:var(--s2p-text-muted)" title="在所属路由分组活跃池内的综合排名">组内 #' + escapeHtml(a.group_rank) + '/' + escapeHtml(a.group_pool_size) + '</span>' : '') +
                  (a.group_leader_score != null ? '<span style="font-size:10px;color:var(--s2p-text-muted)" title="同组健康最高分参考">组顶 ' + escapeHtml(Number(a.group_leader_score).toFixed(1)) + '</span>' : '') +
                  shortboardChipHtml +
                '</div>'
              : '';

            var prioColHtml = (isMissingHold
              ? ('<div><span class="s2p-aq-prio-same">P' + escapeHtml(a.current_priority) + '</span> <span style="font-size:10.5px;color:var(--s2p-text-muted)">(保持)</span></div>')
              : ('<div>' + formatPriorityProjHtml(a.current_priority, a.projected_priority, a.priority_delta) +
                  '<span style="font-size:10.5px;color:var(--s2p-text-muted)">' + escapeHtml(deltaLabel) + '</span></div>')) + ovTierRowHtml;

            var scoreColHtml = isMissingHold
              ? '<span style="font-size:12px;color:var(--s2p-text-muted)">—</span>'
              : '<strong style="font-size:13px;color:' + scoreCol + '">' + escapeHtml(Number(a.dynamic_score || 0).toFixed(1)) + '</strong>';

            var canaryBadgeHtml = '';
            if (a.canary_state && a.canary_state !== 'none') {
              var csStr = String(a.canary_state);
              if (csStr.indexOf('confirming_cb') === 0) {
                canaryBadgeHtml = '<span class="s2p-aq-chip s2p-aq-chip-demote" title="高 TTFT 熔断防抖动连续确认中，期间已先降至 T4 避流">' + escapeHtml(csStr.replace('confirming_cb', '熔断确认')) + '</span>';
              } else if (csStr.indexOf('exploring') === 0 || csStr.indexOf('explore_') === 0) {
                var expLabel = csStr.indexOf('exploring') === 0
                  ? csStr.replace('exploring', '冷启动探索')
                  : (csStr === 'explore_starting' ? '冷启动探索启动'
                    : (csStr === 'explore_graduated' ? '探索已定级'
                      : (csStr === 'explore_aborted' ? '探索中止退避' : '探索窗口到期')));
                canaryBadgeHtml = '<span class="s2p-aq-chip s2p-aq-chip-canary" title="未开定时测速账号冷启动探索状态: ' + escapeHtml(csStr) + '">' + escapeHtml(expLabel) + '</span>';
              } else if (a.hysteresis_status !== 'canary_probing') {
                canaryBadgeHtml = '<span class="s2p-aq-chip s2p-aq-chip-canary" title="金丝雀状态: ' + escapeHtml(csStr) + '">金丝雀:' + escapeHtml(csStr) + '</span>';
              }
            }
            var schedBadgeHtml = '';
            if (a.target_schedulable === false && a.schedulable !== false) {
              schedBadgeHtml = '<span class="s2p-aq-chip s2p-aq-chip-auth" title="高 TTFT 熔断：将同步停用账号调度并在隔离期满后渐进恢复">→停用调度</span>';
            } else if (a.target_schedulable === true && a.schedulable === false) {
              schedBadgeHtml = '<span class="s2p-aq-chip s2p-aq-chip-promote" title="熔断隔离期满：将自动恢复调度并进入低优先级金丝雀渐进恢复">→恢复调度</span>';
            }
            schedBadgeHtml += itvBadges(a, 'overview');
            var action = itvAction(a);
            var verb = { clear_auth_lock: '解锁', force_unbreak_cb: '解熔', manual_undrain: '恢复' }[action] || '处置';
            var accent = action && action !== 'manual_drain' ? ' s2p-aq-itv-chip-' +
              (action === 'manual_undrain' ? 'drain' : itvActions[action][2]) : '';

            var ovIsDeleted = !!(a.is_deleted || a.status === 'deleted');
            var ovAccNameHtml = ovIsDeleted
              ? '<span class="s2p-aq-acc-name-deleted" style="font-weight:600;color:var(--s2p-text-muted);cursor:default" title="该账号已软删除，无法查看实时详情">' + escapeHtml(a.name || ('账号 #' + a.account_id)) + '</span>'
              : '<button type="button" class="s2p-aq-acc-link" data-s2p-sched-open-detail="' + escapeHtml(a.account_id) + '">' + escapeHtml(a.name || ('账号 #' + a.account_id)) + '</button>';

            return '<tr>' +
              '<td>' +
                ovAccNameHtml +
                '<div style="font-size:10.5px;color:var(--s2p-text-muted)">#' + escapeHtml(a.account_id) + ' · ' + escapeHtml(a.platform || '') + (ovIsDeleted ? ' <span class="s2p-aq-chip s2p-aq-chip-other">已删除</span>' : '') + '</div>' +
                renderAccountInlineGroupTagsHtml(a, topo, selectedCan) +
              '</td>' +
              '<td>' + prioColHtml + '</td>' +
              '<td>' + scoreColHtml + '</td>' +
              '<td><div class="s2p-aq-sub-pills">' + subPillsHtml + '</div></td>' +
              '<td>' +
                '<div style="font-weight:600">' + escapeHtml(latVal) + '</div>' +
                '<div style="font-size:10.5px;color:var(--s2p-text-muted)">' + escapeHtml(latSrc + (latAge ? ' · ' + latAge : '')) + '</div>' +
                (a.scheduled_test_pass_rate_pct != null && isFinite(Number(a.scheduled_test_pass_rate_pct))
                  ? '<div style="font-size:10px;color:var(--s2p-text-muted)" title="' + escapeHtml('窗口内全部定时测速通过率' + ((Number(a.scheduled_test_balance_fail_count) || 0) > 0 ? ('（含余额不足失败 ' + a.scheduled_test_balance_fail_count + ' 次；已豁免故障死号误判 / 日评已豁免）') : '')) + '">通过率 ' + escapeHtml(Number(a.scheduled_test_pass_rate_pct).toFixed(1) + '%') + ((Number(a.scheduled_test_balance_fail_count) || 0) > 0 ? (' · 余额错' + escapeHtml(a.scheduled_test_balance_fail_count)) : '') + '</div>'
                  : '') +
              '</td>' +
              '<td>' +
                '<div style="display:flex;flex-wrap:wrap;gap:4px">' +
                  (ovHsMeta ? '<span class="s2p-aq-v2-hs-chip ' + ovHsMeta.cls + '">' + escapeHtml(ovHsMeta.label) + '</span>' : '') +
                  '<span class="s2p-aq-chip ' + hyst.cls + '">' + escapeHtml(hyst.label) + '</span>' +
                  schedBadgeHtml +
                  canaryBadgeHtml +
                  (a.probe_recommended ? '<span class="s2p-aq-probe-pill"><span class="s2p-aq-probe-dot"></span>待复检</span>' : '') +
                '</div>' +
              '</td>' +
              '<td class="s2p-aq-grp-td-op">' +
                '<div class="s2p-aq-itv-op-stack">' + renderAccountPinButtonHtml(a, ovIsDeleted) +
                (ovIsDeleted ? '' : itvButton('overview', verb, 's2p-aq-itv-t2-btn' + accent, a.account_id, !action || itvBlocked(a) || state.authPaused)) + '</div>' +
              '</td>' +
            '</tr>';
          }).join('');

      return missingWarnHtml + kpiHtml +
        '<div class="s2p-aq-eval-table-wrap">' +
          '<table class="s2p-aq-eval-table">' +
            '<thead><tr><th class="s2p-aq-grp-th-acc">账号 / 平台 / 分组</th><th>当前 P → 建议 P</th><th>动态分</th><th>5 维子分</th><th>LatencyMS 来源</th><th>滞回 / 状态</th><th class="s2p-aq-grp-th-op">操作</th></tr></thead>' +
            '<tbody>' + rowsHtml + '</tbody>' +
          '</table>' +
        '</div>';
    }

    function renderSchedOverviewTabHtml() {
      var ov = sched.overviewData;
      if (sched.overviewLoading && !ov) {
        return '<section id="s2p-grp-topology-band" class="s2p-aq-grp-band" data-s2p-grp-collapsed="0" aria-label="分组 SLA 容量拓扑加载中">' +
          '<div class="s2p-aq-grp-band-head">' +
            '<span class="s2p-aq-grp-band-title">分组 SLA 容量拓扑</span>' +
          '</div>' +
          '<div class="s2p-aq-grp-grid">' +
            '<div class="s2p-aq-grp-skeleton-card"></div>' +
            '<div class="s2p-aq-grp-skeleton-card"></div>' +
          '</div>' +
        '</section>' +
        '<div class="s2p-aq-empty-box">正在加载全池动态评分与优先级投影...</div>';
      }
      if (sched.overviewError && !ov) {
        return '<div class="s2p-aq-empty-box">' +
          '<div style="margin-bottom:8px">' + escapeHtml(sched.overviewError) + '</div>' +
          '<button type="button" class="s2p-aq-btn" data-s2p-ov-refresh="1">重新加载</button>' +
        '</div>';
      }
      if (!ov) {
        return '<div class="s2p-aq-empty-box">暂无动态评分数据</div>';
      }

      var modeBadge = ov.mode === 'auto'
        ? '<span class="s2p-aq-badge s2p-aq-badge-healthy"><span class="s2p-aq-dot"></span><span>自动同步 Auto</span></span>'
        : '<span class="s2p-aq-badge s2p-aq-badge-insufficient"><span class="s2p-aq-dot-hollow"></span><span>只读预演 Dry-Run</span></span>';
      var readyBadge = ov.mode === 'auto'
        ? (ov.auto_apply_ready
            ? '<span class="s2p-aq-chip s2p-aq-chip-promote">后台凭据就绪</span>'
            : '<span class="s2p-aq-chip s2p-aq-chip-429">未配置 Admin API Key（已自动降级预演，请到系统设置填写）</span>')
        : '';

      var liveApplyControl = sched.applying
        ? '<button type="button" class="s2p-aq-btn s2p-aq-btn-primary" disabled>同步执行中...</button>'
        : (sched.confirmApplyLive
            ? '<div class="s2p-aq-sp-danger-wrap">' +
                '<button type="button" class="s2p-aq-btn s2p-aq-btn-danger-solid" data-s2p-apply-live-confirm="1">确认写入 Sub2API？</button>' +
                '<button type="button" class="s2p-aq-btn" data-s2p-apply-live-cancel="1">取消</button>' +
              '</div>'
            : '<button type="button" class="s2p-aq-btn s2p-aq-btn-primary" data-s2p-apply-live-start="1">立即应用优先级到 Sub2API</button>');

      var algVerOv = getOverviewEngineVersion(ov);
      var algVerBadge = algVerOv === 'v1'
        ? '<span class="s2p-aq-alg-badge s2p-aq-alg-badge-v1" title="兼容回滚模式：v1 连续非线性曲线">引擎 v1 · 兼容曲线</span>'
        : '<span class="s2p-aq-alg-badge s2p-aq-alg-badge-v2" title="绿地重构引擎：组内平顶聚簇 + 6 档离散槽位 + 非对称驻留防抖 + 有界金丝雀">引擎 v2 · 分组离散调度</span>';

      var applyBarHtml =
        '<div class="s2p-aq-apply-bar">' +
          '<div style="display:flex;align-items:center;flex-wrap:wrap;gap:6px">' + algVerBadge + modeBadge + readyBadge + '</div>' +
          '<div style="display:flex;align-items:center;flex-wrap:wrap;gap:6px">' +
            '<button type="button" class="s2p-aq-btn" data-s2p-ov-refresh="1"' + (sched.overviewLoading ? ' disabled' : '') + '>↻ 刷新</button>' +
            '<button type="button" class="s2p-aq-btn" data-s2p-apply-dry="1"' + (sched.applying ? ' disabled' : '') + '>预演同步 (Dry-Run)</button>' +
            liveApplyControl +
          '</div>' +
        '</div>';

      // Active dimensions strip + hard guardrail badge
      var ovCfg = (ov.config_snapshot && typeof ov.config_snapshot === 'object')
        ? ov.config_snapshot
        : (state.config && state.config.scoring ? state.config.scoring : DEFAULT_SCORING_CONFIG);
      var ovEff = computeEffectiveWeights(ovCfg);
      var activeDimPillsHtml = DIMENSION_DEFS.map(function (def) {
        if (!ovEff.dims[def.key]) {
          return '<span class="s2p-aq-ov-dim-pill s2p-aq-ov-dim-pill-off">' + escapeHtml(def.shortLabel) + ' 关</span>';
        }
        return '<span class="s2p-aq-ov-dim-pill">' +
          '<span class="s2p-aq-dot" style="background:' + def.color + '"></span>' +
          escapeHtml(def.label + ' ' + Math.round(ovEff.pct[def.key]) + '%') +
        '</span>';
      }).join('');
      var dimsBarHtml =
        '<div class="s2p-aq-ov-dims-bar">' +
          '<span class="s2p-aq-ov-dims-label">生效维度:</span>' +
          '<div class="s2p-aq-ov-dims-pills">' + activeDimPillsHtml + '</div>' +
          '<span class="s2p-aq-ov-shield-pill" title="error/disabled 状态、401/403 鉴权失效及实时限流/过载账号始终强制隔离">🛡 硬护栏常驻</span>' +
        '</div>';

      var resultBannerHtml = '';
      if (sched.applyError) {
        resultBannerHtml =
          '<div class="s2p-aq-apply-result s2p-aq-apply-result-err" data-s2p-apply-result="1">' +
            '<div class="s2p-aq-apply-result-head">' +
              '<div><strong>⚠ 同步失败：</strong>' + escapeHtml(sched.applyError) + '</div>' +
              '<button type="button" class="s2p-aq-apply-dismiss-btn" data-s2p-apply-dismiss="1" aria-label="关闭同步结果">×</button>' +
            '</div>' +
          '</div>';
      } else if (sched.applyResult) {
        var r = sched.applyResult;
        var rs = r.summary || {};
        var isDry = !!r.dry_run;
        var cls = isDry ? 's2p-aq-apply-result-dry' : ((rs.failed || 0) > 0 ? 's2p-aq-apply-result-err' : 's2p-aq-apply-result-ok');
        var title = isDry
          ? ('预演完成（未写入 Sub2API）：计划变更 ' + (rs.dry_run_planned || 0) + ' 个，跳过 ' + (rs.skipped || 0) + ' 个')
          : ('优先级已同步至 Sub2API：成功 ' + (rs.applied || 0) + ' 个，跳过 ' + (rs.skipped || 0) + ' 个，失败 ' + (rs.failed || 0) + ' 个');
        var activeChanges = (r.changes || []).filter(function (c) { return c.status !== 'skipped'; }).slice(0, 8);
        var changesHtml = activeChanges.length > 0
          ? '<div class="s2p-aq-apply-changes-list">' + activeChanges.map(function (c) {
              var schedTxt = c.schedulable_changed
                ? (' · 调度:' + (c.new_schedulable ? '开' : '关'))
                : '';
              var stLabel = c.status === 'partial_failed' ? '部分生效' : c.status;
              return '<span>#' + c.account_id + ' ' + escapeHtml(c.account_name || '') + ': P' + c.old_priority + '→P' + c.new_priority + schedTxt + ' [' + escapeHtml(stLabel) + ']</span>';
            }).join('') + '</div>'
          : '';
        resultBannerHtml =
          '<div class="s2p-aq-apply-result ' + cls + '" data-s2p-apply-result="1">' +
            '<div class="s2p-aq-apply-result-head">' +
              '<strong>' + escapeHtml(title) + '</strong>' +
              '<button type="button" class="s2p-aq-apply-dismiss-btn" data-s2p-apply-dismiss="1" aria-label="关闭同步结果">×</button>' +
            '</div>' +
            changesHtml +
            renderResponseWarningsHtml(r.persistence_warnings, r.guardrail_warnings) +
          '</div>';
      }

      var filterCtx = filterOverviewAccounts(ov);
      var topologyBandHtml = renderGroupTopologyBandHtml(ov, filterCtx);
      var activeFilterBarHtml = '<div class="s2p-aq-grp-filter-slot" data-s2p-grp-active-filter-slot="1">' + renderActiveGroupFilterBarHtml(filterCtx) + '</div>';

      return applyBarHtml + dimsBarHtml + resultBannerHtml +
        topologyBandHtml +
        renderSchedSearchBarHtml('overview', sched.overviewSearch, filterCtx.filteredAccs.length, filterCtx.groupAccs.length) +
        activeFilterBarHtml +
        '<div class="s2p-aq-sched-results" data-s2p-sched-results="overview">' +
          renderSchedOverviewResultsHtml(ov, filterCtx.allAccs, filterCtx.filteredAccs, filterCtx) +
        '</div>';
    }

    function onSchedPanelInput(e) {
      var target = e.target;
      if (!target || typeof target.getAttribute !== 'function') return;
      var searchTab = target.getAttribute('data-s2p-sched-search');
      if (searchTab === 'daily') {
        sched.dailySearch = target.value || '';
        updateSchedResultsInPlace('daily');
        return;
      }
      if (searchTab === 'overview') {
        sched.overviewSearch = target.value || '';
        updateSchedResultsInPlace('overview');
      }
    }

    function onSchedPanelKeyDown(e) {
      if ((e.key==='Enter'||e.key===' ') && e.target && e.target.tagName==='DIV' && e.target.hasAttribute('data-s2p-grp-select')) {
        e.preventDefault(); e.target.click(); return;
      }
      if (e.key === 'Enter' && e.target && e.target.hasAttribute && e.target.hasAttribute('data-s2p-audit-account')) {
        setAuditAccount(e.target.value);
        return loadAuditList(true, false);
      }
      if (!sched.open || !sched.finExportOpen) return;
      var menu = sched.el && sched.el.querySelector('#s2p-fin-export-menu');
      if (!menu) return;
      var k = e.key;
      if (k === 'Tab') {
        sched.finExportOpen = false;
        updateFinExportUIInPlace();
        return;
      }
      if (k !== 'ArrowDown' && k !== 'ArrowUp' && k !== 'Home' && k !== 'End') return;
      var allItems = menu.querySelectorAll('[role="menuitem"]');
      var enabled = [];
      for (var i = 0; i < allItems.length; i++) {
        if (!allItems[i].disabled) enabled.push(allItems[i]);
      }
      if (enabled.length === 0) return;
      if (typeof e.preventDefault === 'function') e.preventDefault();
      var curIdx = enabled.indexOf(document.activeElement);
      var nextIdx = 0;
      if (k === 'Home') nextIdx = 0;
      else if (k === 'End') nextIdx = enabled.length - 1;
      else if (k === 'ArrowDown') nextIdx = curIdx >= 0 ? ((curIdx + 1) % enabled.length) : 0;
      else if (k === 'ArrowUp') nextIdx = curIdx >= 0 ? ((curIdx - 1 + enabled.length) % enabled.length) : (enabled.length - 1);
      if (enabled[nextIdx] && typeof enabled[nextIdx].focus === 'function') {
        enabled[nextIdx].focus();
      }
    }

    function onSchedPanelMouseOver(e) {
      if (!sched.open || sched.tab !== 'daily' || sched.periodPreset === 'single') return;
      var target = e.target;
      if (!target || typeof target.closest !== 'function') return;
      var dayBtn = target.closest('.s2p-aq-trend-day[data-s2p-jump-date]');
      if (!dayBtn) return;
      var dt = dayBtn.getAttribute('data-s2p-jump-date');
      if (dt && dt !== sched.finTrendTipDate) {
        showFinTrendTip(dayBtn, dt);
      }
    }

    function onSchedPanelMouseOut(e) {
      if (!sched.finTrendTipDate) return;
      var target = e.target;
      if (!target || typeof target.closest !== 'function') return;
      var dayBtn = target.closest('.s2p-aq-trend-day[data-s2p-jump-date]');
      if (!dayBtn) return;
      var rel = e.relatedTarget;
      if (rel && typeof dayBtn.contains === 'function' && dayBtn.contains(rel)) return;
      hideFinTrendTip(false);
    }

    function onSchedPanelFocusIn(e) {
      if (!sched.open || sched.tab !== 'daily' || sched.periodPreset === 'single') return;
      var target = e.target;
      if (!target || typeof target.closest !== 'function') return;
      var dayBtn = target.closest('.s2p-aq-trend-day[data-s2p-jump-date]');
      if (!dayBtn) return;
      var dt = dayBtn.getAttribute('data-s2p-jump-date');
      if (dt) showFinTrendTip(dayBtn, dt);
    }

    function onSchedPanelFocusOut(e) {
      if (!sched.finTrendTipDate) return;
      var target = e.target;
      if (!target || typeof target.closest !== 'function') return;
      var dayBtn = target.closest('.s2p-aq-trend-day[data-s2p-jump-date]');
      if (!dayBtn) return;
      hideFinTrendTip(false);
    }

    function onSchedPanelScroll() {
      if (sched.finTrendTipDate) hideFinTrendTip(false);
    }

    function onSchedPanelClick(e) {
      var target = e.target;
      if (!target || typeof target.closest !== 'function') return;
      if (watchdogClick(e, target)) return;
      if (target === sched.el || target.closest('[data-s2p-sched-close]')) {
        closeSchedPanel();
        return;
      }
      if (sched.finExportOpen && !target.closest('.s2p-aq-fin-export-wrap')) {
        sched.finExportOpen = false;
        updateFinExportUIInPlace();
      }
      if (target.closest('[data-s2p-fin-toast-close]')) {
        dismissFinToast();
        return;
      }
      var finExpToggle = target.closest('[data-s2p-fin-export-toggle]');
      if (finExpToggle) {
        if (!finExpToggle.disabled && !sched.finExportBusy) {
          sched.finExportOpen = !sched.finExportOpen;
          updateFinExportUIInPlace();
          if (sched.finExportOpen) focusFirstFinExportItem();
        }
        return;
      }
      var finExpItem = target.closest('[data-s2p-fin-export-type]');
      if (finExpItem) {
        if (!finExpItem.disabled) {
          runFinOpsExport(finExpItem.getAttribute('data-s2p-fin-export-type'));
        }
        return;
      }
      var finViewBtn = target.closest('[data-s2p-fin-view]');
      if (finViewBtn) {
        var nextFinView = finViewBtn.getAttribute('data-s2p-fin-view');
        if (nextFinView && (nextFinView === 'accounts' || nextFinView === 'groups' || nextFinView === 'models') && nextFinView !== sched.finView) {
          sched.finView = nextFinView;
          updateSchedResultsInPlace('daily');
        }
        return;
      }
      var finRiskBtn = target.closest('[data-s2p-fin-risk-only]');
      if (finRiskBtn) {
        if (!finRiskBtn.disabled) {
          sched.finRiskOnly = !sched.finRiskOnly;
          updateSchedResultsInPlace('daily');
        }
        return;
      }
      var finSortDirBtn = target.closest('[data-s2p-fin-sort-dir]');
      if (finSortDirBtn) {
        var fv = sched.finView || 'accounts';
        if (!sched.finSortDir) sched.finSortDir = { accounts: 'desc', groups: 'desc', models: 'desc' };
        sched.finSortDir[fv] = sched.finSortDir[fv] === 'asc' ? 'desc' : 'asc';
        updateSchedResultsInPlace('daily');
        return;
      }
      if (target.closest('[data-s2p-fin-reset-filters]')) {
        sched.finRiskOnly = false;
        sched.dailySearch = '';
        sched.dailyTierFilter = 'all';
        var dInp = sched.el && sched.el.querySelector('[data-s2p-sched-search="daily"]');
        if (dInp) dInp.value = '';
        updateSchedResultsInPlace('daily');
        return;
      }
      if (target.closest('[data-s2p-grp-toast-close]')) {
        dismissGroupPinToast();
        renderSchedPanel();
        return;
      }
      if (target.closest('[data-s2p-grp-toggle-band]')) {
        clearGroupBandFlash();
        sched.groupTopologyCollapsed = !sched.groupTopologyCollapsed;
        renderSchedPanel();
        return;
      }
      var grpOnlyAbnBtn = target.closest('[data-s2p-grp-only-abnormal]');
      if (grpOnlyAbnBtn) {
        if (!grpOnlyAbnBtn.disabled) {
          clearGroupBandFlash();
          sched.groupTopologyOnlyAbnormal = !sched.groupTopologyOnlyAbnormal;
          renderSchedPanel();
        }
        return;
      }
      if (target.closest('[data-s2p-grp-toggle-more]')) {
        clearGroupBandFlash();
        sched.groupTopologyShowAllHealthy = !sched.groupTopologyShowAllHealthy;
        renderSchedPanel();
        return;
      }
      if (target.closest('[data-s2p-grp-clear-filter]')) {
        clearGroupBandFlash();
        sched.overviewGroupFilter = null;
        renderSchedPanel();
        return;
      }
      if (target.closest('[data-s2p-grp-reset-all-filters]')) {
        clearGroupBandFlash();
        sched.overviewGroupFilter = null;
        sched.overviewSearch = '';
        renderSchedPanel();
        return;
      }
      var openSla=target.closest('[data-s2p-grp-open-sla]');
      if(openSla){
        e.stopPropagation();
        var key=openSla.getAttribute('data-s2p-grp-open-sla');
        Promise.all([apiFetch('/config'),apiFetch('/alerts/config',{ignore404:true}).catch(function(){return null;})]).then(function(res){
          if(!state.mounted||!sched.open)return;
          if(res[1])applyAlertConfigResponse(res[1]);
          slaOpen(key,'atomic',res[0],openSla);
        }).catch(function(err){showGroupPinToast('err',err.message);});
        return;
      }
      var grpSelectBtn = target.closest('[data-s2p-grp-select]');
      if (grpSelectBtn) {
        var gKey = grpSelectBtn.getAttribute('data-s2p-grp-select');
        if (gKey) {
          clearGroupBandFlash();
          var curCan = sched.overviewGroupFilter ? canonicalizeGroupKeyForMatch(sched.overviewGroupFilter) : '';
          var nextCan = canonicalizeGroupKeyForMatch(gKey);
          sched.overviewGroupFilter = (curCan && curCan === nextCan) ? null : gKey;
          renderSchedPanel();
        }
        return;
      }
      var grpPinBtn = target.closest('[data-s2p-grp-pin-id]');
      if (grpPinBtn) {
        if (!grpPinBtn.disabled) {
          clearGroupBandFlash();
          var pinId = grpPinBtn.getAttribute('data-s2p-grp-pin-id');
          var curPinned = grpPinBtn.getAttribute('data-s2p-grp-pinned') === '1';
          var pinName = grpPinBtn.getAttribute('data-s2p-grp-pin-name') || '';
          toggleAccountPin(pinId, !curPinned, pinName);
        }
        return;
      }
      if (target.closest('[data-s2p-alert-jump-tab]')) {
        clearFinOpsTransientState({ removeTip: true });
        sched.tab = 'alerts';
        sched.confirmApplyLive = false;
        renderSchedPanel();
        try {
          var alertTabEl = sched.el && sched.el.querySelector('[data-s2p-sched-tab="alerts"]');
          if (alertTabEl && typeof alertTabEl.scrollIntoView === 'function') {
            alertTabEl.scrollIntoView({ inline: 'nearest', block: 'nearest' });
          }
        } catch (_) {}
        loadAlertHistory(true, false);
        return;
      }
      var alertStBtn = target.closest('[data-s2p-alert-h-status]');
      if (alertStBtn) {
        var nextAlertSt = alertStBtn.getAttribute('data-s2p-alert-h-status') || 'all';
        if (nextAlertSt !== alerts.histStatus) {
          alerts.histStatus = nextAlertSt;
          loadAlertHistory(true, false);
        }
        return;
      }
      if (target.closest('[data-s2p-alert-h-refresh]')) {
        loadAlertConfig(true);
        loadAlertHistory(true, false);
        return;
      }
      if (target.closest('[data-s2p-alert-h-reset]')) {
        alerts.histStatus = 'all';
        alerts.histEventType = 'all';
        loadAlertHistory(true, false);
        return;
      }
      if (target.closest('[data-s2p-alert-h-more]')) {
        loadAlertHistory(false, true);
        return;
      }
      var alertToggleBtn = target.closest('[data-s2p-alert-h-toggle]');
      if (alertToggleBtn) {
        var did = alertToggleBtn.getAttribute('data-s2p-alert-h-toggle');
        if (did) {
          if (alerts.histExpanded[did]) delete alerts.histExpanded[did];
          else alerts.histExpanded[did] = true;
          renderSchedPanel();
        }
        return;
      }
      if (target.closest('[data-s2p-alert-goto-settings]')) {
        closeSchedPanel();
        navigateToRoute(HOST_DOM.routes.settings, SETTINGS_HASH);
        pendingScrollToAlertCard = true;
        return;
      }
      var tabBtn = target.closest('[data-s2p-sched-tab]');
      if (tabBtn) {
        var nextTab = tabBtn.getAttribute('data-s2p-sched-tab');
        if (nextTab && nextTab !== sched.tab) {
          sched.reqSeq += 1;
          sched.auditReqSeq += 1;
          alerts.histReqSeq += 1;
          if (sched.abortController) {
            try { sched.abortController.abort(); } catch (_) {}
            sched.abortController = null;
          }
          if (sched.auditAbortController) {
            try { sched.auditAbortController.abort(); } catch (_) {}
            sched.auditAbortController = null;
          }
          if (alerts.histAbortController) {
            try { alerts.histAbortController.abort(); } catch (_) {}
            alerts.histAbortController = null;
          }
          clearSchedLoadingFlags();
          clearFinOpsTransientState({ removeTip: true });
          alerts.histLoading = false;
          alerts.histLoadingMore = false;
          sched.pendingIntervention = null;
          sched.tab = nextTab;
          sched.confirmApplyLive = false;
          renderSchedPanel();
          if (nextTab === 'alerts') {
            try {
              var nextTabEl = sched.el && sched.el.querySelector('[data-s2p-sched-tab="alerts"]');
              if (nextTabEl && typeof nextTabEl.scrollIntoView === 'function') {
                nextTabEl.scrollIntoView({ inline: 'end', block: 'nearest' });
              }
            } catch (_) {}
            loadAlertHistory(false, false);
          } else if (nextTab === 'daily') {
            if (sched.periodPreset === 'single' ? !sched.dailyData : !sched.periodData) {
              loadActiveEvalReport(false);
            } else loadWatchdog(false);
          } else if (nextTab === 'overview') {
            if (!sched.overviewData) loadScoringOverview(false);
          } else if (nextTab === 'audit') {
            if (!sched.auditData) loadAuditList(false, false);
          }
        }
        return;
      }
      var itv = target.closest('[data-s2p-itv-overview]');
      if (itv) {
        var itvId = itv.getAttribute('data-s2p-itv-overview');
        var acc = (sched.overviewData.accounts || []).filter(function (a) { return String(a.account_id) === itvId; })[0];
        if (acc) openIntervention(acc, itvAction(acc), itv);
        return;
      }
      if (target.closest('[data-s2p-audit-clear-account]') || target.closest('[data-s2p-audit-search]')) {
        setAuditAccount(target.closest('[data-s2p-audit-clear-account]') ? '' : sched.el.querySelector('[data-s2p-audit-account]').value);
        return loadAuditList(true, false);
      }
      var auditTriggerBtn = target.closest('[data-s2p-audit-trigger]');
      if (auditTriggerBtn) {
        var nextTrig = auditTriggerBtn.getAttribute('data-s2p-audit-trigger') || 'all';
        if (nextTrig !== sched.auditTrigger) {
          sched.auditTrigger = nextTrig;
          sched.auditDefaultExpandedDone = false;
          loadAuditList(true, false);
        }
        return;
      }
      if (target.closest('[data-s2p-audit-toggle-real]')) {
        sched.auditOnlyReal = !sched.auditOnlyReal;
        renderSchedPanel();
        return;
      }
      if (target.closest('[data-s2p-audit-toggle-issues]')) {
        sched.auditOnlyIssues = !sched.auditOnlyIssues;
        renderSchedPanel();
        return;
      }
      if (target.closest('[data-s2p-audit-refresh]')) {
        loadAuditList(true, false);
        return;
      }
      if (target.closest('[data-s2p-audit-reset-filters]')) {
        var trigChanged = sched.auditTrigger !== 'all' || sched.auditAccount;
        if (trigChanged) setAuditAccount('');
        sched.auditTrigger = 'all';
        sched.auditOnlyReal = false;
        sched.auditOnlyIssues = false;
        if (trigChanged) {
          sched.auditDefaultExpandedDone = false;
          loadAuditList(true, false);
        } else {
          renderSchedPanel();
        }
        return;
      }
      if (target.closest('[data-s2p-audit-load-more]')) {
        loadAuditList(false, true);
        return;
      }
      if (target.closest('[data-s2p-audit-dismiss-banner]')) {
        sched.auditBanner = null;
        renderSchedPanel();
        return;
      }
      var copyRunBtn = target.closest('[data-s2p-audit-copy-run]');
      if (copyRunBtn) {
        if (typeof e.stopPropagation === 'function') e.stopPropagation();
        copyAuditRunId(copyRunBtn.getAttribute('data-s2p-audit-copy-run'));
        return;
      }
      var jumpRunBtn = target.closest('[data-s2p-audit-jump-run]');
      if (jumpRunBtn) {
        if (typeof e.stopPropagation === 'function') e.stopPropagation();
        jumpToAuditRunCard(jumpRunBtn.getAttribute('data-s2p-audit-jump-run'));
        return;
      }
      var rbBatchBtn = target.closest('[data-s2p-rb-preview-batch]');
      if (rbBatchBtn) {
        if (typeof e.stopPropagation === 'function') e.stopPropagation();
        if (!rbBatchBtn.disabled) {
          var bRunId = rbBatchBtn.getAttribute('data-s2p-rb-preview-batch');
          openRollbackModal(bRunId, [], '整批回滚 · #' + formatAuditShortRunId(bRunId), rbBatchBtn);
        }
        return;
      }
      var rbRowBtn = target.closest('[data-s2p-rb-preview-row]');
      if (rbRowBtn) {
        if (typeof e.stopPropagation === 'function') e.stopPropagation();
        if (!rbRowBtn.disabled) {
          var rRunId = rbRowBtn.getAttribute('data-s2p-rb-preview-row');
          var rAccId = parseInt(rbRowBtn.getAttribute('data-s2p-rb-account-id'), 10);
          var rAccName = rbRowBtn.getAttribute('data-s2p-rb-account-name') || ('账号 #' + rAccId);
          openRollbackModal(rRunId, [rAccId], '单号回滚 · ' + rAccName + ' #' + rAccId, rbRowBtn);
        }
        return;
      }
      var toggleCardBtn = target.closest('[data-s2p-audit-toggle-card]');
      if (toggleCardBtn) {
        var tRunId = toggleCardBtn.getAttribute('data-s2p-audit-toggle-card');
        if (tRunId) {
          if (sched.auditExpandedRuns[tRunId]) {
            delete sched.auditExpandedRuns[tRunId];
          } else {
            sched.auditExpandedRuns[tRunId] = true;
          }
          renderSchedPanel();
        }
        return;
      }
      var presetBtn = target.closest('[data-s2p-period-preset]');
      if (presetBtn) {
        var nextPreset = presetBtn.getAttribute('data-s2p-period-preset');
        if (nextPreset && nextPreset !== sched.periodPreset) {
          hideFinTrendTip(false);
          sched.finExportOpen = false;
          sched.periodPreset = nextPreset;
          sched.periodError = null;
          sched.periodExpandedIds = Object.create(null);
          if (nextPreset === 'custom') {
            if (!sched.periodEndDate) {
              sched.periodEndDate = (sched.periodData && sched.periodData.end_date) || sched.dailyDate || formatLocalDateYmd(new Date());
            }
            if (!sched.periodStartDate) {
              sched.periodStartDate = (sched.periodData && sched.periodData.start_date) || shiftDateYmd(sched.periodEndDate, -6);
            }
            loadPeriodReport(false);
          } else if (nextPreset === 'single') {
            loadDailyDatesAndReport(false);
          } else {
            loadPeriodReport(false);
          }
        }
        return;
      }
      if (target.closest('[data-s2p-period-custom-query]')) {
        var startEl = sched.el && sched.el.querySelector('[data-s2p-period-start-input="1"]');
        var endEl = sched.el && sched.el.querySelector('[data-s2p-period-end-input="1"]');
        if (startEl && startEl.value) sched.periodStartDate = startEl.value;
        if (endEl && endEl.value) sched.periodEndDate = endEl.value;
        loadPeriodReport(false);
        return;
      }
      var clearBtn = target.closest('[data-s2p-sched-search-clear]');
      if (clearBtn) {
        var cTab = clearBtn.getAttribute('data-s2p-sched-search-clear');
        if (cTab === 'daily') {
          sched.dailySearch = '';
        } else if (cTab === 'overview') {
          sched.overviewSearch = '';
        }
        var inp = sched.el && sched.el.querySelector('[data-s2p-sched-search="' + cTab + '"]');
        if (inp) {
          inp.value = '';
          if (typeof inp.focus === 'function') inp.focus();
        }
        updateSchedResultsInPlace(cTab);
        return;
      }
      var jumpBtn = target.closest('[data-s2p-jump-date]');
      if (jumpBtn) {
        var jumpDate = jumpBtn.getAttribute('data-s2p-jump-date');
        if (jumpDate && /^\d{4}-\d{2}-\d{2}$/.test(jumpDate)) {
          hideFinTrendTip(false);
          sched.finExportOpen = false;
          sched.periodPreset = 'single';
          sched.dailyDate = jumpDate;
          loadDailyDatesAndReport(false);
        }
        return;
      }
      var expandBtn = target.closest('[data-s2p-period-expand]');
      if (expandBtn) {
        var expId = expandBtn.getAttribute('data-s2p-period-expand');
        if (expId) {
          if (sched.periodExpandedIds[expId]) {
            delete sched.periodExpandedIds[expId];
          } else {
            sched.periodExpandedIds[expId] = true;
          }
          updateSchedResultsInPlace('daily');
        }
        return;
      }
      var tierBtn = target.closest('[data-s2p-daily-tier]');
      if (tierBtn) {
        var tk = tierBtn.getAttribute('data-s2p-daily-tier');
        sched.dailyTierFilter = (sched.dailyTierFilter === tk && tk !== 'all') ? 'all' : tk;
        updateSchedResultsInPlace('daily');
        return;
      }
      var dateChip = target.closest('[data-s2p-daily-date-chip]');
      if (dateChip) {
        var dStr = dateChip.getAttribute('data-s2p-daily-date-chip');
        if (dStr && dStr !== sched.dailyDate) {
          sched.dailyDate = dStr;
          loadDailyDatesAndReport(false);
        }
        return;
      }
      if (target.closest('[data-s2p-daily-refresh]')) {
        loadActiveEvalReport(true);
        return;
      }
      if (target.closest('[data-s2p-ov-refresh]')) {
        loadScoringOverview(true);
        return;
      }
      if (target.closest('[data-s2p-apply-dismiss]')) {
        sched.applyResult = null;
        sched.applyError = null;
        renderSchedPanel();
        return;
      }
      if (target.closest('[data-s2p-apply-dry]')) {
        runSchedulingApply(true);
        return;
      }
      if (target.closest('[data-s2p-apply-live-start]')) {
        sched.confirmApplyLive = true;
        renderSchedPanel();
        return;
      }
      if (target.closest('[data-s2p-apply-live-cancel]')) {
        sched.confirmApplyLive = false;
        renderSchedPanel();
        return;
      }
      if (target.closest('[data-s2p-apply-live-confirm]')) {
        runSchedulingApply(false);
        return;
      }
      var detailBtn = target.closest('[data-s2p-sched-open-detail]');
      if (detailBtn) {
        var aid = detailBtn.getAttribute('data-s2p-sched-open-detail');
        if (aid) {
          closeSchedPanel();
          focusAccountRow(aid);
          openDiagnosticDrawer(aid);
        }
      }
    }

    function onSchedPanelChange(e) {
      var target = e.target;
      if (!target || typeof target.getAttribute !== 'function') return;
      if (target.getAttribute('data-s2p-daily-date-input') === '1') {
        var v = target.value;
        if (v && /^\d{4}-\d{2}-\d{2}$/.test(v) && v !== sched.dailyDate) {
          sched.dailyDate = v;
          loadDailyDatesAndReport(false);
        }
        return;
      }
      if (target.getAttribute('data-s2p-period-start-input') === '1') {
        sched.periodStartDate = target.value || '';
        return;
      }
      if (target.getAttribute('data-s2p-period-end-input') === '1') {
        sched.periodEndDate = target.value || '';
        return;
      }
      if (target.getAttribute('data-s2p-fin-sort') === '1') {
        var nextSort = target.value || 'gross_margin';
        var curView = sched.finView || 'accounts';
        if (!sched.finSortBy) sched.finSortBy = { accounts: 'score', groups: 'gross_margin', models: 'gross_margin' };
        sched.finSortBy[curView] = nextSort;
        updateSchedResultsInPlace('daily');
        return;
      }
      if (target.getAttribute('data-s2p-alert-h-event') === '1') {
        var nextEv = target.value || 'all';
        if (nextEv !== alerts.histEventType) {
          alerts.histEventType = nextEv;
          loadAlertHistory(true, false);
        }
      }
    }

    /* -------------------- Threshold Settings Modal -------------------- */

    function openConfigModal() {
      hideTooltip();
      closePopover();
      state.modalOpen = true;
      renderConfigModal(state.config, null, false);
      apiFetch('/config').then(function (data) {
        if (!state.mounted || !state.modalOpen || (data && state.config.config_version > (data.config_version || 0))) return;
        state.config = mergeConfig(data);
        renderConfigModal(state.config, null, false);
      }).catch(function () {});
    }

    function closeConfigModal() {
      state.modalOpen = false;
      if (state.modalEl) {
        state.modalEl.remove();
        state.modalEl = null;
      }
    }

    function renderConfigModal(cfg, errMsg, saving) {
      var portal = ensurePortal();
      if (!state.modalEl || !state.modalEl.isConnected) {
        state.modalEl = document.createElement('div');
        state.modalEl.className = 's2p-aq-modal-backdrop';
        state.modalEl.setAttribute('data-s2p-plugin', PLUGIN_ID);
        state.modalEl.addEventListener('click', onModalClick);
        state.modalEl.addEventListener('submit', onModalSubmit);
        portal.appendChild(state.modalEl);
      }

      var winOptions = WINDOWS.map(function (w) {
        return '<option value="' + w + '"' + (cfg.default_window === w ? ' selected' : '') + '>' + escapeHtml(WINDOW_LABELS[w] + ' (' + w + ')') + '</option>';
      }).join('');

      var rel = (cfg.scoring && cfg.scoring.reliability) ? cfg.scoring.reliability : DEFAULT_SCORING_CONFIG.reliability;
      var exemptChecked = rel.exempt_non_upstream !== false;
      var errWeightInputsHtml = RELIABILITY_WEIGHT_FIELDS.map(function (rf) {
        var val = rel[rf.key] != null && isFinite(Number(rel[rf.key])) ? rel[rf.key] : DEFAULT_SCORING_CONFIG.reliability[rf.key];
        return '<div class="s2p-aq-field">' +
          '<label for="s2p-cfg-' + rf.key + '" title="' + escapeHtml(rf.hint) + '">' + escapeHtml(rf.label) + '</label>' +
          '<input id="s2p-cfg-' + rf.key + '" name="' + rf.key + '" type="number" min="0" max="20" step="0.25" class="s2p-aq-input" value="' + escapeHtml(val) + '" />' +
        '</div>';
      }).join('');

      state.modalEl.innerHTML =
        '<div class="s2p-aq-modal" role="dialog" aria-label="账号质量阈值设置">' +
          '<div class="s2p-aq-modal-head">' +
            '<span class="s2p-aq-modal-title">账号质量监控 · 阈值与偏好设置</span>' +
            '<button type="button" class="s2p-aq-close-btn" data-s2p-modal-close="1" aria-label="关闭">×</button>' +
          '</div>' +
          '<form class="s2p-aq-modal-body" data-s2p-config-form="1">' +
            (errMsg ? '<div class="s2p-aq-form-err">' + escapeHtml(errMsg) + '</div>' : '') +
            '<div class="s2p-aq-form-group">' +
              '<div class="s2p-aq-form-section-title">采集与展示偏好</div>' +
              '<div class="s2p-aq-form-grid">' +
                '<div class="s2p-aq-field">' +
                  '<label for="s2p-cfg-win">默认统计窗口</label>' +
                  '<select id="s2p-cfg-win" name="default_window" class="s2p-aq-select">' + winOptions + '</select>' +
                '</div>' +
                '<div class="s2p-aq-field">' +
                  '<label for="s2p-cfg-refresh">自动刷新秒数 (0=关闭, 10~300)</label>' +
                  '<input id="s2p-cfg-refresh" name="auto_refresh_seconds" type="number" min="0" max="300" step="1" class="s2p-aq-input" value="' + escapeHtml(cfg.auto_refresh_seconds) + '" />' +
                '</div>' +
                '<div class="s2p-aq-field">' +
                  '<label for="s2p-cfg-min">最小样本数 (1~1000)</label>' +
                  '<input id="s2p-cfg-min" name="min_sample_count" type="number" min="1" max="1000" step="1" class="s2p-aq-input" value="' + escapeHtml(cfg.min_sample_count) + '" />' +
                '</div>' +
                '<div class="s2p-aq-field s2p-aq-field-full">' +
                  '<label class="s2p-aq-check-row"><input type="checkbox" name="include_recovered_failovers"' + (cfg.include_recovered_failovers ? ' checked' : '') + ' /><span>默认计入已通过 Failover 恢复的上游失败</span></label>' +
                '</div>' +
                '<div class="s2p-aq-field s2p-aq-field-full">' +
                  '<label class="s2p-aq-check-row"><input type="checkbox" name="auth_error_immediate_unhealthy"' + (cfg.auth_error_immediate_unhealthy ? ' checked' : '') + ' /><span>检测到 401/403 或凭证异常立即标红（不受最小样本数豁免）</span></label>' +
                '</div>' +
              '</div>' +
            '</div>' +
            '<div class="s2p-aq-form-group">' +
              '<div class="s2p-aq-form-section-title">健康度阈值</div>' +
              '<div class="s2p-aq-form-grid">' +
                '<div class="s2p-aq-field">' +
                  '<label for="s2p-cfg-tgood">TTFT P95 健康上限 (ms)</label>' +
                  '<input id="s2p-cfg-tgood" name="ttft_p95_good_ms" type="number" min="100" max="60000" step="50" class="s2p-aq-input" value="' + escapeHtml(cfg.thresholds.ttft_p95_good_ms) + '" />' +
                '</div>' +
                '<div class="s2p-aq-field">' +
                  '<label for="s2p-cfg-twarn">TTFT P95 异常阈值 (ms)</label>' +
                  '<input id="s2p-cfg-twarn" name="ttft_p95_warn_ms" type="number" min="200" max="120000" step="100" class="s2p-aq-input" value="' + escapeHtml(cfg.thresholds.ttft_p95_warn_ms) + '" />' +
                '</div>' +
                '<div class="s2p-aq-field">' +
                  '<label for="s2p-cfg-egood">错误率健康上限 (%)</label>' +
                  '<input id="s2p-cfg-egood" name="error_rate_good_pct" type="number" min="0" max="100" step="0.1" class="s2p-aq-input" value="' + escapeHtml(cfg.thresholds.error_rate_good_pct) + '" />' +
                '</div>' +
                '<div class="s2p-aq-field">' +
                  '<label for="s2p-cfg-ewarn">错误率异常阈值 (%)</label>' +
                  '<input id="s2p-cfg-ewarn" name="error_rate_warn_pct" type="number" min="0.1" max="100" step="0.1" class="s2p-aq-input" value="' + escapeHtml(cfg.thresholds.error_rate_warn_pct) + '" />' +
                '</div>' +
              '</div>' +
            '</div>' +
            '<div class="s2p-aq-form-group" data-s2p-modal-error-policy="1">' +
              '<div class="s2p-aq-form-section-head">' +
                '<span class="s2p-aq-form-section-title">错误扣分口径</span>' +
                '<span class="s2p-aq-section-hint">权重 0 = 不扣分，范围 0 ~ 20</span>' +
              '</div>' +
              '<div class="s2p-aq-field s2p-aq-field-full">' +
                '<label class="s2p-aq-check-row"><input type="checkbox" name="exempt_non_upstream"' + (exemptChecked ? ' checked' : '') + ' /><span>自动豁免非上游错误（余额不足、404模型不支持、客户端参数错、内容审核拦截）</span></label>' +
              '</div>' +
              '<div class="s2p-aq-err-weight-grid">' + errWeightInputsHtml + '</div>' +
            '</div>' +
            '<div class="s2p-aq-modal-link-row">' +
              '<button type="button" class="s2p-aq-link-btn" data-s2p-open-full-settings="1">在系统设置中打开完整面板 →</button>' +
            '</div>' +
          '</form>' +
          '<div class="s2p-aq-modal-foot">' +
            '<button type="button" class="s2p-aq-btn" data-s2p-modal-reset="1">恢复默认值</button>' +
            '<div class="s2p-aq-modal-foot-right">' +
              '<button type="button" class="s2p-aq-btn" data-s2p-modal-close="1">取消</button>' +
              '<button type="button" class="s2p-aq-btn s2p-aq-btn-primary" data-s2p-modal-save="1"' + (saving ? ' disabled' : '') + '>' + (saving ? '保存中...' : '保存并应用') + '</button>' +
            '</div>' +
          '</div>' +
        '</div>';
    }

    function readAndValidateModalForm() {
      var form = state.modalEl && state.modalEl.querySelector('[data-s2p-config-form="1"]');
      if (!form) return { error: '表单未初始化' };
      var scoringClone = cloneScoringConfig(state.config && state.config.scoring);
      if (form.elements.exempt_non_upstream) {
        scoringClone.reliability.exempt_non_upstream = !!form.elements.exempt_non_upstream.checked;
      }
      for (var ri = 0; ri < RELIABILITY_WEIGHT_FIELDS.length; ri++) {
        var rKey = RELIABILITY_WEIGHT_FIELDS[ri].key;
        if (form.elements[rKey]) {
          var rawW = form.elements[rKey].value;
          scoringClone.reliability[rKey] = rawW === '' ? NaN : parseFloat(rawW);
        }
      }
      scoringClone.reliability.use_explicit_zero_weights = true;

      var payload = {
        default_window: form.elements.default_window.value,
        auto_refresh_seconds: parseInt(form.elements.auto_refresh_seconds.value, 10),
        include_recovered_failovers: !!form.elements.include_recovered_failovers.checked,
        auth_error_immediate_unhealthy: !!form.elements.auth_error_immediate_unhealthy.checked,
        min_sample_count: parseInt(form.elements.min_sample_count.value, 10),
        thresholds: {
          ttft_p95_good_ms: parseInt(form.elements.ttft_p95_good_ms.value, 10),
          ttft_p95_warn_ms: parseInt(form.elements.ttft_p95_warn_ms.value, 10),
          error_rate_good_pct: parseFloat(form.elements.error_rate_good_pct.value),
          error_rate_warn_pct: parseFloat(form.elements.error_rate_warn_pct.value)
        },
        scoring: scoringClone
      };

      var err = validateConfigPayload(payload);
      if (err) return { error: err, payload: payload };
      return { payload: payload };
    }

    function submitConfigModal(ack,reason) {
      var res = readAndValidateModalForm();
      if (res.error) {
        renderConfigModal(mergeConfig(res.payload || state.config), res.error, false);
        return;
      }
      var payload = res.payload;
      withExpectedVersion(payload, state.config && state.config.config_version);
      payload.enforce_what_if_gate=true;
      payload.high_risk_ack=ack===true;
      payload.change_reason=reason||'';
      payload.scoring.group_policies=payload.scoring.group_policies||{};
      renderConfigModal(payload, null, true);

      apiFetch('/config', {
        method: 'PUT',
        body: payload
      }).then(function (saved) {
        if (!state.mounted) return;
        state.config = mergeConfig(saved || payload);
        applyThresholdsFromConfig(state.config);
        closeConfigModal();
        resetAutoRefreshSchedule();
        state.metricsCache.clear();
        invalidateSchedCachesAndRefresh();
        renderToolbar();
        triggerBatchFetch(true);
        if (state.drawerAccountId) {
          fetchDrawerDetail(state.drawerAccountId);
        }
      }).catch(function (err) {
        if (!state.mounted) return;
        if (err && (err.code === 404 || err.code === 401 || err.code === 403)) return;
        if (err && err.reason === 'CONFIG_VERSION_CONFLICT') {
          recoverConfigConflict(err);
          renderConfigModal(payload, '配置已更新，本次保存已中止。表单仍保留，请核对后重试或关闭并重新打开以查看最新配置。', false);
          return;
        }
        if(err && err.data && err.data.risk_gate && err.reason==='HIGH_RISK_CONFIG_CONFIRM_REQUIRED'){
          renderConfigModal(payload,null,false);
          gateOpen(state,{risk_gate:err.data.risk_gate,scheduling_mode:payload.scoring.scheduling.mode},submitConfigModal,function(){});
          return;
        }
        renderConfigModal(payload, (err && err.message) ? err.message : '保存配置失败', false);
      });
    }

    function onModalClick(e) {
      var target = e.target;
      if (!target || typeof target.closest !== 'function') return;
      if (target === state.modalEl || target.closest('[data-s2p-modal-close]')) {
        closeConfigModal();
        return;
      }
      if (target.closest('[data-s2p-open-full-settings]')) {
        closeConfigModal();
        navigateToRoute(HOST_DOM.routes.settings, SETTINGS_HASH);
        return;
      }
      if (target.closest('[data-s2p-modal-reset]')) {
        renderConfigModal(cloneDefaultConfig(), null, false);
        return;
      }
      if (target.closest('[data-s2p-modal-save]')) {
        submitConfigModal();
      }
    }

    function onModalSubmit(e) {
      e.preventDefault();
      submitConfigModal();
    }

    /* -------------------- Delegated Global Event Handlers -------------------- */

    function onDocumentClick(e) {
      if (!state.mounted) return;
      var target = e.target;
      if (!target || typeof target.closest !== 'function') return;

      // Inline retry button inside failed quality cells / mobile error bars
      var retryBtn = target.closest('[data-s2p-cell-retry="1"]');
      if (retryBtn) {
        e.stopPropagation();
        state.authPaused = false;
        state.lastError = null;
        state.failedIds.clear();
        state.cacheEpoch += 1;
        renderToolbar();
        syncDOM();
        triggerBatchFetch(true);
        return;
      }

      // Click on injected desktop cell or mobile quality bar -> open Diagnostic Drawer
      var cell = target.closest('td.s2p-aq-td[data-s2p-plugin="' + PLUGIN_ID + '"], .s2p-aq-mobile-bar[data-s2p-plugin="' + PLUGIN_ID + '"]');
      if (cell) {
        e.stopPropagation();
        var aid = cell.getAttribute('data-s2p-account-id');
        if (aid) openDiagnosticDrawer(aid);
        return;
      }

      // Close FinOps export menu on outside click
      if (sched.open && sched.finExportOpen && !target.closest('.s2p-aq-fin-export-wrap')) {
        sched.finExportOpen = false;
        updateFinExportUIInPlace();
      }

      // Close diagnostic popover on outside click
      if (state.diagPopoverOpen && state.diagPopoverEl && !state.diagPopoverEl.contains(target)) {
        var diagPillBtn = state.toolbarEl && state.toolbarEl.querySelector('#s2p-diag-pill-btn');
        var clickedDiagPill = (diagPillBtn && diagPillBtn.contains(target)) || !!target.closest('[data-s2p-action="diag-popover"]');
        if (!clickedDiagPill) {
          closeDiagPopover(false);
        }
      }

      // Close ranking popover on outside click
      if (state.popoverOpen && state.popoverEl && !state.popoverEl.contains(target)) {
        var rankBtn = state.toolbarEl && state.toolbarEl.querySelector('[data-s2p-action="ranking"]');
        var cachePillBtn = state.toolbarEl && state.toolbarEl.querySelector('[data-s2p-action="ranking-cache"]');
        var tpsPillBtn = state.toolbarEl && state.toolbarEl.querySelector('[data-s2p-action="ranking-tps"]');
        if ((!rankBtn || !rankBtn.contains(target)) && (!cachePillBtn || !cachePillBtn.contains(target)) && (!tpsPillBtn || !tpsPillBtn.contains(target))) {
          closePopover();
        }
      }
    }

    function onDocumentMouseOver(e) {
      if (!state.mounted || state.drawerAccountId || state.modalOpen) return;
      var target = e.target;
      if (!target || typeof target.closest !== 'function') return;
      var cell = target.closest('td.s2p-aq-td[data-s2p-plugin="' + PLUGIN_ID + '"]');
      if (!cell) return;
      if (state.tooltipTarget === cell) return;
      if (state.tooltipHideTimer) {
        window.clearTimeout(state.tooltipHideTimer);
        state.tooltipHideTimer = null;
      }
      if (state.tooltipShowTimer) {
        window.clearTimeout(state.tooltipShowTimer);
        state.tooltipShowTimer = null;
      }
      state.tooltipTarget = cell;
      state.tooltipShowTimer = window.setTimeout(function () {
        state.tooltipShowTimer = null;
        if (state.mounted && state.tooltipTarget === cell && cell.isConnected) {
          showTooltipForCell(cell);
        }
      }, 200);
    }

    function onDocumentMouseOut(e) {
      if (!state.mounted || !state.tooltipTarget) return;
      var target = e.target;
      if (!target || typeof target.closest !== 'function') return;
      var cell = target.closest('td.s2p-aq-td[data-s2p-plugin="' + PLUGIN_ID + '"]');
      if (!cell || cell !== state.tooltipTarget) return;
      var rel = e.relatedTarget;
      if (rel && cell.contains(rel)) return;
      if (state.tooltipShowTimer) {
        window.clearTimeout(state.tooltipShowTimer);
        state.tooltipShowTimer = null;
      }
      state.tooltipHideTimer = window.setTimeout(function () {
        state.tooltipHideTimer = null;
        hideTooltip();
      }, 120);
    }

    function onDocumentKeyDown(e) {
      if (!state.mounted) return;
      if (state.intervention && e.key === 'Tab') {
        var fields = state.intervention.el.querySelectorAll('button:enabled,input:enabled,textarea:enabled');
        if (!fields.length || document.activeElement === fields[e.shiftKey ? 0 : fields.length - 1]) {
          e.preventDefault();
          if (fields.length) fields[e.shiftKey ? fields.length - 1 : 0].focus();
        }
        return;
      }
      if (e.key !== 'Escape') return;
      if (state.intervention) {
        if (e.preventDefault) e.preventDefault();
        closeIntervention(false);
      } else if (sched.rbOpen) {
        if (sched.rbStage !== 'submitting') {
          closeRollbackModal(false);
        }
      } else if (state.modalOpen) {
        closeConfigModal();
      } else if (state.drawerAccountId) {
        closeDiagnosticDrawer();
      } else if (sched.open && sched.finExportOpen) {
        if (typeof e.preventDefault === 'function') e.preventDefault();
        sched.finExportOpen = false;
        updateFinExportUIInPlace();
        try {
          var expBtn = sched.el && sched.el.querySelector('#s2p-fin-export-btn');
          if (expBtn && typeof expBtn.focus === 'function') expBtn.focus();
        } catch (_) {}
      } else if (sched.open && sched.finTrendTipDate) {
        if (typeof e.preventDefault === 'function') e.preventDefault();
        hideFinTrendTip(false);
      } else if (sched.open) {
        closeSchedPanel();
      } else if (state.diagPopoverOpen) {
        if (typeof e.preventDefault === 'function') e.preventDefault();
        closeDiagPopover(true);
      } else if (state.popoverOpen) {
        closePopover();
      }
    }

    function onWindowResize() {
      if (!state.mounted) return;
      hideTooltip();
      hideFinTrendTip(false);
      if (state.popoverOpen) closePopover();
      if (state.diagPopoverOpen) closeDiagPopover(false);
      scheduleSync();
    }

    /* -------------------- System Settings (/admin/settings) Tab & Panel -------------------- */

    var settings = {
      mounted: false,
      active: false,
      loading: false,
      saving: false,
      disabling: false,
      confirmDisable: false,
      dirty: false,
      statusText: '已与服务端配置同步',
      statusType: 'muted', // 'muted' | 'ok' | 'warn' | 'err'
      draft: cloneDefaultConfig(),
      health: null,
      diagnostics: null,
      diagnosticsError: null, // null | 'auth' | 'http' | 'network'
      diagnosticsUpdatedAt: 0,
      diagnosticsLoading: false,
      diagnosticsReqSeq: 0,
      diagnosticsAbortController: null,
      opsEnabled: null,
      autoApplyReady: false,
      adminKey: {
        configured: false,
        source: 'none',
        masked_key: '',
        ui_configured: false,
        env_configured: false,
        auto_apply_ready: false
      },
      adminKeyInput: '',
      adminKeyVisible: false,
      adminKeySaving: false,
      adminKeyClearing: false,
      adminKeyMsg: '',
      adminKeyMsgType: 'muted',
      curvePreview: null,
      curveLoading: false,
      curveError: null,
      curveTimer: null,
      curveAbortController: null,
      pinnedInputText: '',
      dimWeightsOpen: false,
      formEl: null,
      tabsEl: null,
      tabBtnEl: null,
      panelEl: null,
      observer: null,
      rafId: null,
      abortController: null
    };

    function findSettingsFormAndTabs() {
      var tabsLists = document.querySelectorAll(HOST_DOM.selectors.settingsTabs);
      for (var i = 0; i < tabsLists.length; i++) {
        var tabsEl = tabsLists[i];
        if (tabsEl.closest(HOST_DOM.selectors.excludeHostAncestor)) continue;
        var formEl = tabsEl.closest(HOST_DOM.selectors.settingsForm);
        if (formEl && formEl.parentElement) {
          return { formEl: formEl, tabsEl: tabsEl };
        }
      }
      return null;
    }

    function createSettingsTabButton() {
      var btn = document.createElement('button');
      btn.type = 'button';
      btn.id = 'settings-tab-account-quality';
      btn.setAttribute('role', 'tab');
      btn.setAttribute('aria-selected', 'false');
      btn.setAttribute('tabindex', '-1');
      btn.className = HOST_DOM.classes.settingsTab + ' s2p-aq-settings-tab';
      btn.setAttribute('data-s2p-plugin', PLUGIN_ID);
      btn.innerHTML =
        '<span class="' + HOST_DOM.classes.settingsTabIcon + ' s2p-aq-settings-tab-icon">' +
          '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">' +
            '<polyline points="22 12 18 12 15 21 9 3 6 12 2 12"></polyline>' +
          '</svg>' +
        '</span>' +
        '<span class="' + HOST_DOM.classes.settingsTabLabel + ' s2p-aq-settings-tab-label">账号质量监控</span>';
      return btn;
    }

    function createSettingsPanelElement() {
      var panel = document.createElement('div');
      panel.id = 'settings-panel-account-quality';
      panel.setAttribute('role', 'tabpanel');
      panel.setAttribute('aria-labelledby', 'settings-tab-account-quality');
      panel.setAttribute('data-s2p-plugin', PLUGIN_ID);
      panel.className = 's2p-aq-settings-panel ' + HOST_DOM.classes.settingsPanelStack;
      panel.hidden = true;
      panel.addEventListener('click', onSettingsPanelClick);
      panel.addEventListener('input', onSettingsPanelInput);
      panel.addEventListener('change', onSettingsPanelInput);
      return panel;
    }

    function onSettingsTabsClick(e) {
      if (!settings.mounted) return;
      var target = e.target;
      if (!target || typeof target.closest !== 'function') return;
      var btn = target.closest(HOST_DOM.selectors.settingsTab);
      if (!btn) return;
      if (btn === settings.tabBtnEl) {
        e.preventDefault();
        activateSettingsTab();
      } else if (settings.active) {
        deactivateSettingsTab(true);
      }
    }

    function syncNativeFormVisibility() {
      if (!settings.formEl) return;
      var children = settings.formEl.children;
      for (var i = 0; i < children.length; i++) {
        var child = children[i];
        if (child.classList && child.classList.contains(HOST_DOM.classes.settingsTabsShell)) continue;
        if (settings.active) {
          child.classList.add('s2p-aq-native-hidden');
        } else {
          child.classList.remove('s2p-aq-native-hidden');
        }
      }
    }

    function activateSettingsTab() {
      if (!settings.mounted || !settings.tabsEl || !settings.tabBtnEl || !settings.panelEl) return;
      clearPendingNavigation();
      settings.active = true;
      settings.tabsEl.classList.add('s2p-aq-tab-override');
      settings.tabBtnEl.classList.add('s2p-aq-settings-tab-active');
      settings.tabBtnEl.setAttribute('aria-selected', 'true');
      settings.tabBtnEl.setAttribute('tabindex', '0');
      syncNativeFormVisibility();
      settings.panelEl.hidden = false;

      if (window.location.hash !== SETTINGS_HASH) {
        try {
          window.history.replaceState(window.history.state, '', window.location.pathname + window.location.search + SETTINGS_HASH);
        } catch (_) {}
      }

      renderSettingsPanel();
      loadSettingsPanelData();
    }

    function deactivateSettingsTab(clearHash) {
      settings.active = false;
      settings.confirmDisable = false;
      if (settings.tabsEl) {
        settings.tabsEl.classList.remove('s2p-aq-tab-override');
      }
      if (settings.tabBtnEl) {
        settings.tabBtnEl.classList.remove('s2p-aq-settings-tab-active');
        settings.tabBtnEl.setAttribute('aria-selected', 'false');
        settings.tabBtnEl.setAttribute('tabindex', '-1');
      }
      syncNativeFormVisibility();
      if (settings.panelEl) {
        settings.panelEl.hidden = true;
      }
      if (clearHash && window.location.hash === SETTINGS_HASH) {
        try {
          window.history.replaceState(window.history.state, '', window.location.pathname + window.location.search);
        } catch (_) {}
      }
    }

    function onSettingsHashChange() {
      if (!settings.mounted) return;
      if (window.location.hash === SETTINGS_HASH) {
        if (!settings.active && settings.tabBtnEl) {
          activateSettingsTab();
        }
      } else if (settings.active) {
        deactivateSettingsTab(false);
      }
    }

    function scheduleSettingsSync() {
      if (!settings.mounted || settings.rafId) return;
      settings.rafId = window.requestAnimationFrame(function () {
        settings.rafId = null;
        if (settings.mounted) syncSettingsDOM();
      });
    }

    function syncSettingsDOM() {
      if (!settings.mounted) return;
      var found = findSettingsFormAndTabs();
      if (!found) return;

      if (settings.tabsEl && settings.tabsEl !== found.tabsEl) {
        settings.tabsEl.removeEventListener('click', onSettingsTabsClick);
      }
      settings.formEl = found.formEl;
      settings.tabsEl = found.tabsEl;

      if (!settings.tabBtnEl || !settings.tabBtnEl.isConnected || settings.tabBtnEl.parentElement !== settings.tabsEl) {
        if (settings.tabBtnEl && settings.tabBtnEl.parentElement) {
          settings.tabBtnEl.remove();
        }
        settings.tabBtnEl = createSettingsTabButton();
        settings.tabsEl.appendChild(settings.tabBtnEl);
        settings.tabsEl.removeEventListener('click', onSettingsTabsClick);
        settings.tabsEl.addEventListener('click', onSettingsTabsClick);
      }

      var hostParent = settings.formEl.parentElement;
      if (!settings.panelEl || !settings.panelEl.isConnected || settings.panelEl.parentElement !== hostParent) {
        if (settings.panelEl && settings.panelEl.parentElement) {
          settings.panelEl.remove();
        }
        settings.panelEl = createSettingsPanelElement();
        hostParent.insertBefore(settings.panelEl, settings.formEl.nextSibling);
      }

      if ((window.location.hash === SETTINGS_HASH || pendingAutoOpenSettingsTab) && !settings.active) {
        pendingAutoOpenSettingsTab = false;
        activateSettingsTab();
        return;
      }

      if (settings.active) {
        settings.tabsEl.classList.add('s2p-aq-tab-override');
        settings.tabBtnEl.classList.add('s2p-aq-settings-tab-active');
        settings.tabBtnEl.setAttribute('aria-selected', 'true');
        syncNativeFormVisibility();
        settings.panelEl.hidden = false;
      }
    }

    function loadSettingsPanelData() {
      if (!settings.mounted) return;
      if (settings.abortController) {
        try { settings.abortController.abort(); } catch (_) {}
      }
      var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
      settings.abortController = controller;
      settings.loading = true;
      var sig = controller ? controller.signal : undefined;

      var cfgReq = apiFetch('/config', { signal: sig });
      var healthReq = apiFetchRaw('/api/plugins/health', { noAuth: true, ignore404: true, signal: sig })
        .catch(function () { return null; });
      var opsReq = apiFetch('/metrics/batch', {
        method: 'POST',
        body: { account_ids: [], window: '1h' },
        ignore404: false,
        signal: sig
      }).catch(function (err) {
        if (err && err.code === 404) throw err;
        return null;
      });
      var ovReq = apiFetch('/scoring/overview', { ignore404: true, signal: sig })
        .catch(function () { return null; });
      var keyReq = apiFetch('/scheduling/admin-key', { ignore404: true, signal: sig })
        .catch(function () { return null; });
      var alertReq = apiFetch('/alerts/config', { ignore404: true, signal: sig })
        .catch(function (err) {
          if (err && err.name !== 'AbortError') {
            alerts.error = (err && (err.code === 401 || err.code === 403))
              ? '管理员会话已过期，请刷新页面重新登录'
              : ((err && err.message) || '加载主动告警配置失败');
          }
          return null;
        });
      var diagReq = apiFetchRaw('/api/plugins/diagnostics', { ignore404: true, ignoreAuthError: true, signal: sig })
        .then(function (data) {
          return { ok: true, data: data };
        })
        .catch(function (err) {
          if (err && err.name === 'AbortError') return { aborted: true };
          var kind = 'network';
          if (err && (err.code === 401 || err.code === 403)) kind = 'auth';
          else if (err && typeof err.code === 'number') kind = 'http';
          return { ok: false, error: kind };
        });

      var wdReq = apiFetch('/finops/watchdog', { ignore404: true, signal: sig }).catch(function () { return null; });
      Promise.all([cfgReq, healthReq, opsReq, ovReq, keyReq, alertReq, diagReq, wdReq]).then(function (results) {
        if (!settings.mounted) return;
        settings.loading = false;
        settings.watchdog = results[7];
        var cfgData = results[0];
        var healthData = results[1];
        var opsData = results[2];
        var ovData = results[3];
        var keyData = results[4];
        var alertData = results[5];
        var diagRes = results[6];
        if (alertData) {
          applyAlertConfigResponse(alertData);
        }
        if (diagRes && diagRes.ok) {
          if (isValidDiagnosticsPayload(diagRes.data)) {
            settings.diagnostics = diagRes.data;
            settings.diagnosticsError = null;
            settings.diagnosticsUpdatedAt = Date.now();
          } else {
            settings.diagnostics = null;
            settings.diagnosticsError = null;
          }
        } else if (diagRes && !diagRes.aborted) {
          settings.diagnostics = null;
          settings.diagnosticsError = diagRes.error || 'http';
        }

        state.config = mergeConfig(cfgData);
        applyThresholdsFromConfig(state.config);
        settings.slaOverview=ovData;
        settings.draft = mergeConfig(cfgData);
        settings.pinnedInputText = formatPinnedIds(settings.draft.scoring && settings.draft.scoring.scheduling && settings.draft.scoring.scheduling.pinned_account_ids);
        settings.health = healthData;
        if (opsData && opsData.data_completeness) {
          settings.opsEnabled = opsData.data_completeness.ops_monitoring_enabled !== false;
        }
        if (ovData && typeof ovData.auto_apply_ready === 'boolean') {
          settings.autoApplyReady = ovData.auto_apply_ready;
        }
        if (keyData && typeof keyData === 'object') {
          settings.adminKey = {
            configured: !!keyData.configured,
            source: keyData.source || 'none',
            masked_key: keyData.masked_key || '',
            ui_configured: !!keyData.ui_configured,
            env_configured: !!keyData.env_configured,
            auto_apply_ready: !!keyData.auto_apply_ready
          };
          if (typeof keyData.auto_apply_ready === 'boolean') {
            settings.autoApplyReady = keyData.auto_apply_ready;
          }
        }
        settings.dirty = false;
        settings.statusText = '已与服务端配置同步';
        settings.statusType = 'muted';
        renderSettingsPanel();
        fetchCurvePreviewNow();
      }).catch(function (err) {
        if (!settings.mounted) return;
        if (err && (err.name === 'AbortError' || err.code === 404)) return;
        settings.loading = false;
        settings.statusText = (err && (err.code === 401 || err.code === 403))
          ? '管理员登录凭证已过期，请刷新重新登录'
          : ('加载插件配置失败：' + ((err && err.message) || '网络异常'));
        settings.statusType = 'err';
        renderSettingsPanel();
      });
    }

    function computeZoneBarWidths(good, warn, cap) {
      var g = Math.max(0, Number(good) || 0);
      var w = Math.max(g + 0.001, Number(warn) || g + 1);
      var scale = Math.max(cap, w * 1.45);
      var goodPct = Math.max(8, Math.min(72, (g / scale) * 100));
      var warnPct = Math.max(8, Math.min(82 - goodPct, ((w - g) / scale) * 100));
      var badPct = Math.max(10, 100 - goodPct - warnPct);
      return {
        good: goodPct.toFixed(1),
        warn: warnPct.toFixed(1),
        bad: badPct.toFixed(1)
      };
    }

    function renderTPSPenaltyPreviewHtml(tpsCfg) {
      var t = tpsCfg || DEFAULT_SCORING_CONFIG.tps;
      var on = t.enabled !== false;
      var warn = Number(t.warn_tps);
      var maxPen = Number(t.max_penalty);
      if (!on) {
        return '<div class="s2p-aq-tps-preview-strip"><span>当前已关闭低 TPS 扣分，仅采集与展示吐字速度，不扣除动态分。</span></div>';
      }
      if (!isFinite(warn) || warn <= 0 || !isFinite(maxPen) || maxPen < 0) {
        return '';
      }
      var samples = [35, 30, 25, 20, 15, 10, 5];
      if (samples.indexOf(Math.round(warn)) === -1 && warn > 0 && warn <= 200) {
        samples = [Math.round(warn * 1.4), Math.round(warn * 1.2), Math.round(warn), Math.round(warn * 0.8), Math.round(warn * 0.6), Math.round(warn * 0.4), Math.round(warn * 0.2)];
      }
      var items = samples.map(function (v) {
        var pen = computeLocalTPSPenalty(v, warn, maxPen);
        var cls = pen > 0 ? ' s2p-aq-tps-penalized' : '';
        return '<span class="s2p-aq-tps-preview-item' + cls + '">' + escapeHtml(v) + ' TPS → ' + (pen > 0 ? ('-' + escapeHtml(pen.toFixed(1)) + '分') : '不扣分') + '</span>';
      }).join('');
      return '<div class="s2p-aq-tps-preview-strip"><span style="width:100%;font-size:10.5px;color:var(--s2p-text-muted)">满置信度参考扣分（≥' + escapeHtml(warn) + ' TPS 扣 0 分；样本较少时按置信度平滑折算）：</span>' + items + '</div>';
    }

    function renderZoneVisualHtml(kind, goodVal, warnVal) {
      if (kind === 'tps') {
        var tg = Number(goodVal);
        var tw = Number(warnVal);
        var tValid = isFinite(tg) && isFinite(tw) && tw > 0 && tw <= tg && tg <= 500;
        var scaleMax = tValid ? Math.max(50, tg * 1.6) : 50;
        var badW = tValid ? Math.max(8, Math.min(70, (tw / scaleMax) * 100)) : 50;
        var obsW = tValid ? Math.max(0, Math.min(100 - badW - 10, ((tg - tw) / scaleMax) * 100)) : 10;
        var okW = Math.max(10, 100 - badW - obsW);
        var fmtT = function (v) {
          if (!isFinite(v)) return '—';
          return (Math.round(v * 10) % 10 === 0 ? String(Math.round(v)) : v.toFixed(1)) + ' TPS';
        };
        return '<div class="s2p-aq-zone-bar">' +
            '<div class="s2p-aq-zone-bad" style="width:' + badW.toFixed(1) + '%"></div>' +
            (obsW > 0.1 ? '<div class="s2p-aq-zone-observe" style="width:' + obsW.toFixed(1) + '%"></div>' : '') +
            '<div class="s2p-aq-zone-good" style="width:' + okW.toFixed(1) + '%"></div>' +
          '</div>' +
          '<div class="s2p-aq-zone-labels">' +
            '<span class="s2p-aq-zone-lbl"><span class="s2p-aq-dot" style="background:#ef4444"></span>偏慢扣分 &lt; ' + escapeHtml(fmtT(tw)) + '</span>' +
            (tg > tw ? '<span class="s2p-aq-zone-lbl"><span class="s2p-aq-dot" style="background:#0ea5e9"></span>观察缓冲 ' + escapeHtml(fmtT(tw)) + ' ~ ' + escapeHtml(fmtT(tg)) + ' (不扣分)</span>' : '') +
            '<span class="s2p-aq-zone-lbl"><span class="s2p-aq-dot" style="background:#10b981"></span>正常流畅 ≥ ' + escapeHtml(fmtT(tg)) + ' (不扣分)</span>' +
          '</div>';
      }
      if (kind === 'cache') {
        var gNum = Number(goodVal);
        var wNum = Number(warnVal);
        var cValid = isFinite(gNum) && isFinite(wNum) && wNum >= 0 && wNum < gNum && gNum <= 100;
        var midHigh = cValid ? ((gNum + 100) / 2) : 95;
        var badW = cValid ? Math.max(0, Math.min(100, wNum)) : 25;
        var warnW = cValid ? Math.max(0, Math.min(100 - badW, gNum - wNum)) : 25;
        var goodW = cValid ? Math.max(0, Math.min(100 - badW - warnW, midHigh - gNum)) : 25;
        var eliteW = cValid ? Math.max(0, 100 - badW - warnW - goodW) : 25;
        var fmtPctLbl = function (v) {
          if (!isFinite(v)) return '—';
          return (Math.round(v * 10) % 10 === 0 ? String(Math.round(v)) : v.toFixed(1)) + '%';
        };
        var wLabel = fmtPctLbl(wNum);
        var gLabel = fmtPctLbl(gNum);
        var mLabel = fmtPctLbl(midHigh);
        return '<div class="s2p-aq-zone-bar">' +
            '<div class="s2p-aq-zone-bad" style="width:' + badW.toFixed(1) + '%"></div>' +
            '<div class="s2p-aq-zone-warn" style="width:' + warnW.toFixed(1) + '%"></div>' +
            '<div class="s2p-aq-zone-good" style="width:' + goodW.toFixed(1) + '%"></div>' +
            '<div class="s2p-aq-zone-elite" style="width:' + eliteW.toFixed(1) + '%"></div>' +
          '</div>' +
          '<div class="s2p-aq-zone-labels">' +
            '<span class="s2p-aq-zone-lbl"><span class="s2p-aq-dot" style="background:#ef4444"></span>偏低 &lt; ' + escapeHtml(wLabel) + '</span>' +
            '<span class="s2p-aq-zone-lbl"><span class="s2p-aq-dot" style="background:#f59e0b"></span>观察 ' + escapeHtml(wLabel) + ' ~ ' + escapeHtml(gLabel) + '</span>' +
            '<span class="s2p-aq-zone-lbl"><span class="s2p-aq-dot" style="background:#14b8a6"></span>优良 ' + escapeHtml(gLabel) + ' ~ ' + escapeHtml(mLabel) + '</span>' +
            '<span class="s2p-aq-zone-lbl"><span class="s2p-aq-dot" style="background:#059669"></span>极佳 ≥ ' + escapeHtml(mLabel) + '</span>' +
          '</div>';
      }
      var isTtft = kind === 'ttft';
      var valid = isFinite(goodVal) && isFinite(warnVal) && goodVal < warnVal && goodVal >= 0;
      var w = valid
        ? computeZoneBarWidths(goodVal, warnVal, isTtft ? 30000 : 30)
        : { good: '33.3', warn: '33.3', bad: '33.4' };
      var gText = isTtft ? formatLatency(goodVal) : (isFinite(goodVal) ? goodVal + '%' : '—');
      var wText = isTtft ? formatLatency(warnVal) : (isFinite(warnVal) ? warnVal + '%' : '—');
      return '<div class="s2p-aq-zone-bar">' +
          '<div class="s2p-aq-zone-good" style="width:' + w.good + '%"></div>' +
          '<div class="s2p-aq-zone-warn" style="width:' + w.warn + '%"></div>' +
          '<div class="s2p-aq-zone-bad" style="width:' + w.bad + '%"></div>' +
        '</div>' +
        '<div class="s2p-aq-zone-labels">' +
          '<span class="s2p-aq-zone-lbl"><span class="s2p-aq-dot" style="background:#10b981"></span>健康 &lt; ' + escapeHtml(gText) + '</span>' +
          '<span class="s2p-aq-zone-lbl"><span class="s2p-aq-dot" style="background:#f59e0b"></span>降级 ' + escapeHtml(gText) + ' ~ ' + escapeHtml(wText) + '</span>' +
          '<span class="s2p-aq-zone-lbl"><span class="s2p-aq-dot" style="background:#ef4444"></span>异常 ≥ ' + escapeHtml(wText) + '</span>' +
        '</div>';
    }


    // R7. Keep atomic edits isolated from the settings draft.
    var sla = null, gate = null, wiTab = 0, wiGroup = '', wiOnly = true, wiShowAll = false;
    var slaFields = [
      ['ttft_circuit_break_avg_ms','15m 持续慢首字阈值 (ms)',3000,120000],
      ['ttft_circuit_break_max_group_disable_pct','最大自动禁调占比 (%)',0,80],
      ['min_available_accounts_floor','最小可用账号护底',1,100],
      ['min_available_concurrency_ratio_pct','最小可用并发占比护底 (%)',0,95,true],
      ['min_available_concurrency_floor','最小可用并发绝对值护底',0,100000],
      ['alert_min_available_accounts','账号告警阈值',0,100],
      ['alert_min_available_ratio_pct','账号告警占比 (%)',5,95,true],
      ['alert_min_available_concurrency','并发告警绝对值',0,100000],
      ['alert_min_available_concurrency_ratio_pct','并发告警占比 (%)',5,95,true],
      ['head_min_score','主峰分门槛',40,95,true],
      ['head_gap_points','平顶分差',1,15,true],
      ['max_canaries_per_group','最大金丝雀恢复槽位',1,10]
    ];
    var slaPresets = {
      vip:{sla_tier:'vip',ttft_circuit_break_avg_ms:8000,ttft_circuit_break_max_group_disable_pct:30,min_available_accounts_floor:2,min_available_concurrency_ratio_pct:40,alert_min_available_concurrency_ratio_pct:55,head_min_score:80,max_canaries_per_group:1},
      standard:{sla_tier:'standard',ttft_circuit_break_avg_ms:15000,ttft_circuit_break_max_group_disable_pct:50,min_available_accounts_floor:1,min_available_concurrency_ratio_pct:25,alert_min_available_concurrency_ratio_pct:40},
      batch:{sla_tier:'batch',ttft_circuit_break_avg_ms:30000,ttft_circuit_break_disable_schedulable:false,ttft_circuit_break_max_group_disable_pct:40,min_available_accounts_floor:1,min_available_concurrency_ratio_pct:20,head_min_score:70}
    };
    function slaDefaults(sc, policy) {
      var r = (alerts.policy && alerts.policy.rules && alerts.policy.rules.group_capacity_risk) || {};
      var v = sc.v2 || {};
      var floor = v.default_min_available_concurrency_floor || 0;
      return Object.assign({}, v, {
        min_available_accounts_floor:v.default_min_available_accounts_floor || 1,
        min_available_concurrency_floor:floor,
        min_available_concurrency_ratio_pct:v.default_min_available_concurrency_ratio_pct == null ? 25 : v.default_min_available_concurrency_ratio_pct,
        alert_min_available_accounts:r.min_available_accounts == null ? 1 : r.min_available_accounts,
        alert_min_available_ratio_pct:(r.min_available_ratio || 0.3)*100,
        alert_min_available_concurrency:policy.min_available_concurrency_floor == null ? floor : policy.min_available_concurrency_floor,
        alert_min_available_concurrency_ratio_pct:100*(r.min_available_concurrency_ratio == null ? Math.min(0.25,r.min_available_ratio || 0.3) : r.min_available_concurrency_ratio)
      });
    }
    var slaLabels={vip:'VIP 定制',batch:'慢思考',custom:'自定义 SLA',standard:'标准定制',global:'全局继承'};
    function slaBadge(t,n) {
      var labels=slaLabels;
      return '<span class="s2p-aq-sla-badge s2p-aq-sla-'+escapeHtml(t)+'" title="'+escapeHtml((labels[t]||'自定义 SLA')+' · '+(n||''))+'">'+(labels[t]||'自定义 SLA')+'</span>';
    }
    function slaCapacity(g) {
      var a=g.raw, p=a.effective_policy||{}, t=a.total_concurrency, c=a.available_concurrency;
      var f=Math.max(p.min_available_concurrency_ratio_pct||0,t?100*(p.min_available_concurrency_floor||0)/t:0);
      var pct=t?100*c/t:0, partial=a.concurrency_coverage==='partial';
      var warn=p.alert_min_available_concurrency_ratio_pct;
      var hard=(p.has_custom_concurrency_abs_floor && c<p.min_available_concurrency_floor) ||
        (p.has_custom_concurrency_ratio_floor && pct+1e-9<p.min_available_concurrency_ratio_pct);
      var color=hard||c===0?'critical':(pct+1e-9<f||pct<(warn==null?(p.min_available_concurrency_ratio_pct>0?25:0):warn)||c<p.alert_min_available_concurrency?'warning':'healthy');
      var bar=!t||a.concurrency_coverage==='unknown'?'<div class="s2p-aq-grp-conc-unknown">未上报并发 · 仅按账号护底</div>':
        '<div class="s2p-aq-grp-conc-head"><span>可用并发</span><b style="color:var(--s2p-grp-'+color+'-fg)">'+c+' / '+t+' · '+pct.toFixed(1)+'%</b></div>'+
        '<div class="s2p-aq-grp-conc-track" title="可用并发 '+c+'/'+t+' · 本组护底红线 ≥ '+f.toFixed(1)+'%"><div class="s2p-aq-grp-conc-rail"><div class="s2p-aq-grp-conc-fill'+(partial?' s2p-aq-sla-partial':'')+'" style="width:'+Math.min(100,pct)+'%;background-color:var(--s2p-grp-'+color+'-bar)"></div></div>'+
        (f?'<i class="s2p-aq-grp-conc-floor-tick" style="left:'+Math.min(99,Math.max(2,f))+'%"></i>':'')+'</div>'+
        (partial?'<small>部分号未报并发（已知 '+a.concurrency_known_count+'/'+g.totalAccounts+'），按已知下界护底</small>':'')+
        (f>100?'<small class="s2p-aq-wi-red">护底 '+p.min_available_concurrency_floor+' 高于当前总并发</small>':'');
      return '<div class="s2p-aq-grp-cap-row s2p-aq-sla-cap"><div>可用账号<br><b>'+g.availableAccounts+' / '+g.totalAccounts+'</b>'+(p.min_available_accounts_floor>1?' 护底 ≥'+p.min_available_accounts_floor:'')+'</div><div>'+bar+'</div></div>'+
        (a.concurrency_floor_protected||a.account_floor_protected?'<small>已触发分组护底保护</small>':'');
    }
    function wiButton(action,label,key,cls) {
      return '<button type="button" class="s2p-aq-btn '+(cls||'')+'" data-s2p-wi="'+action+'" data-key="'+escapeHtml(key||'')+'">'+label+'</button>';
    }
    function wiName(name) {
      return '<strong class="s2p-aq-wi-name" title="'+escapeHtml(name)+'">'+escapeHtml(name)+'</strong>';
    }
    function wiTable(head,rows) {
      return '<div class="s2p-aq-sla-table-wrap"><table class="s2p-aq-sla-table"><thead><tr><th>'+head.join('</th><th>')+'</th></tr></thead><tbody>'+rows+'</tbody></table></div>';
    }
    function slaActive() {
      var ov=settings.slaOverview;
      return ov&&!ov.group_topology_degraded?(ov.groups||[]).filter(function(g){return g.total_accounts>0;}):[];
    }
    function slaMatrix() {
      var sc=settings.draft.scoring, m=sc.group_policies||{}, rows=slaActive(), count=rows.length;
      var degraded=!settings.slaOverview||settings.slaOverview.group_topology_degraded;
      var rank={critical:4,spof:3,warning:2,healthy:1};
      rows.sort(function(a,b){return Number(!!m[b.group_key])-Number(!!m[a.group_key])||rank[b.risk_level]-rank[a.risk_level];});
      Object.keys(m).forEach(function(k){if(!rows.some(function(g){return g.group_key===k;}))rows.push({group_key:k,display_name:k});});
      var orphan=degraded?0:rows.length-count;
      return '<div class="s2p-aq-sla-matrix-block"><b>分组差异化 SLA 策略矩阵</b>　已定制 '+(Object.keys(m).length-orphan)+' / '+count+' 组 '+
        (orphan?wiButton('clean','一键清理孤儿策略 ('+orphan+')'):'')+
        '<p>未自定义的字段动态继承全局设置，修改后在下方 What-If 沙箱联合预演。</p>'+
        (degraded?'<p class="s2p-aq-conflict-banner">分组拓扑暂不可用，仅展示已配置策略，暂停孤儿清理。</p>':'')+
        (!rows.length?'当前暂无活跃分组数据':wiTable(['分组','活跃规模','SLA 等级','生效核心阈值','操作'],rows.map(function(g){
          var k=g.group_key, p=m[k]||{}, v=Object.assign(slaDefaults(sc,p),p), dead=!g.total_accounts&&!degraded;
          var dirty=JSON.stringify((state.config.scoring.group_policies||{})[k])!==JSON.stringify(m[k]);
          function chip(key,text){return '<span class="s2p-aq-sla-chip'+(p[key]!=null?' s2p-aq-sla-custom':'')+'">'+text+'</span>';}
          return '<tr class="'+(dead?'s2p-aq-sla-row-orphan':'')+'"><td>'+(dirty?'<span class="s2p-aq-sla-dirty-dot" title="草稿未保存"></span>':'')+wiName(g.display_name)+'<small>'+escapeHtml(dead?'无活跃账号 · 孤儿策略':(g.platform||'')+' '+formatGroupRateMultiplier(g.rate_multiplier))+'</small>'+wiName(p.note||'')+'</td><td>'+
            (g.total_accounts?'可用 '+g.available_accounts+'/'+g.total_accounts+' 账号<small>'+(g.total_concurrency?(g.concurrency_coverage==='partial'?'~':'')+'并发 '+g.available_concurrency+'/'+g.total_concurrency+' ('+g.available_concurrency_ratio_pct+'%)':'并发未上报')+'</small>':'—')+
            '</td><td>'+slaBadge(m[k]?p.sla_tier||'custom':'global',p.note)+'</td><td><div class="s2p-aq-sla-chips">'+chip('ttft_circuit_break_avg_ms','TTFT '+(v.ttft_circuit_break_enabled?v.ttft_circuit_break_avg_ms/1000+'s':'关'))+chip('min_available_accounts_floor','账号≥'+v.min_available_accounts_floor)+chip('min_available_concurrency_ratio_pct','并发≥'+v.min_available_concurrency_ratio_pct+'%')+(v.min_available_concurrency_floor?chip('min_available_concurrency_floor','≥'+v.min_available_concurrency_floor):'')+
            '</div></td><td>'+(dead?'':wiButton('edit','编辑策略',k))+(m[k]?wiButton('reset',dead?'清理':'恢复继承',k):'')+'</td></tr>';
        }).join('')) )+'</div>';
    }
    function wiPayload(sc,key) {
      return {algorithm_version:sc.algorithm_version,v2:sc.v2,curve:sc.curve,dimensions:sc.dimensions,weights:sc.weights,cache_rate:sc.cache_rate,tps:sc.tps,ttft_penalty:sc.ttft_penalty,
        allow_duration_fallback:sc.latency.allow_duration_fallback,missing_active_data_policy:sc.scheduling.missing_active_data_policy,scheduling_mode:sc.scheduling.mode,
        group_policies:sc.group_policies||{},group_key_filter:key||'',include_accounts:!key,step:2};
    }
    function wiStop(ctx) {
      ctx.wiSeq=(ctx.wiSeq||0)+1;
      if(ctx.wiTimer)window.clearTimeout(ctx.wiTimer);
      if(ctx.wiAbort)ctx.wiAbort.abort();
    }
    function wiPreview(ctx,now) {
      wiStop(ctx);
      var seq=ctx.wiSeq;
      ctx.wiPending=true;
      wiPaint(ctx);
      ctx.wiTimer=window.setTimeout(function(){
        var sc=ctx.draft.scoring;
        ctx.wiAbort=typeof AbortController!=='undefined'?new AbortController():null;
        apiFetch('/scoring/what-if',{method:'POST',body:wiPayload(sc,ctx.key),signal:ctx.wiAbort&&ctx.wiAbort.signal,ignore404:true}).then(function(data){
          if(seq!==ctx.wiSeq)return;
          ctx.wiData=data;ctx.wiError='';ctx.wiPending=false;wiPaint(ctx);
        }).catch(function(e){
          if(seq!==ctx.wiSeq)return;
          ctx.wiPending=false;ctx.wiError=e.code===429?'429 限流繁忙':e.code===503?'503 查询超时':e.message||'暂不可用';wiPaint(ctx);
        });
      },now?0:400);
    }
    function wiPaint(ctx) {
      var root=ctx.panelEl||ctx.el;
      if(!root)return;
      var el=root.querySelector('[data-s2p-wi-slot]');
      if(el)el.innerHTML=ctx===settings?wiSandbox(ctx):slaStrip(ctx);
      if(ctx===settings){
        el=root.querySelector('[data-s2p-sp-group-sla-matrix]');
        if(el)el.innerHTML=slaMatrix();
      }
    }
    function wiCard(label,num,hint,cls) {
      return '<div class="s2p-aq-wi-card '+(cls||'')+'">'+label+'<b>'+num+'</b><small>'+hint+'</small></div>';
    }
    function wiWarning(ctx) {
      return ctx.wiError?'<div class="s2p-aq-conflict-banner">预览暂不可用（'+escapeHtml(ctx.wiError)+'），上次快照仅供参考 '+wiButton('retry','立即重试')+'</div>':
        ctx.wiData&&ctx.wiData.group_topology_degraded?'<div class="s2p-aq-conflict-banner">分组拓扑只读降级，无法核实归属时暂停新增禁调。'+wiButton('retry','重试')+'</div>':'';
    }
    function wiRisk(r){return ({critical:'高危',spof:'单点',healthy:'健康',warning:'预警'})[r]||'—';}
    function wiDelta(a,b) {return escapeHtml(a)+' → '+escapeHtml(b);}
    function wiConc(g) {
      return g.concurrency_coverage==='unknown'?'未上报':(g.concurrency_coverage==='partial'?'~':'')+wiDelta(g.avail_concurrency_before,g.avail_concurrency_after)+' <small>'+wiDelta(g.avail_concurrency_ratio_before+'%',g.avail_concurrency_ratio_after+'%')+'</small>';
    }
    function slaStrip(ctx) {
      if(ctx.invalid)return '<span class="s2p-aq-wi-red">请先修正下方标红参数，再生成即时影响预演</span>';
      if(ctx.wiPending)return 'What-If · 本组预演（测算中...）<div class="s2p-aq-sla-preview-grid" aria-busy="true">'+
        [1,2,3,4].map(function(){return '<div class="s2p-aq-wi-card s2p-aq-wi-loading"></div>';}).join('')+'</div>';
      var d=ctx.wiData,g=d&&d.group_sla_diffs[0];
      if(wiWarning(ctx))return wiWarning(ctx);
      if(!g)return '暂无活跃账号';
      if(!g.policy_changed&&!g.net_account_changes_in_group&&!g.risk_worsened&&!g.risk_improved)return '✓ 本组零净影响';
      return 'What-If · 本组预演 '+(d.risk_gate.requires_confirmation?' · 保存需高危确认':'')+'<div class="s2p-aq-sla-preview-grid">'+
        wiCard('分组风险',wiDelta(wiRisk(g.risk_before),wiRisk(g.risk_after)),'',g.risk_worsened?'s2p-aq-wi-red':'')+
        wiCard('并发余量',wiConc(g),'')+wiCard('计划熔断',wiDelta(g.cb_planned_before,g.cb_planned_after),'护底拦截 '+g.cb_blocked_by_floor_after)+wiCard('受影响账号',g.net_account_changes_in_group+' 个','')+'</div>';
    }


    function wiChart(d) {
      var p=d.curve_preview, total=Math.max(1,d.account_diff_summary.total_accounts);
      function xy(score,priority){return [36+score*4.4,12+priority*0.185];}
      function line(points,base){
        return '<polyline fill="none" '+(base?'stroke="var(--s2p-wi-baseline-line)" stroke-width="1.75" stroke-dasharray="5 3"':'stroke="var(--s2p-accent)" stroke-width="2.25"')+' points="'+points.map(function(a){return xy(a.score,a.priority).join(',');}).join(' ')+'"/>';
      }
      return '<div class="s2p-aq-curve-grid"><div class="s2p-aq-curve-panel"><b>评分与优先级</b><svg viewBox="0 0 500 225" width="100%" role="img" aria-label="分数与优先级"><rect x="36" y="12" width="440" height="186" fill="var(--s2p-bg-subtle)"/><rect x="388" y="12" width="88" height="186" fill="var(--s2p-accent-bg)"/><path d="M36 12V198H476" fill="none" stroke="currentColor"/><g font-size="11" fill="currentColor"><text x="7" y="18">P1</text><text x="0" y="198">1000</text><text x="36" y="216">0</text><text x="235" y="216">评分</text><text x="458" y="216">100</text></g>'+
        line(p.candidate_curve_points,false)+line(p.baseline_curve_points,true)+d.account_diffs.map(function(a){
          var pos=xy(a.candidate_score,a.candidate_priority);
          return '<circle cx="'+pos[0]+'" cy="'+pos[1]+'" r="3" fill="var(--s2p-grp-'+(a.net_priority_delta>0?'critical-bar':a.net_priority_delta<0?'healthy-bar':'track-bg')+')"><title>'+escapeHtml(a.name)+'</title></circle>';
        }).join('')+'</svg>'+
          '<div class="s2p-aq-chart-legend"><span><i class="s2p-aq-wi-line"></i>基线</span><span><i class="s2p-aq-wi-line s2p-aq-wi-solid"></i>草稿</span>'+
          '<span><i class="s2p-aq-wi-dot"></i>净提权</span><span><i class="s2p-aq-wi-dot s2p-aq-wi-down"></i>净降权</span><span><i class="s2p-aq-wi-dot s2p-aq-wi-same"></i>不变或免疫</span></div></div>'+
          '<div class="s2p-aq-curve-panel"><b>优先级分布</b><div class="s2p-aq-chart-legend"><span><i class="s2p-aq-wi-key"></i>现状</span><span><i class="s2p-aq-wi-key s2p-aq-wi-same"></i>基线</span><span><i class="s2p-aq-wi-key s2p-aq-wi-draft"></i>草稿</span></div>'+
        p.distribution.map(function(v){return '<div class="s2p-aq-wi-bucket'+(v.candidate_count!==v.baseline_count?' s2p-aq-wi-different':'')+'">P'+escapeHtml(v.range)+'　现 '+v.current_count+' · 基 '+v.baseline_count+' → <b>候 '+v.candidate_count+'</b>'+
          ['current','baseline','candidate'].map(function(k){return '<div class="s2p-aq-wi-microbar'+(v[k+'_count']>0?' s2p-aq-wi-nonzero':'')+'" style="background:var(--s2p-'+(k==='candidate'?'accent':'wi-bar-'+k)+');width:'+100*v[k+'_count']/total+'%"></div>';}).join('')+'</div>';}).join('')+'</div></div>';
    }
    function wiTier(t) { return escapeHtml(t || 'v1(无分档)'); }
    function wiRiskBadge(level) {
      return '<span class="s2p-aq-grp-risk-badge s2p-aq-grp-risk-badge-'+escapeHtml(level)+'">'+wiRisk(level)+'</span>';
    }
    function wiReason(code) {
      var names={
        severe_high_ttft_avg:'首字延迟严重超标', high_ttft_avg_penalty:'平均首字延迟过高', severe_ttft_penalty:'严重首字延迟扣分',
        group_concurrency_floor_protected:'并发绝对值护底', group_concurrency_ratio_protected:'并发比例护底',
        group_account_floor_protected:'可用账号护底', group_cb_cap_reached:'已达分组熔断上限',
        ttft_circuit_break:'首字超时熔断', severe_ttft_circuit_break:'严重首字超时熔断',
        ttft_circuit_break_confirmed:'首字熔断已确认', t1_unverified_online:'缺少在线实战样本',
        t1_speed_penalty:'速度未达主力要求', t1_below_floor:'低于主力分数线',
        canary_aborted_circuit_rebreak:'金丝雀复断', low_tps_penalty:'输出速度过低'
      };
      return Object.prototype.hasOwnProperty.call(names,code)?names[code]:String(code).replace(/^step_clamped_max_(\d+)$/, '单次调整上限 $1');
    }
    function wiAccounts(d) {
      var rows=d.account_diffs.filter(function(a){return (!wiOnly||a.changed_fields.length)&&(!wiGroup||a.group_keys.indexOf(wiGroup)!==-1);});
      return '<div class="s2p-aq-wi-toolbar"><div class="s2p-aq-wi-filters"><label><input type="checkbox" data-wi-filter="accounts" '+(wiOnly?'checked':'')+'> 仅看净变动账号</label> <select class="s2p-aq-select" data-wi-filter="group"><option value="">全部分组</option>'+
        d.group_sla_diffs.map(function(g){return '<option value="'+escapeHtml(g.group_key)+'" '+(wiGroup===g.group_key?'selected':'')+'>'+escapeHtml(g.display_name)+' ('+g.net_account_changes_in_group+')</option>';}).join('')+'</select></div><span>显示 '+rows.length+' / 共 '+d.account_diff_summary.total_accounts+' 个账号</span></div>'+
        (d.accounts_truncated?'<div class="s2p-aq-wi-trunc-banner">ⓘ '+(rows.length>=500?'明细按影响严重度优先展示前 500 条账号。上方 KPI、分组与门控均基于全池计算。':'全池超 500 账号，接口已按高危优先级截断前 500 条，当前筛选命中 '+rows.length+' 条。KPI 与门控均基于全池计算。')+'</div>':'')+
        (!rows.length?'<p>当前筛选下无净变动账号 '+wiButton('all','切换查看全部基线账号')+'</p>':wiTable(['账号','归属分组','优先级 · 基线 → 草稿','分数与 Tier 跃迁','熔断与原因'],rows.map(function(a){
          var reasons=a.candidate_reasons||[],delta=a.net_priority_delta;
          return '<tr><td>'+wiName(a.name)+'<small>#'+a.account_id+' · '+escapeHtml(a.platform)+' · 并发 '+(a.concurrency_known?a.concurrency:'—')+(a.pinned?' Pin 免疫':a.manual_drained?' 人工 Drain':'')+'</small></td><td>'+wiName((a.group_names||a.group_keys).join(' / '))+'<small>'+escapeHtml(a.matched_policy_group_key||'')+'</small></td><td>'+wiDelta('P'+a.baseline_priority,'P'+a.candidate_priority)+' <b class="'+(delta>0?'s2p-aq-wi-red':'s2p-aq-wi-green')+'">'+(delta?(delta>0?'↓':'↑')+Math.abs(delta):'不变')+'</b><small>线上现状 P'+a.current_priority+'</small></td><td>'+wiDelta(a.baseline_score,a.candidate_score)+' ('+a.net_score_delta+')<small>'+wiTier(a.baseline_tier)+' → '+(a.tier_changed?'<span class="s2p-aq-sla-chip s2p-aq-sla-custom">'+wiTier(a.candidate_tier)+'</span>':wiTier(a.candidate_tier))+'</small></td><td>'+(a.cb_status_changed?(a.candidate_cb_planned?'新增熔断':'解除熔断'):a.cb_blocked_by_floor?'护底拦截':'')+'<small title="'+escapeHtml(reasons.join(', '))+'">'+escapeHtml(reasons.slice(0,2).map(wiReason).join(' · '))+'</small></td></tr>';
        }).join('')));
    }
    function wiSandbox(ctx) {
      var auto=ctx.draft.scoring.scheduling.mode==='auto';
      var d=ctx.wiData, header='<div class="s2p-aq-wi-head"><div class="s2p-aq-wi-title-group"><b>What-If 双态沙箱对比（基线 → 新草稿）</b><span class="s2p-aq-wi-mode '+(auto?'s2p-aq-wi-auto':'')+'">'+(auto?'自动生效模式':'预演模式')+'</span></div>'+wiButton('retry','重新测算')+'</div>';
      if(ctx.wiPending)return header+'<div class="s2p-aq-wi-loading">测算中...</div>';
      if(!d)return header+wiWarning(ctx);
      var s=d.account_diff_summary,gs=d.group_sla_diffs, changed=gs.filter(function(g){return g.policy_changed||g.net_account_changes_in_group||g.risk_worsened||g.risk_improved;});
      var worsened=gs.filter(function(g){return g.risk_worsened;}).length,only=changed.length&&!wiShowAll;
      var tab=wiTab===2?wiChart(d):wiTab===1?wiAccounts(d):
        '<p><label><input type="checkbox" data-wi-filter="groups" '+(only?'checked':'')+'> 仅看有变动分组 ('+changed.length+'/'+gs.length+')</label>　红边=风险恶化 · 绿边=风险改善</p>'+
        wiTable(['分组','风险状态','可用账号','可用并发','熔断与护底','T1 主力变化'],(only?changed:gs).map(function(g){
          return '<tr class="'+(g.risk_worsened?'s2p-aq-wi-worse':g.risk_improved?'s2p-aq-wi-better':'')+'"><td>'+wiName(g.display_name)+'<small>'+escapeHtml(g.platform)+' '+(g.policy_changed?'策略已改 ':'')+wiDelta(slaLabels[g.sla_tier_before]||'全局继承',slaLabels[g.sla_tier_after]||'全局继承')+'</small></td><td>'+wiRiskBadge(g.risk_before)+' → '+wiRiskBadge(g.risk_after)+'</td><td>'+wiDelta(g.avail_accounts_before,g.avail_accounts_after)+' / '+g.total_accounts+'</td><td>'+wiConc(g)+'</td><td>计划熔断 '+wiDelta(g.cb_planned_before,g.cb_planned_after)+(g.cb_blocked_by_floor_after?'<small class="s2p-aq-wi-green">护底拦截 '+g.cb_blocked_by_floor_after+'</small>':'')+'</td><td>'+wiDelta(g.t1_primary_count_before,g.t1_primary_count_after)+'</td></tr>';
        }).join(''));
      return header+'基线 v'+d.baseline_config_version+' · 快照 '+escapeHtml(new Date(d.snapshot_at).toLocaleTimeString())+
        (wiWarning(ctx)||(!changed.length&&!s.net_changed_count?'<p class="s2p-aq-wi-green">✓ 当前草稿零净影响，可切换查看基线曲线与号池分布。</p>':''))+
        '<div style="opacity:'+(ctx.wiError?'0.6':'1')+'"><div class="s2p-aq-wi-kpi-strip">'+
        wiCard('净变动账号',s.net_changed_count,'爆炸半径 '+s.blast_radius_pct+'%',s.blast_radius_pct>=30&&s.net_changed_count>=3?'s2p-aq-wi-red':'')+
        wiCard('净提权 / 净降权','↑'+s.net_promoted_count+' / ↓'+s.net_demoted_count,'Tier 跃迁 '+s.tier_changed_count+' 个')+
        wiCard('净新增熔断',s.newly_circuit_broken_count,'解除熔断 '+s.circuit_break_released_count+' 个',s.newly_circuit_broken_count?'s2p-aq-wi-red':'')+
        wiCard('护底拦截保护',s.cb_blocked_by_floor_count,'避免击穿并发/账号护底',s.cb_blocked_by_floor_count>0?'s2p-aq-wi-green':'')+
        wiCard('风险恶化分组',worsened+' 组','改善 '+gs.filter(function(g){return g.risk_improved;}).length+' · 策略变更 '+gs.filter(function(g){return g.policy_changed;}).length,worsened?'s2p-aq-wi-red':'')+
        '</div><div class="s2p-aq-wi-tabs">'+['分组 SLA 影响对比 '+changed.length,'账号净 Diff 明细 '+s.net_changed_count,'曲线与分布叠加'].map(function(label,i){return wiButton('tab','<span class="s2p-aq-wi-long">'+label+'</span><span class="s2p-aq-wi-short">'+['分组影响','账号变化','曲线与分布'][i]+'</span>',String(i),wiTab===i?'s2p-aq-btn-primary':'');}).join('')+'</div>'+tab+'</div>';
    }
    function wiConflict(ctx) {
      if(!ctx.conflict)return '';
      return '<div class="s2p-aq-conflict-banner" role="alert"><div><b>保存已中止，配置版本已更新（本地 v'+escapeHtml(ctx.draft.config_version)+' → 线上最新 v'+escapeHtml(ctx.conflict)+'）</b><br>配置已被其他操作（如一键 Pin 或其他标签页）更新。为防止覆盖线上保护，已拦截本次提交。'+(ctx===settings?'你的 FinOps 红线与分组覆盖草稿已保留。':'')+'</div>'+
        '<div class="s2p-aq-conflict-actions">'+(ctx===settings?wiButton('fresh','拉取最新配置','','s2p-aq-conflict-btn-primary')+wiButton('retain','暂留当前草稿'):wiButton('rebase','拉取最新版本并保留本组编辑','','s2p-aq-conflict-btn-primary')+wiButton('discard','放弃修改并刷新本组'))+'</div></div>';
    }
    function wiClick(b) {
      var act=b.getAttribute('data-s2p-wi'), k=b.getAttribute('data-key'), m=settings.draft&&settings.draft.scoring.group_policies;
      if(act==='retry'){wiPreview(settings,true);return;}
      if(act==='fresh'){settings.conflict=null;loadSettingsPanelData();return;}
      if(act==='retain'){settings.conflict=null;renderSettingsPanel();return;}
      if(act==='edit'){slaOpen(k,'draft',settings.draft,b);return;}
      if(act==='reset'||act==='clean'){
        if(act==='reset')delete m[k];
        else Object.keys(m).forEach(function(id){if(!slaActive().some(function(g){return id===g.group_key;}))delete m[id];});
        settings.dirty=true;scheduleCurvePreview();updateSettingsLiveFeedbackInPlace();return;
      }
      if(act==='all'){wiOnly=false;wiGroup='';}
      if(act==='tab')wiTab=Number(k);
      wiPaint(settings);
    }


    function slaClose() {
      if(!sla)return;
      var ctx=sla;sla=null;wiStop(ctx);ctx.el.remove();
      if(ctx.focus&&ctx.focus.focus)ctx.focus.focus();
    }
    function slaOpen(key,mode,cfg,focus) {
      slaClose();
      var el=document.createElement('div'),draft=mergeConfig(cfg);
      var list=mode==='atomic'?(sched.overviewData||{}).groups:slaActive();
      var group=(list||[]).filter(function(g){return g.group_key===key;})[0]||{display_name:key};
      var ctx=sla={key:key,mode:mode,el:el,draft:draft,group:group,focus:focus,original:draft.scoring.group_policies[key]};
      ctx.policy=Object.assign({},ctx.original||{});
      ctx.reset=!ctx.original;
      el.className='s2p-aq-sla-drawer-backdrop';
      document.body.appendChild(el);
      el.addEventListener('input',function(e){
        var input=e.target,field=input.getAttribute('data-sla-field');
        if(!field)return;
        ctx.reset=false;
        if(input.validity&&input.validity.badInput)ctx.policy[field]=NaN;
        else if(input.value==='')delete ctx.policy[field];
        else ctx.policy[field]=field==='note'?input.value:Number(input.value);
        slaSync(ctx);
      });
      el.addEventListener('click',function(e){
        if(ctx.busy||gate)return;
        var b=e.target.closest('[data-s2p-wi]');
        if(!b)return;
        var act=b.getAttribute('data-s2p-wi'),k=b.getAttribute('data-key');
        if(act==='cancel'){slaClose();return;}
        if(act==='retry'){wiPreview(ctx,true);return;}
        if(act==='rebase'||act==='discard'){
          apiFetch('/config').then(function(raw){
            if(sla!==ctx)return;
            if(act==='discard'){slaOpen(key,mode,raw,focus);return;}
            ctx.draft=mergeConfig(raw);
            var remote=ctx.draft.scoring.group_policies[key];
            ctx.message=JSON.stringify(remote)!==JSON.stringify(ctx.original)?'远端已修改本组策略，请核对后再保存或放弃修改。':'已同步最新版本，请重新核对。';
            ctx.original=remote;ctx.conflict=null;slaRender(ctx);
          }).catch(function(err){if(sla===ctx){ctx.message=err.message;slaRender(ctx);}});
          return;
        }
        if(act==='apply'){
          if(ctx.invalid)return;
          if(mode==='draft'){
            settings.draft.scoring.group_policies=ctx.draft.scoring.group_policies;
            settings.dirty=true;slaClose();updateSettingsLiveFeedbackInPlace();scheduleCurvePreview();return;
          }
          wiSubmit(ctx);return;
        }
        if(act==='preset'){ctx.reset=k==='global';ctx.policy=Object.assign({},slaPresets[k]||{});}
        if(act==='inherit'){delete ctx.policy[k];}
        if(act==='on'||act==='off'){ctx.reset=false;ctx.policy[k]=act==='on';}
        slaRender(ctx);
      });
      slaRender(ctx);
      el.querySelector('button').focus();
    }
    function slaRender(ctx) {
      var p=ctx.policy, g=ctx.group, v=slaDefaults(ctx.draft.scoring,p),fields=slaFields,el=ctx.el;
      var top=el.querySelector('.s2p-aq-sla-body'),scroll=top?top.scrollTop:0;
      function tri(k,label,yes,no){
        return '<div class="s2p-aq-sla-wide '+(k==='ttft_circuit_break_enabled'?'':'s2p-aq-sla-dep')+'">'+label+'<div class="s2p-aq-sla-tristate">'+['inherit','on','off'].map(function(a,i){
          return wiButton(a,['继承('+(v[k]?yes:no)+')',yes,no][i],k,(i===0?p[k]==null:p[k]===(i===1))?'s2p-aq-btn-primary':'');
        }).join('')+'</div></div>';
      }
      function field(f){
        var k=f[0];
        return '<div class="'+(fields.indexOf(f)<2?'s2p-aq-sla-dep':'')+'"><div class="s2p-aq-sla-label">'+f[1]+'<span data-sla-state="'+k+'"></span></div><input type="number" aria-label="'+f[1]+'" min="'+f[2]+'" max="'+f[3]+'" step="'+(f[4]?'any':'1')+'" data-sla-field="'+k+'" value="'+(p[k]==null?'':p[k])+'"><small data-sla-hint="'+k+'"></small></div>';
      }
      var advanced=fields.slice(5).filter(function(f){return p[f[0]]!=null;}).length;
      ctx.el.innerHTML='<section class="s2p-aq-sla-drawer" role="dialog" aria-modal="true" aria-label="分组 SLA 策略"><div class="s2p-aq-sla-head"><div class="s2p-aq-wi-head"><div class="s2p-aq-sla-head-title">'+wiName(g.display_name)+'<span class="s2p-aq-grp-plat-badge">'+escapeHtml(g.platform||'')+'</span>'+escapeHtml(formatGroupRateMultiplier(g.rate_multiplier))+slaBadge(ctx.reset?'global':p.sla_tier||'custom',p.note)+'</div>'+wiButton('cancel','关闭')+'</div>'+
        wiRisk(g.risk_level)+' · 可用账号 '+(g.available_accounts||0)+'/'+(g.total_accounts||0)+' · '+(g.total_concurrency?'可用并发 '+g.available_concurrency+'/'+g.total_concurrency:'并发未上报')+' · TTFT '+((g.effective_policy||v).ttft_circuit_break_avg_ms/1000)+'s'+
        '<div class="s2p-aq-sla-preset-seg">'+['vip','standard','batch','global'].map(function(k,i){return wiButton('preset',['VIP 极速','标准均衡','慢思考宽容','恢复全局继承'][i],k,(ctx.reset?k==='global':p.sla_tier===k)?'s2p-aq-btn-primary':'');}).join('')+'</div></div>'+
        '<div class="s2p-aq-sla-body"><div class="s2p-aq-sla-preview-strip" data-s2p-wi-slot></div><h3>熔断与并发护底</h3><div class="s2p-aq-sla-form">'+
        tri('ttft_circuit_break_enabled','TTFT 熔断开关','开启','关闭')+fields.slice(0,2).map(field).join('')+tri('ttft_circuit_break_disable_schedulable','熔断时执行动作','允许禁调','仅降权 T5')+
        fields.slice(2,5).map(field).join('')+'<p>账号、并发绝对值与占比同时生效，触发任一即阻断禁调。</p></div>'+
        '<details '+(advanced||p.note?'open':'')+'><summary>容量告警与分层微调 · 已自定义 '+advanced+'/7 项</summary><div class="s2p-aq-sla-form">'+fields.slice(5).map(field).join('')+
        '<label class="s2p-aq-sla-wide">运营备注 <span data-sla-count></span><input maxlength="120" data-sla-field="note" value="'+escapeHtml(p.note||'')+'"></label></div></details></div>'+
        '<div class="s2p-aq-sla-foot">'+wiConflict(ctx)+(ctx.message?'<p class="s2p-aq-conflict-banner">'+escapeHtml(ctx.message)+wiButton('discard','放弃修改并刷新本组')+'</p>':'')+
        (ctx.mode==='draft'?'<small>将在下方 What-If 联合预演，点击「保存插件配置」后统一生效</small>':'')+
        '<div class="s2p-aq-wi-head"><span data-sla-version></span>'+wiButton('cancel','取消')+wiButton('apply','保存本组策略','','s2p-aq-btn-primary')+'</div></div></section>';
      slaSync(ctx);
      el.querySelector('.s2p-aq-sla-body').scrollTop=scroll;
    }
    function slaSync(ctx) {
      var p=ctx.policy,sc=ctx.draft.scoring,v=slaDefaults(sc,p),el=ctx.el,changes=0;
      ctx.invalid=false;
      slaFields.forEach(function(f,i){
        var k=f[0],n=p[k],input=el.querySelector('[data-sla-field="'+k+'"]');
        var invalid=n!=null&&!(i===8&&n===0)&&(!isFinite(n)||n<f[2]||n>f[3]||(!f[4]&&n!==Math.floor(n)));
        ctx.invalid=ctx.invalid||invalid;
        input.placeholder='继承全局：'+v[k];
        input.className=invalid?'s2p-aq-sla-invalid':n==null?'s2p-aq-sla-inherit':'s2p-aq-sla-set';
        el.querySelector('[data-sla-state="'+k+'"]').innerHTML=n==null?input.placeholder:'已覆盖 '+wiButton('inherit','↺ 继承',k);
        var hint=el.querySelector('[data-sla-hint="'+k+'"]');
        hint.className=invalid?'s2p-aq-wi-red':'';
        hint.textContent=invalid?'有效范围 '+(i===8?'0 或 ':'')+f[2]+' – '+f[3]:n===0?'已显式设为 0，'+(i===1?'本组禁止插件自动禁调':i===5?'仅在账号归零时触发数量告警':'关闭本项阈值')+'，留空继承全局':i===4&&n>ctx.group.total_concurrency&&ctx.group.total_concurrency>0?'高于当前组总并发，保存后将进入高危并阻断自动禁调':'';
      });
      var disabled=!(p.ttft_circuit_break_enabled==null?v.ttft_circuit_break_enabled:p.ttft_circuit_break_enabled);
      Array.prototype.forEach.call(el.querySelectorAll('.s2p-aq-sla-dep'),function(d){d.style.opacity=disabled?'0.55':'1';d.title=disabled?'TTFT 熔断已关闭，此项暂不生效':'';});
      el.querySelector('[data-sla-count]').textContent=(p.note||'').length+' / 120';
      if(ctx.reset)delete sc.group_policies[ctx.key];else sc.group_policies[ctx.key]=Object.assign({sla_tier:'custom'},p);
      Object.keys(Object.assign({},ctx.original,p)).forEach(function(k){if((ctx.original||{})[k]!==p[k])changes++;});
      el.querySelector('[data-sla-version]').textContent='配置 v'+ctx.draft.config_version+' · '+(ctx.reset?'将恢复全局继承':changes?'已改 '+changes+' 项':'无未保存修改');
      var submit=el.querySelector('[data-s2p-wi="apply"]');
      submit.textContent=ctx.mode==='draft'?'应用到设置草稿':ctx.reset?'确认恢复全局继承':'保存本组策略';
      submit.disabled=ctx.invalid||ctx.busy;
      if(ctx.invalid){wiStop(ctx);wiPaint(ctx);}else wiPreview(ctx,false);
    }


    var wiReasons={
      blast_radius_high:'爆炸半径达到高位，影响账号比例较高',
      group_risk_worsened_critical:'分组风险恶化至高危（Critical）',
      group_risk_worsened_spof:'分组风险恶化至单点（SPOF）',
      newly_circuit_break_planned:'新策略将触发新增账号自动熔断',
      algorithm_version_changed:'切换了核心评分引擎版本（v1 ↔ v2）',
      auto_mode_blast_radius_elevated:'自动调度下影响账号比例达到 15%',
      concurrency_floor_tightened_breach:'收紧并发护底后将低于安全余量',
      what_if_olap_unavailable:'OLAP 暂不可用，无法核实本次发布影响'
    };
    function gateClose() {
      if(!gate)return;
      var old=gate;gate=null;old.el.remove();
      if(old.focus&&old.focus.focus)old.focus.focus();
    }
    function gateOpen(ctx,d,commit,cancel) {
      var g=d.risk_gate, s=d.account_diff_summary, el=document.createElement('div');
      var auto=d.scheduling_mode==='auto', critical=g.level==='critical', required=critical||auto||g.degraded_olap;
      var worse=(d.group_sla_diffs||[]).filter(function(a){return a.risk_worsened;});
      function row(a){return '<div class="s2p-aq-gate-worse-row">'+wiName(a.display_name)+' '+wiDelta(wiRisk(a.risk_before),wiRisk(a.risk_after))+' · 并发 '+wiConc(a)+' · 新增熔断 +'+Math.max(0,a.cb_planned_after-a.cb_planned_before)+'</div>';}
      var root=ctx===state?state.modalEl:ctx===settings?settings.panelEl:ctx.el;
      var pending=root && root.querySelector(ctx===state?'[data-s2p-modal-save]':ctx===settings?'[data-s2p-sp-save]':'[data-s2p-wi="apply"]');
      var previous=pending && pending.textContent;
      if(pending){pending.disabled=true;pending.textContent='待高危确认...';}
      function finish(){
        gateClose();
        if(pending){pending.textContent=previous;pending.disabled=false;}
      }
      function stat(label,value){return '<div class="s2p-aq-gate-kpi">'+label+'<b>'+escapeHtml(value)+'</b></div>';}
      gate={el:el,focus:document.activeElement,cancel:function(){finish();cancel();}};
      el.className='s2p-aq-gate-modal-backdrop';
      el.innerHTML='<section class="s2p-aq-gate-modal '+(critical?'s2p-aq-gate-critical':'')+'" role="dialog" aria-modal="true" aria-label="高危策略变更确认"><div class="s2p-aq-gate-head"><b>⚠ '+(critical?'高危策略变更确认 · 存在分组降级或熔断风险':'策略影响面较大 · 请核验后确认保存')+'</b><p>'+escapeHtml(g.summary)+'</p></div><div class="s2p-aq-gate-body">'+
        (g.degraded_olap?'<div class="s2p-aq-conflict-banner">OLAP 预演不可用，当前影响未知。仅在确认风险后应急提交。</div>':'')+
        (auto?'<div class="s2p-aq-conflict-banner">自动调度模式已开启（auto），新策略将在下一调度周期自动写入上游路由并生效。</div>':'<div class="s2p-aq-gate-dryrun-banner">安全预演模式（dry_run），保存后不会立即改写上游路由。</div>')+
        (s?'<div class="s2p-aq-gate-kpis">'+stat('爆炸半径',s.blast_radius_pct+'%')+stat('净新增熔断',s.newly_circuit_broken_count+' 个')+stat('恶化至高危/单点',worse.filter(function(x){return x.risk_after!=='warning';}).length+' 组')+'</div>':'')+
        '<ul>'+g.reasons.map(function(r){return '<li>'+escapeHtml(wiReasons[r]||r)+'</li>';}).join('')+'</ul>'+(worse.length?'<div class="s2p-aq-gate-worse-list">':'')+worse.slice(0,5).map(row).join('')+
        (worse.length>5?'<details><summary>展开其余 '+(worse.length-5)+' 个分组</summary>'+worse.slice(5).map(row).join('')+'</details>':'')+(worse.length?'</div>':'')+
        '<label>变更原因（可选，将记录至审计日志） <span>0 / 200</span><textarea rows="2" maxlength="200" placeholder="例如 VIP 专线收紧 TTFT 熔断至 8s"></textarea></label>'+
        (required?'<label class="s2p-aq-gate-ack-row"><input type="checkbox"> 我已核对上述风险影响，确认提交本次策略保存</label>':'')+
        '</div><div class="s2p-aq-gate-foot">'+wiButton('back','返回修改')+wiButton('confirm',g.degraded_olap?'确认应急提交':auto?'确认保存并生效':'确认保存策略','',critical||auto?'s2p-aq-btn-danger-solid':'s2p-aq-gate-btn-warn')+'</div></section>';
      document.body.appendChild(el);
      var ok=el.querySelector('[data-s2p-wi="confirm"]'),back=el.querySelector('button'),reason=el.querySelector('textarea'),ack=el.querySelector('input');
      ok.disabled=!!required;
      if(ack)ack.onchange=function(){ok.disabled=!ack.checked;};
      reason.oninput=function(){reason.parentNode.querySelector('span').textContent=reason.value.length+' / 200';};
      back.onclick=gate.cancel;back.focus();
      ok.onclick=function(){if(required&&!ack.checked)return;finish();commit(true,reason.value);};
    }
    function wiSubmit(ctx) {
      if(ctx.busy)return;
      var atomic=ctx!==settings, cfg=mergeConfig(ctx.draft), groupKey=ctx.key;
      var root=atomic?ctx.el:ctx.panelEl;
      var button=root.querySelector(atomic?'[data-s2p-wi="apply"]':'[data-s2p-sp-save]');
      ctx.busy=true;
      var label=button?button.textContent:'';
      if(!button)button={};
      button.disabled=true;button.textContent='风险评估中...';
      function active(){return atomic?sla===ctx:settings.mounted&&ctx===settings&&settings.panelEl===root;}
      function cancel(){ctx.busy=false;button.disabled=false;button.textContent=label;}
      function problem(e){
        if(!active())return;
        e = e || {};
        if(e.data && e.data.risk_gate && e.reason==='HIGH_RISK_CONFIG_CONFIRM_REQUIRED'){
          gateOpen(ctx,{risk_gate:e.data.risk_gate,scheduling_mode:cfg.scoring.scheduling.mode},commit,cancel);return;
        }
        cancel();
        if (e.reason === 'CONFIG_VERSION_CONFLICT') {
          ctx.conflict = e.data && e.data.current_config_version > 0 ? e.data.current_config_version : '未知';
        }
        if(atomic){ctx.message=ctx.conflict?'':e.message;slaRender(ctx);}
        else{settings.saving=false;settings.statusText=e.message||'保存失败';settings.statusType='err';renderSettingsPanel();}
      }
      function commit(ack,reason) {
        if(!active())return;
        button.disabled=true;button.textContent='保存中...';
        if(JSON.stringify(mergeConfig(ctx.draft))!==JSON.stringify(cfg)){problem({message:'草稿已更改，请重新预演后提交'});return;}
        var version=cfg.config_version, policy=cfg.scoring.group_policies[groupKey];
        if(!atomic){saveSettingsPanelConfig(true,ack,reason,problem,cancel);return;}
        var url='/scoring/group-policies/'+encodeURIComponent(groupKey);
        var opts={method:'PUT',body:withExpectedVersion({policy:policy,enforce_what_if_gate:true,high_risk_ack:ack,reason:reason},version)};
        if(!policy){
          url+='?'+(version>0?'expected_config_version='+version+'&':'')+'enforce_what_if_gate=true&high_risk_ack='+ack+'&reason='+encodeURIComponent(reason);
          opts={method:'DELETE'};
        }
        apiFetch(url,opts).then(function(res){
          if(!active())return;
          cfg.config_version=res.config_version;
          if(res.policy)cfg.scoring.group_policies[groupKey]=res.policy;
          state.config=cfg;slaClose();invalidateSchedCachesAndRefresh();showGroupPinToast('ok','分组策略已保存');
        }).catch(problem);
      }
      wiStop(ctx);ctx.wiPending=false;
      apiFetch('/scoring/what-if',{method:'POST',body:wiPayload(cfg.scoring),ignore404:true}).then(function(d){
        if(!active())return;
        if(cfg.config_version>0 && d.baseline_config_version!==cfg.config_version){problem({reason:'CONFIG_VERSION_CONFLICT',data:{current_config_version:d.baseline_config_version}});return;}
        if(d.risk_gate.requires_confirmation)gateOpen(ctx,d,commit,cancel);else commit(false,'');
      },function(e){
        if(e.code===429||e.code===503||e.code>=500)commit(false,'');
        else problem(e);
      });
    }
    function wiKey(e) {
      if(!gate&&!sla)return;
      if(e.key==='Escape'){e.preventDefault();e.stopImmediatePropagation();if(gate)gate.cancel();else if(!sla.busy)slaClose();}
      if(e.key==='Tab'){
        var fields=(gate||sla).el.querySelectorAll('input:enabled,textarea:enabled,button:enabled,summary');
        var end=e.shiftKey?0:fields.length-1;
        if(fields.length&&document.activeElement===fields[end]){e.preventDefault();fields[fields.length-1-end].focus();}
      }
    }


    function scheduleCurvePreview() {
      if(settings.mounted && settings.draft.config_version){wiPreview(settings,false);return;}
      if (!settings.mounted) return;
      if (settings.curveTimer) window.clearTimeout(settings.curveTimer);
      settings.curveTimer = window.setTimeout(function () {
        settings.curveTimer = null;
        fetchCurvePreviewNow();
      }, 180);
    }

    function normalizeCurveForRequest(sc) {
      var c = Object.assign({}, sc.curve);
      var pMin = Math.max(1, parseInt(c.priority_min, 10) || 1);
      var pMax = Math.max(pMin + 1, parseInt(c.priority_max, 10) || 1000);
      c.priority_min = pMin;
      c.priority_max = pMax;
      if (c.head_priority_ceil == null || isNaN(Number(c.head_priority_ceil))) {
        c.head_priority_ceil = Math.min(pMax - 1, Math.max(pMin + 1, 20));
      }
      if (c.tail_steepness == null || isNaN(Number(c.tail_steepness))) {
        c.tail_steepness = 2.4;
      }
      if (Array.isArray(c.head_tiers)) {
        c.head_tiers = c.head_tiers.map(function (t) {
          return {
            min_score: Number(t.min_score),
            priority: Math.max(pMin, Math.min(pMax, Math.round(Number(t.priority))))
          };
        });
      }
      return c;
    }

    function normalizeV2ForRequest(sc) {
      var v2 = (sc && sc.v2 && typeof sc.v2 === 'object') ? sc.v2 : DEFAULT_SCORING_CONFIG.v2;
      var vt = (v2.tiers && typeof v2.tiers === 'object') ? v2.tiers : DEFAULT_SCORING_CONFIG.v2.tiers;
      return {
        tiers: {
          primary: Math.round(Number(vt.primary) || 1),
          secondary: Math.round(Number(vt.secondary) || 10),
          standby: Math.round(Number(vt.standby) || 50),
          degraded: Math.round(Number(vt.degraded) || 200),
          quarantine: Math.round(Number(vt.quarantine) || 600),
          dead: Math.round(Number(vt.dead) || 950)
        },
        head_gap_points: Number(v2.head_gap_points),
        head_min_score: Number(v2.head_min_score),
        min_proven_samples: Number(v2.min_proven_samples),
        tier_hysteresis_margin: Number(v2.tier_hysteresis_margin),
        demote_confirm_ticks: Math.round(Number(v2.demote_confirm_ticks) || 2),
        promote_confirm_ticks: Math.round(Number(v2.promote_confirm_ticks) || 5),
        min_hold_seconds: Math.round(Number(v2.min_hold_seconds) || 0),
        canary_enabled: v2.canary_enabled !== false,
        quarantine_wait_minutes: Math.round(Number(v2.quarantine_wait_minutes) || 30),
        canary_duration_minutes: Math.round(Number(v2.canary_duration_minutes) || 15),
        canary_backoff_base_minutes: Math.round(Number(v2.canary_backoff_base_minutes) || 30),
        max_canaries_per_group: Math.round(Number(v2.max_canaries_per_group) || 1),
        auth_lock_minutes: Math.round(Number(v2.auth_lock_minutes) != null && isFinite(Number(v2.auth_lock_minutes)) ? Number(v2.auth_lock_minutes) : 120),
        ttft_circuit_break_enabled: v2.ttft_circuit_break_enabled !== false,
        ttft_circuit_break_avg_ms: Math.round(Number(v2.ttft_circuit_break_avg_ms) || 15000),
        ttft_circuit_break_min_samples: Math.round(Number(v2.ttft_circuit_break_min_samples) || 5),
        ttft_circuit_break_min_slow_count: Math.round(Number(v2.ttft_circuit_break_min_slow_count) || 3),
        ttft_circuit_break_min_span_seconds: Math.round(Number(v2.ttft_circuit_break_min_span_seconds) || 180),
        ttft_circuit_break_confirm_ticks: Math.round(Number(v2.ttft_circuit_break_confirm_ticks) || 3),
        ttft_circuit_break_max_group_disable_pct: Math.round(Number(v2.ttft_circuit_break_max_group_disable_pct) || 50),
        ttft_circuit_break_minutes: Math.round(Number(v2.ttft_circuit_break_minutes) || 60),
        ttft_circuit_break_disable_schedulable: v2.ttft_circuit_break_disable_schedulable !== false,
        cold_start_explore_enabled: v2.cold_start_explore_enabled !== false,
        explore_duration_minutes: Math.round(Number(v2.explore_duration_minutes) || 10),
        explore_cooldown_minutes: Math.round(Number(v2.explore_cooldown_minutes) || 120),
        explore_min_samples: Math.round(Number(v2.explore_min_samples) || 2)
      };
    }

    function fetchCurvePreviewNow() {
      if(settings.mounted && settings.draft.config_version){wiPreview(settings,true);return;}
      if (!settings.mounted || !settings.active) return;
      var sc = settings.draft.scoring;
      if (!sc || validateScoringConfig(sc)) {
        updateCurvePreviewInPlace();
        return;
      }
      if (settings.curveAbortController) {
        try { settings.curveAbortController.abort(); } catch (_) {}
      }
      var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
      settings.curveAbortController = controller;
      settings.curveLoading = true;
      settings.curveError = null;
      updateCurvePreviewInPlace();

      var algVer = (sc.algorithm_version || 'v2').toLowerCase();
      var dimsPayload = normalizeDimensionsObj(sc.dimensions);
      var weightsPayload = {
        reliability: Number(sc.weights && sc.weights.reliability) || 0,
        ttft: Number(sc.weights && sc.weights.ttft) || 0,
        latency: Number(sc.weights && sc.weights.latency) || 0,
        stability: Number(sc.weights && sc.weights.stability) || 0,
        cache_rate: Number(sc.weights && sc.weights.cache_rate) || 0
      };
      var crCfg = sc.cache_rate || DEFAULT_SCORING_CONFIG.cache_rate;
      var cacheRatePayload = {
        good_pct: Number(crCfg.good_pct),
        warn_pct: Number(crCfg.warn_pct),
        min_input_tokens: Math.round(Number(crCfg.min_input_tokens) || 0),
        min_requests: Math.round(Number(crCfg.min_requests) || 3)
      };
      var tpsCfg = sc.tps || DEFAULT_SCORING_CONFIG.tps;
      var tpsPayload = {
        enabled: tpsCfg.enabled !== false,
        good_tps: Number(tpsCfg.good_tps),
        warn_tps: Number(tpsCfg.warn_tps),
        max_penalty: Number(tpsCfg.max_penalty),
        min_samples: Math.round(Number(tpsCfg.min_samples) || 3)
      };
      var ttftPenCfg = sc.ttft_penalty || DEFAULT_SCORING_CONFIG.ttft_penalty;
      var ttftPenPayload = {
        enabled: ttftPenCfg.enabled !== false,
        warn_ms: Math.round(Number(ttftPenCfg.warn_ms) || 10000),
        max_penalty: Number(ttftPenCfg.max_penalty),
        min_samples: Math.round(Number(ttftPenCfg.min_samples) || 3)
      };
      var allowFallback = !sc.latency || sc.latency.allow_duration_fallback !== false;
      var missingPolicy = (sc.scheduling && sc.scheduling.missing_active_data_policy) || 'hold_priority';

      apiFetch('/scoring/preview-curve', {
        method: 'POST',
        body: {
          algorithm_version: algVer,
          v2: normalizeV2ForRequest(sc),
          curve: normalizeCurveForRequest(sc),
          dimensions: dimsPayload,
          weights: weightsPayload,
          cache_rate: cacheRatePayload,
          tps: tpsPayload,
          ttft_penalty: ttftPenPayload,
          allow_duration_fallback: allowFallback,
          missing_active_data_policy: missingPolicy,
          step: 2,
          include_accounts: true
        },
        ignore404: true,
        signal: controller ? controller.signal : undefined
      }).then(function (data) {
        if (!settings.mounted) return;
        settings.curveLoading = false;
        settings.curvePreview = data;
        settings.curveError = null;
        updateCurvePreviewInPlace();
      }).catch(function (err) {
        if (!settings.mounted) return;
        if (err && err.name === 'AbortError') return;
        settings.curveLoading = false;
        settings.curveError = (err && err.message) ? err.message : null;
        updateCurvePreviewInPlace();
      });
    }

    function buildCurvePreviewSvgHtml(curveCfg, preview, sc) {
      var W = 440;
      var H = 228;
      var padL = 42;
      var padR = 14;
      var padT = 14;
      var padB = 26;
      var plotW = W - padL - padR;
      var plotH = H - padT - padB;

      var algVer = (sc && sc.algorithm_version ? sc.algorithm_version : ((preview && preview.algorithm_version) || 'v2')).toLowerCase();
      var isV2 = algVer === 'v2';
      var v2Cfg = (sc && sc.v2) ? sc.v2 : DEFAULT_SCORING_CONFIG.v2;
      var v2Tiers = (v2Cfg && v2Cfg.tiers) ? v2Cfg.tiers : DEFAULT_SCORING_CONFIG.v2.tiers;

      var pMin = isV2 ? 1 : Math.max(1, Number(curveCfg.priority_min) || 1);
      var pMax = isV2 ? 1000 : Math.max(pMin + 1, Number(curveCfg.priority_max) || 1000);
      var sHead = isV2
        ? Math.max(50, Math.min(95, Number(v2Cfg.head_min_score) || 60))
        : Math.max(1, Math.min(99, Number(curveCfg.head_score_threshold) || 80));
      var pHead = isV2
        ? Math.max(pMin + 1, Math.min(pMax - 1, Number(v2Tiers.secondary) || 10))
        : Math.max(pMin + 1, Math.min(pMax - 1, Number(curveCfg.head_priority_ceil) || 20));

      var xOf = function (score) { return padL + (Math.max(0, Math.min(100, score)) / 100) * plotW; };
      // Top = pMin (高优), Bottom = pMax (低优)
      var yOf = function (prio) { return padT + ((Math.max(pMin, Math.min(pMax, prio)) - pMin) / (pMax - pMin)) * plotH; };

      var pts = (preview && Array.isArray(preview.curve_points) && preview.curve_points.length > 0)
        ? preview.curve_points
        : (isV2 ? computeLocalV2CurvePoints(v2Cfg) : computeLocalCurvePoints(curveCfg));

      var xHead = xOf(sHead);
      var yHead = yOf(pHead);

      var parts = [];
      parts.push('<svg class="s2p-aq-svg" viewBox="0 0 ' + W + ' ' + H + '" preserveAspectRatio="xMidYMid meet">');

      // Shaded zones: Tail-Separation (left) & Head-Clustering (right)
      parts.push('<rect x="' + padL + '" y="' + padT + '" width="' + (xHead - padL).toFixed(1) + '" height="' + plotH + '" fill="rgba(245,158,11,0.06)"/>');
      parts.push('<rect x="' + xHead.toFixed(1) + '" y="' + padT + '" width="' + (padL + plotW - xHead).toFixed(1) + '" height="' + plotH + '" fill="rgba(16,185,129,0.09)"/>');

      // Grid lines & dynamic Y-axis ticks (always includes priority_min, priority_max, and head_priority_ceil)
      var yTicks = [pMin, Math.round(pMin + (pMax - pMin) * 0.25), Math.round(pMin + (pMax - pMin) * 0.5), Math.round(pMin + (pMax - pMin) * 0.75), pMax];
      for (var yi = 0; yi < yTicks.length; yi++) {
        var yy = yOf(yTicks[yi]);
        parts.push('<line x1="' + padL + '" y1="' + yy.toFixed(1) + '" x2="' + (W - padR) + '" y2="' + yy.toFixed(1) + '" stroke="var(--s2p-chart-grid)" stroke-width="1"/>');
        parts.push('<text x="' + (padL - 5) + '" y="' + (yy + 3).toFixed(1) + '" text-anchor="end" fill="var(--s2p-text-muted)" font-size="9">P' + yTicks[yi] + '</text>');
      }
      // Dynamic head_priority_ceil label on Y-axis (if enough clearance) or annotated directly on the dashed line
      if (yHead - yOf(pMin) >= 13 && yOf(yTicks[1]) - yHead >= 13) {
        parts.push('<text x="' + (padL - 5) + '" y="' + (yHead + 3).toFixed(1) + '" text-anchor="end" fill="#0d9488" font-size="8.5" font-weight="600">P' + pHead + '</text>');
      } else {
        parts.push('<text x="' + (xHead - 5).toFixed(1) + '" y="' + Math.max(padT + 10, yHead + 11).toFixed(1) + '" text-anchor="end" fill="#0d9488" font-size="8.5" font-weight="600">' + (isV2 ? 'T2 备选 P' : '头部上界 P') + pHead + '</text>');
      }

      var xTicks = [0, 20, 40, 60, 80, 100];
      for (var xi = 0; xi < xTicks.length; xi++) {
        var xx = xOf(xTicks[xi]);
        parts.push('<text x="' + xx.toFixed(1) + '" y="' + (H - 8) + '" text-anchor="middle" fill="var(--s2p-text-muted)" font-size="9">' + xTicks[xi] + '</text>');
      }

      // Zone guide lines & labels
      parts.push('<line x1="' + xHead.toFixed(1) + '" y1="' + padT + '" x2="' + xHead.toFixed(1) + '" y2="' + (padT + plotH) + '" stroke="#10b981" stroke-width="1" stroke-dasharray="3,3" opacity="0.7"/>');
      parts.push('<line x1="' + padL + '" y1="' + yHead.toFixed(1) + '" x2="' + (W - padR) + '" y2="' + yHead.toFixed(1) + '" stroke="#14b8a6" stroke-width="1" stroke-dasharray="3,3" opacity="0.55"/>');
      parts.push('<text x="' + (padL + 6) + '" y="' + (padT + 12) + '" fill="var(--s2p-degraded-fg)" font-size="9" opacity="0.85">' + (isV2 ? '离散降级 / 隔离区 (S &lt; ' + sHead + ')' : '尾部陡峭隔离区 (S &lt; ' + sHead + ')') + '</text>');
      parts.push('<text x="' + (W - padR - 4) + '" y="' + (padT + 12) + '" text-anchor="end" fill="var(--s2p-healthy-fg)" font-size="9" font-weight="600">' + (isV2 ? '组内平顶主力区' : '头部聚集区') + '</text>');

      // Continuous reference curve (dashed)
      var contPath = [];
      var activePath = [];
      for (var i = 0; i < pts.length; i++) {
        var pt = pts[i];
        var px = xOf(pt.score).toFixed(1);
        var pyAct = yOf(pt.priority).toFixed(1);
        var pyCont = yOf(pt.continuous_priority != null ? pt.continuous_priority : pt.priority).toFixed(1);
        contPath.push((i === 0 ? 'M' : 'L') + px + ' ' + pyCont);
        activePath.push((i === 0 ? 'M' : 'L') + px + ' ' + pyAct);
      }
      if (!isV2 && curveCfg.head_bucket_mode === 'tiered') {
        parts.push('<path d="' + contPath.join(' ') + '" fill="none" stroke="#94a3b8" stroke-width="1.3" stroke-dasharray="4,3" opacity="0.75"/>');
      }
      parts.push('<path d="' + activePath.join(' ') + '" fill="none" stroke="#14b8a6" stroke-width="2.4" stroke-linejoin="round" stroke-linecap="round"/>');

      // Scatter dots for simulated accounts
      var simAccs = (preview && Array.isArray(preview.simulated_accounts)) ? preview.simulated_accounts : [];
      for (var a = 0; a < simAccs.length; a++) {
        var sa = simAccs[a];
        var isMissing = !!(sa.missing_active_signal || sa.hysteresis_status === 'insufficient_data');
        var ax = xOf(sa.dynamic_score).toFixed(1);
        var ay = yOf(sa.simulated_priority).toFixed(1);
        var fill = (sa.pinned || isMissing)
          ? '#94a3b8'
          : (sa.priority_delta < 0 ? '#10b981' : (sa.priority_delta > 0 ? '#ef4444' : '#0ea5e9'));
        var tierSuffix = sa.assigned_tier ? (' [' + sa.assigned_tier + ']') : '';
        var tip = (sa.name || ('#' + sa.account_id)) + tierSuffix +
          (isMissing
            ? (' · 缺信号保持 P' + sa.current_priority)
            : (' · 分 ' + Number(sa.dynamic_score).toFixed(1) + ' · P' + sa.current_priority + '→P' + sa.simulated_priority + (sa.pinned ? ' (已固定)' : '')));
        parts.push('<circle cx="' + ax + '" cy="' + ay + '" r="3.6" fill="' + fill + '" stroke="var(--s2p-bg-surface)" stroke-width="1.2"><title>' + escapeHtml(tip) + '</title></circle>');
      }

      parts.push('</svg>');
      return parts.join('');
    }

    function renderCurvePreviewSectionHtml() {
      var sc = settings.draft.scoring;
      var preview = settings.curvePreview;
      var algVer = (sc.algorithm_version || 'v2').toLowerCase();
      var isV2 = algVer === 'v2';
      var v2T = (sc.v2 && sc.v2.tiers) ? sc.v2.tiers : DEFAULT_SCORING_CONFIG.v2.tiers;
      var svgHtml = buildCurvePreviewSvgHtml(sc.curve, preview, sc);

      var pMin = Math.max(1, Number(sc.curve.priority_min) || 1);
      var pMax = Math.max(pMin + 1, Number(sc.curve.priority_max) || 1000);
      var pHead = Math.max(pMin + 1, Math.min(pMax - 1, Number(sc.curve.head_priority_ceil) || 20));
      var chartTitle = isV2
        ? ('Engine v2 离散 6 档映射阶梯 (T1 P' + escapeHtml(v2T.primary) + ' .. T6 P' + escapeHtml(v2T.dead) + ')')
        : ('非线性映射曲线 (P' + escapeHtml(pMin) + ' / 头部 P' + escapeHtml(pHead) + ' / P' + escapeHtml(pMax) + ')');

      var dist = (preview && Array.isArray(preview.distribution)) ? preview.distribution : [];
      var maxCnt = 1;
      for (var i = 0; i < dist.length; i++) {
        if (dist[i].current_count > maxCnt) maxCnt = dist[i].current_count;
        if (dist[i].simulated_count > maxCnt) maxCnt = dist[i].simulated_count;
      }

      var distHtml = dist.length > 0
        ? '<div class="s2p-aq-dist-bars">' + dist.map(function (b) {
            var curW = Math.round((b.current_count / maxCnt) * 100);
            var simW = Math.round((b.simulated_count / maxCnt) * 100);
            return '<div class="s2p-aq-dist-row">' +
              '<span style="color:var(--s2p-text-muted);font-family:var(--s2p-font-mono)">P' + escapeHtml(b.range) + '</span>' +
              '<div class="s2p-aq-dist-dual">' +
                '<div class="s2p-aq-dist-bar" style="width:' + curW + '%;background:#94a3b8" title="当前: ' + b.current_count + '"></div>' +
                '<div class="s2p-aq-dist-bar" style="width:' + simW + '%;background:#14b8a6" title="模拟: ' + b.simulated_count + '"></div>' +
              '</div>' +
              '<span style="text-align:right;color:var(--s2p-text-secondary)">' + b.current_count + '→<strong>' + b.simulated_count + '</strong></span>' +
            '</div>';
          }).join('') + '</div>'
        : '<div class="s2p-aq-empty-box" style="padding:12px">' + (settings.curveLoading ? '正在模拟当前号池分布...' : '暂无账号分布预览') + '</div>';

      var imp = preview && preview.impact_summary ? preview.impact_summary : null;
      var impactHtml = imp
        ? '<div class="s2p-aq-impact-pills">' +
            '<span class="s2p-aq-chip s2p-aq-chip-info">将变动 ' + (imp.would_change_count || 0) + ' / ' + (imp.total_accounts || 0) + ' 个账号</span>' +
            '<span class="s2p-aq-chip s2p-aq-chip-promote">提权 ↑ ' + (imp.promoted_count || 0) + '</span>' +
            '<span class="s2p-aq-chip s2p-aq-chip-429">降权 ↓ ' + (imp.demoted_count || 0) + '</span>' +
            (imp.pinned_skipped_count > 0 ? '<span class="s2p-aq-chip s2p-aq-chip-other">固定跳过 ' + imp.pinned_skipped_count + '</span>' : '') +
            (imp.missing_signal_skipped_count > 0 ? '<span class="s2p-aq-chip s2p-aq-chip-missing">缺信号跳过 ' + imp.missing_signal_skipped_count + '</span>' : '') +
          '</div>'
        : '';

      return '<div class="s2p-aq-curve-grid">' +
        '<div class="s2p-aq-curve-panel">' +
          '<div class="s2p-aq-thresh-head">' +
            '<span class="s2p-aq-thresh-title">' + chartTitle + '</span>' +
            '<span class="s2p-aq-section-hint">' + (settings.curveLoading ? '模拟中...' : 'Y轴越靠上优先级越高') + '</span>' +
          '</div>' +
          svgHtml +
          '<div class="s2p-aq-chart-legend" style="margin-bottom:0">' +
            '<span class="s2p-aq-legend-item"><span class="s2p-aq-legend-line" style="background:#14b8a6"></span>生效曲线</span>' +
            '<span class="s2p-aq-legend-item"><span class="s2p-aq-dot" style="background:#10b981"></span>提权账号</span>' +
            '<span class="s2p-aq-legend-item"><span class="s2p-aq-dot" style="background:#ef4444"></span>降权账号</span>' +
            '<span class="s2p-aq-legend-item"><span class="s2p-aq-dot" style="background:#94a3b8"></span>固定/缺信号/不变</span>' +
          '</div>' +
        '</div>' +
        '<div class="s2p-aq-curve-panel">' +
          '<div class="s2p-aq-thresh-head">' +
            '<span class="s2p-aq-thresh-title">5 档优先级分布模拟</span>' +
            '<span class="s2p-aq-section-hint">灰=当前 · 青=模拟</span>' +
          '</div>' +
          distHtml +
          impactHtml +
        '</div>' +
      '</div>';
    }

    function updateCurvePreviewInPlace() {
      if (!settings.panelEl) return;
      var slot = settings.panelEl.querySelector('[data-s2p-sp-curve-preview="1"]');
      if (slot) {
        slot.innerHTML = renderCurvePreviewSectionHtml();
      }
    }

    function renderNormWeightBarHtml(sc) {
      var eff = computeEffectiveWeights(sc);
      var segs = [];
      var parts = [];
      for (var i = 0; i < DIMENSION_DEFS.length; i++) {
        var def = DIMENSION_DEFS[i];
        if (!eff.dims[def.key]) continue;
        var pctVal = eff.pct[def.key];
        var pctRound = Math.round(pctVal);
        if (pctVal > 0) {
          segs.push('<div class="s2p-aq-norm-seg" style="width:' + pctVal.toFixed(2) + '%;background:' + def.color + '" title="' + escapeHtml(def.label + ' ' + pctRound + '%') + '"></div>');
        }
        parts.push('<span class="s2p-aq-norm-item"><span class="s2p-aq-dot" style="background:' + def.color + '"></span>' + escapeHtml(def.label + ' ' + pctRound + '%') + '</span>');
      }
      var textSummary = parts.length > 0
        ? ('<span class="s2p-aq-norm-prefix">生效权重：</span>' + parts.join('<span class="s2p-aq-norm-sep">·</span>'))
        : '<span class="s2p-aq-val-unhealthy">请至少启用 1 个评分维度</span>';
      return '<div class="s2p-aq-norm-bar">' + (segs.length ? segs.join('') : '<div class="s2p-aq-norm-seg" style="width:100%;background:var(--s2p-border)"></div>') + '</div>' +
        '<div class="s2p-aq-norm-legend">' + textSummary + '</div>';
    }

    function renderDimensionCombinationSectionHtml(sc) {
      var eff = computeEffectiveWeights(sc);
      var matchedPreset = matchDimensionPreset(sc);
      var matchedLabel = matchedPreset ? ('当前场景: ' + matchedPreset.title) : '当前场景: 自定义组合';
      var allowFallback = !sc.latency || sc.latency.allow_duration_fallback !== false;
      var missingPolicy = (sc.scheduling && sc.scheduling.missing_active_data_policy) || 'hold_priority';

      // Layer 1: 4 scenario preset cards
      var presetCardsHtml = DIMENSION_PRESETS.map(function (p) {
        var active = matchedPreset && matchedPreset.key === p.key ? ' s2p-aq-active' : '';
        return '<button type="button" class="s2p-aq-preset-card s2p-aq-dim-preset-card' + active + '" data-s2p-sp-dim-preset="' + escapeHtml(p.key) + '">' +
          '<span class="s2p-aq-preset-card-title">' + escapeHtml(p.title) + ' <span class="s2p-aq-drawer-meta-tag">' + escapeHtml(p.badge) + '</span></span>' +
          '<span class="s2p-aq-preset-card-desc">' + escapeHtml(p.desc) + '</span>' +
        '</button>';
      }).join('');

      // Layer 2: 5 independent dimension switches (5th spans full row)
      var switchesHtml = DIMENSION_DEFS.map(function (def, idx) {
        var on = !!eff.dims[def.key];
        var locked = on && eff.enabledCount <= 1;
        var pctRound = Math.round(eff.pct[def.key]);
        var pctBadge = on
          ? '<span class="s2p-aq-dim-pct-badge" data-s2p-sp-dim-pct="' + def.key + '" style="color:' + def.color + '">' + pctRound + '%</span>'
          : '<span class="s2p-aq-dim-pct-badge s2p-aq-dim-pct-off" data-s2p-sp-dim-pct="' + def.key + '">已关闭</span>';
        var lockTitle = locked ? ' title="至少启用 1 个评分维度"' : '';
        var wideCls = idx === 4 ? ' s2p-aq-dim-switch-wide' : '';
        return '<div class="s2p-aq-dim-switch-card' + wideCls + (!on ? ' s2p-aq-dim-switch-off' : '') + (locked ? ' s2p-aq-dim-switch-locked' : '') + '"' + lockTitle + '>' +
          '<div class="s2p-aq-dim-switch-info">' +
            '<div class="s2p-aq-dim-switch-head">' +
              '<span class="s2p-aq-dot" style="background:' + (on ? def.color : 'var(--s2p-neutral-border)') + '"></span>' +
              '<label class="s2p-aq-dim-switch-name" for="s2p-sp-dim-' + def.key + '">' + escapeHtml(def.fullLabel) + '</label>' +
              pctBadge +
            '</div>' +
            '<span class="s2p-aq-dim-switch-desc">' + escapeHtml(def.desc) + '</span>' +
          '</div>' +
          '<label class="s2p-aq-switch"' + lockTitle + '>' +
            '<input id="s2p-sp-dim-' + def.key + '" type="checkbox" data-s2p-sp-dim-toggle="' + def.key + '"' + (on ? ' checked' : '') + (locked ? ' disabled' : '') + ' />' +
            '<span class="s2p-aq-switch-track"><span class="s2p-aq-switch-thumb"></span></span>' +
          '</label>' +
        '</div>';
      }).join('');

      var latencyOff = !eff.dims.latency;

      // Layer 3: collapsible <details> advanced weight tuning
      var advRowsHtml = DIMENSION_DEFS.map(function (def) {
        var on = !!eff.dims[def.key];
        var wVal = sc.weights && sc.weights[def.key] != null ? sc.weights[def.key] : DEFAULT_SCORING_CONFIG.weights[def.key];
        var pctRound = Math.round(eff.pct[def.key]);
        return '<div class="s2p-aq-dim-weight-field' + (!on ? ' s2p-aq-dim-weight-disabled' : '') + '">' +
          '<div class="s2p-aq-dim-weight-head">' +
            '<label for="s2p-sp-w-' + def.key + '">' + escapeHtml(def.label) + '</label>' +
            '<span class="s2p-aq-dim-weight-eff" data-s2p-sp-dim-adv-pct="' + def.key + '">' + (on ? ('生效 ' + pctRound + '%') : '已关闭') + '</span>' +
          '</div>' +
          '<input id="s2p-sp-w-' + def.key + '" type="number" min="0" max="1" step="0.05" class="s2p-aq-input" data-s2p-sp-field="scoring.weights.' + def.key + '" value="' + escapeHtml(wVal) + '"' + (!on ? ' disabled' : '') + ' />' +
        '</div>';
      }).join('');

      return '<div class="s2p-aq-dim-block" data-s2p-sp-dim-block="1">' +
        '<div class="s2p-aq-thresh-head">' +
          '<span class="s2p-aq-thresh-title">评分维度自由组合（仅作用于实时动态调度）</span>' +
          '<span class="s2p-aq-section-hint" data-s2p-sp-dim-matched="1">' + escapeHtml(matchedLabel) + '</span>' +
        '</div>' +

        '<div class="s2p-aq-dim-presets">' + presetCardsHtml + '</div>' +

        '<div class="s2p-aq-dim-switches">' + switchesHtml + '</div>' +

        '<div class="s2p-aq-norm-bar-wrap" data-s2p-sp-norm-bar="1">' + renderNormWeightBarHtml(sc) + '</div>' +

        '<div class="s2p-aq-dim-policies">' +
          '<div class="s2p-aq-dim-policy-row' + (latencyOff ? ' s2p-aq-dim-policy-disabled' : '') + '">' +
            '<div class="s2p-aq-sp-row-info">' +
              '<label class="s2p-aq-sp-row-label" for="s2p-sp-allow-dur">无探针时回退在线 Duration</label>' +
              '<p class="s2p-aq-sp-row-hint">' + (latencyOff ? '探针延迟维度已关闭，此回退选项暂不生效。' : '关闭后探针延迟维度仅使用定时测速 / 手动探针 LatencyMS，不以在线请求总耗时近似估算。') + '</p>' +
            '</div>' +
            '<div class="s2p-aq-sp-row-ctrl">' +
              '<label class="s2p-aq-switch"' + (latencyOff ? ' title="探针延迟维度已关闭"' : '') + '>' +
                '<input id="s2p-sp-allow-dur" type="checkbox" data-s2p-sp-field="scoring.latency.allow_duration_fallback"' + (allowFallback ? ' checked' : '') + (latencyOff ? ' disabled' : '') + ' />' +
                '<span class="s2p-aq-switch-track"><span class="s2p-aq-switch-thumb"></span></span>' +
              '</label>' +
            '</div>' +
          '</div>' +

          '<div class="s2p-aq-dim-policy-row">' +
            '<div class="s2p-aq-sp-row-info">' +
              '<span class="s2p-aq-sp-row-label">激活维度全无数据时</span>' +
              '<p class="s2p-aq-sp-row-hint">例如仅启用探针延迟但某账号暂无测速记录时的兜底处理策略（推荐保持原优先级）。</p>' +
            '</div>' +
            '<div class="s2p-aq-sp-row-ctrl">' +
              '<div class="s2p-aq-seg">' +
                '<button type="button" class="s2p-aq-seg-btn' + (missingPolicy === 'hold_priority' ? ' s2p-aq-active' : '') + '" data-s2p-sp-missing-policy="hold_priority">保持原优先级 (推荐)</button>' +
                '<button type="button" class="s2p-aq-seg-btn' + (missingPolicy === 'fallback_prior' ? ' s2p-aq-active' : '') + '" data-s2p-sp-missing-policy="fallback_prior">按先验分 72 映射</button>' +
              '</div>' +
            '</div>' +
          '</div>' +
        '</div>' +

        '<div class="s2p-aq-shield-banner">' +
          '<span class="s2p-aq-shield-ico">🛡</span>' +
          '<span><strong>安全硬护栏常驻：</strong>即使关闭「可靠性」，status=error/disabled、401/403 鉴权失效及实时限流/过载账号仍会被强制隔离，且每日充值评估保持独立全维风控不受此开关影响。</span>' +
        '</div>' +

        '<details class="s2p-aq-dim-advanced" data-s2p-sp-dim-advanced="1"' + (settings.dimWeightsOpen ? ' open' : '') + '>' +
          '<summary class="s2p-aq-dim-advanced-summary">高级权重微调（基准权重 0 ~ 1，步长 0.05，已关闭维度自动置灰并按启用项归一化）</summary>' +
          '<div class="s2p-aq-dim-weights-grid">' + advRowsHtml + '</div>' +
        '</details>' +
      '</div>';
    }

    function updateDimensionVisualsInPlace() {
      if (!settings.panelEl) return;
      var sc = settings.draft.scoring;
      if (!sc) return;
      var eff = computeEffectiveWeights(sc);
      var normSlot = settings.panelEl.querySelector('[data-s2p-sp-norm-bar="1"]');
      if (normSlot) {
        normSlot.innerHTML = renderNormWeightBarHtml(sc);
      }
      for (var i = 0; i < DIMENSION_DEFS.length; i++) {
        var def = DIMENSION_DEFS[i];
        var on = !!eff.dims[def.key];
        var pctRound = Math.round(eff.pct[def.key]);
        var badge = settings.panelEl.querySelector('[data-s2p-sp-dim-pct="' + def.key + '"]');
        if (badge) {
          badge.textContent = on ? (pctRound + '%') : '已关闭';
        }
        var advBadge = settings.panelEl.querySelector('[data-s2p-sp-dim-adv-pct="' + def.key + '"]');
        if (advBadge) {
          advBadge.textContent = on ? ('生效 ' + pctRound + '%') : '已关闭';
        }
      }
    }

    function renderSettingsAdminKeyBlockHtml() {
      var ak = settings.adminKey || {};
      var akStatusBadge = ak.ui_configured
        ? '<span class="s2p-aq-badge s2p-aq-badge-healthy"><span class="s2p-aq-dot"></span><span>已配置（页面保存：' + escapeHtml(ak.masked_key || '****') + '）</span></span>'
        : (ak.env_configured
            ? '<span class="s2p-aq-badge s2p-aq-badge-healthy"><span class="s2p-aq-dot"></span><span>已配置（环境变量：' + escapeHtml(ak.masked_key || '****') + '）</span></span>'
            : '<span class="s2p-aq-badge s2p-aq-badge-insufficient"><span class="s2p-aq-dot-hollow"></span><span>未配置</span></span>');

      var akBusy = settings.adminKeySaving || settings.adminKeyClearing;
      var akSaveDisabled = akBusy || !String(settings.adminKeyInput || '').trim();
      var akMsgHtml = settings.adminKeyMsg
        ? '<div class="s2p-aq-admin-key-msg s2p-aq-admin-key-msg-' + escapeHtml(settings.adminKeyMsgType || 'muted') + '">' + escapeHtml(settings.adminKeyMsg) + '</div>'
        : '';

      return '<div class="s2p-aq-admin-key-block">' +
        '<div class="s2p-aq-thresh-head">' +
          '<label class="s2p-aq-thresh-title" for="s2p-sp-admin-key">Sub2API Admin API Key（后台自动回填凭据）</label>' +
          akStatusBadge +
        '</div>' +
        '<div class="s2p-aq-admin-key-row">' +
          '<input id="s2p-sp-admin-key" type="' + (settings.adminKeyVisible ? 'text' : 'password') + '" class="s2p-aq-input s2p-aq-admin-key-input" data-s2p-sp-admin-key-input="1" autocomplete="new-password" spellcheck="false" placeholder="' + (ak.configured ? '输入新的 Admin API Key 以替换当前凭据...' : '粘贴 Sub2API 管理员 API Key（如 admin-...）') + '" value="' + escapeHtml(settings.adminKeyInput || '') + '"' + (akBusy ? ' disabled' : '') + ' />' +
          '<button type="button" class="s2p-aq-btn" data-s2p-sp-admin-key-toggle="1"' + (akBusy ? ' disabled' : '') + '>' + (settings.adminKeyVisible ? '隐藏' : '显示') + '</button>' +
          '<button type="button" class="s2p-aq-btn s2p-aq-btn-primary" data-s2p-sp-admin-key-save="1"' + (akSaveDisabled ? ' disabled' : '') + '>' + (settings.adminKeySaving ? '校验保存中...' : '校验并保存 Key') + '</button>' +
          (ak.ui_configured
            ? '<button type="button" class="s2p-aq-btn s2p-aq-btn-danger-outline" data-s2p-sp-admin-key-clear="1"' + (akBusy ? ' disabled' : '') + '>' + (settings.adminKeyClearing ? '清除中...' : '清除已保存 Key') + '</button>'
            : '') +
        '</div>' +
        akMsgHtml +
        '<p class="s2p-aq-sp-row-hint">可在当前「系统设置」页生成 Sub2API 管理员 API Key 后粘贴至此；保存前会自动向 Sub2API 校验权限，仅以 0600 权限保存在插件目录，不写入 Sub2API 数据库且永不回显明文。页面保存的 Key 优先于环境变量 SUB2API_ADMIN_API_KEY。</p>' +
      '</div>';
    }

    function renderSettingsSchedulingGateHtml(sc, isV2, mode) {
      return '<div class="s2p-aq-sp-row">' +
        '<div class="s2p-aq-sp-row-info">' +
          '<label class="s2p-aq-sp-row-label" for="s2p-sp-sc-enabled">启用智能动态评分</label>' +
          '<p class="s2p-aq-sp-row-hint">开启后在账号管理表格、悬浮卡与诊断抽屉展示动态分、建议优先级及每日充值评估。</p>' +
        '</div>' +
        '<div class="s2p-aq-sp-row-ctrl">' +
          '<label class="s2p-aq-switch">' +
            '<input id="s2p-sp-sc-enabled" type="checkbox" data-s2p-sp-field="scoring.enabled"' + (sc.enabled ? ' checked' : '') + ' />' +
            '<span class="s2p-aq-switch-track"><span class="s2p-aq-switch-thumb"></span></span>' +
          '</label>' +
        '</div>' +
      '</div>' +

      '<div class="s2p-aq-sp-row">' +
        '<div class="s2p-aq-sp-row-info">' +
          '<span class="s2p-aq-sp-row-label">调度算法引擎版本</span>' +
          '<p class="s2p-aq-sp-row-hint">推荐 v2 分组离散调度（6 档槽位 + 非对称驻留防抖 + 有界金丝雀）；如遇异常可一键切回 v1 兼容曲线零重启回滚。</p>' +
        '</div>' +
        '<div class="s2p-aq-sp-row-ctrl">' +
          '<div class="s2p-aq-seg">' +
            '<button type="button" class="s2p-aq-seg-btn' + (isV2 ? ' s2p-aq-active' : '') + '" data-s2p-sp-alg-ver="v2">v2 分组离散（推荐）</button>' +
            '<button type="button" class="s2p-aq-seg-btn' + (!isV2 ? ' s2p-aq-active' : '') + '" data-s2p-sp-alg-ver="v1">v1 兼容曲线（回滚）</button>' +
          '</div>' +
        '</div>' +
      '</div>' +

      '<div class="s2p-aq-sp-row">' +
        '<div class="s2p-aq-sp-row-info">' +
          '<span class="s2p-aq-sp-row-label">优先级调度模式</span>' +
          '<p class="s2p-aq-sp-row-hint">默认仅预演建议（dry_run）；切至 auto 且在下方或环境变量配置 Admin API Key 后开启后台定时回填。</p>' +
        '</div>' +
        '<div class="s2p-aq-sp-row-ctrl">' +
          '<div class="s2p-aq-seg">' +
            '<button type="button" class="s2p-aq-seg-btn' + (mode === 'dry_run' ? ' s2p-aq-active' : '') + '" data-s2p-sp-sched-mode="dry_run">仅预演建议 (dry_run)</button>' +
            '<button type="button" class="s2p-aq-seg-btn' + (mode === 'auto' ? ' s2p-aq-active' : '') + '" data-s2p-sp-sched-mode="auto">后台自动同步 (auto)</button>' +
          '</div>' +
        '</div>' +
      '</div>' +

      renderSettingsAdminKeyBlockHtml();
    }

    function renderSettingsErrorPolicyBlockHtml(sc) {
      var relCfg = sc.reliability || DEFAULT_SCORING_CONFIG.reliability;
      var relExempt = relCfg.exempt_non_upstream !== false;
      var spRelWeightsHtml = RELIABILITY_WEIGHT_FIELDS.map(function (rf) {
        var rVal = relCfg[rf.key] != null && isFinite(Number(relCfg[rf.key])) ? relCfg[rf.key] : DEFAULT_SCORING_CONFIG.reliability[rf.key];
        return '<div class="s2p-aq-field">' +
          '<label for="s2p-sp-rel-' + rf.key + '" title="' + escapeHtml(rf.hint) + '">' + escapeHtml(rf.label) + '</label>' +
          '<input id="s2p-sp-rel-' + rf.key + '" type="number" min="0" max="20" step="0.25" class="s2p-aq-input" data-s2p-sp-field="scoring.reliability.' + rf.key + '" value="' + escapeHtml(rVal) + '" />' +
        '</div>';
      }).join('');

      return '<div class="s2p-aq-thresh-block" data-s2p-sp-error-policy="1">' +
        '<div class="s2p-aq-thresh-head">' +
          '<span class="s2p-aq-thresh-title">错误扣分口径（可靠性评分与周期评估共用）</span>' +
          '<span class="s2p-aq-section-hint">权重 0 = 不扣分，范围 0 ~ 20</span>' +
        '</div>' +
        '<div class="s2p-aq-sp-row" style="padding:4px 0 8px;">' +
          '<div class="s2p-aq-sp-row-info">' +
            '<label class="s2p-aq-sp-row-label" for="s2p-sp-rel-exempt">自动豁免非上游错误</label>' +
            '<p class="s2p-aq-sp-row-hint">余额不足、404模型不支持、客户端参数错、内容审核拦截不计入错误率与扣分（仍保留已豁免计数可观测）。</p>' +
          '</div>' +
          '<div class="s2p-aq-sp-row-ctrl">' +
            '<label class="s2p-aq-switch">' +
              '<input id="s2p-sp-rel-exempt" type="checkbox" data-s2p-sp-field="scoring.reliability.exempt_non_upstream"' + (relExempt ? ' checked' : '') + ' />' +
              '<span class="s2p-aq-switch-track"><span class="s2p-aq-switch-thumb"></span></span>' +
            '</label>' +
          '</div>' +
        '</div>' +
        '<div class="s2p-aq-sp-form-grid-3">' + spRelWeightsHtml + '</div>' +
      '</div>';
    }

    function renderSettingsCacheRateBlockHtml(sc) {
      var crCfg = sc.cache_rate || DEFAULT_SCORING_CONFIG.cache_rate;
      var crEnabled = !!(sc.dimensions && sc.dimensions.cache_rate === true);
      var crHintText = crEnabled
        ? '已参与实时调度评分 · 数值越高越好（调整后 180ms 内更新曲线与号池预览）'
        : '当前未参与实时调度评分，仍用于表格与抽屉着色';
      var activeCachePresetKey = detectActiveCachePresetKey(crCfg);
      var cachePresetsHtml = CACHE_RATE_SCENE_PRESETS.map(function (cp) {
        var active = activeCachePresetKey === cp.key ? ' s2p-aq-active' : '';
        return '<button type="button" class="s2p-aq-preset-chip' + active + '" data-s2p-sp-cache-preset="' + escapeHtml(cp.key) + '" title="' + escapeHtml('good ' + cp.good_pct + '% / warn ' + cp.warn_pct + '% / 门槛 ' + cp.min_input_tokens + ' tok · ' + cp.min_requests + ' 次') + '">' +
          escapeHtml(cp.label) +
        '</button>';
      }).join('');

      return '<div class="s2p-aq-thresh-block">' +
        '<div class="s2p-aq-thresh-head">' +
          '<span class="s2p-aq-thresh-title">缓存命中率分级与评分阈值</span>' +
          '<span class="s2p-aq-section-hint">' + escapeHtml(crHintText) + '</span>' +
        '</div>' +
        '<div class="s2p-aq-cache-presets" data-s2p-sp-cache-presets="1">' +
          '<span class="s2p-aq-cache-presets-lbl">场景预设:</span>' +
          cachePresetsHtml +
        '</div>' +
        '<div class="s2p-aq-sp-form-grid-4">' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-cr-good">优秀阈值 good_pct (%)</label>' +
            '<input id="s2p-sp-cr-good" type="number" min="1" max="100" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.cache_rate.good_pct" value="' + escapeHtml(crCfg.good_pct) + '" />' +
          '</div>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-cr-warn">告警阈值 warn_pct (%)</label>' +
            '<input id="s2p-sp-cr-warn" type="number" min="0" max="99" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.cache_rate.warn_pct" value="' + escapeHtml(crCfg.warn_pct) + '" />' +
          '</div>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-cr-mintok">最小总输入 Token 门槛</label>' +
            '<input id="s2p-sp-cr-mintok" type="number" min="0" max="100000000" step="1024" class="s2p-aq-input" data-s2p-sp-field="scoring.cache_rate.min_input_tokens" value="' + escapeHtml(crCfg.min_input_tokens) + '" />' +
          '</div>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-cr-minreq">最小有效请求数</label>' +
            '<input id="s2p-sp-cr-minreq" type="number" min="1" max="1000" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.cache_rate.min_requests" value="' + escapeHtml(crCfg.min_requests) + '" />' +
          '</div>' +
        '</div>' +
        '<div data-s2p-sp-zone="cache">' + renderZoneVisualHtml('cache', crCfg.good_pct, crCfg.warn_pct) + '</div>' +
      '</div>';
    }

    function renderSettingsTPSBlockHtml(sc) {
      var tpsCfg = sc.tps || DEFAULT_SCORING_CONFIG.tps;
      var tpsEnabled = tpsCfg.enabled !== false;

      return '<div class="s2p-aq-thresh-block" data-s2p-sp-tps-block="1">' +
        '<div class="s2p-aq-thresh-head">' +
          '<span class="s2p-aq-thresh-title">输出速度 (TPS · Tokens/s) 检测与低速扣分</span>' +
          '<span class="s2p-aq-section-hint">只扣不加：正常 ≥' + escapeHtml(tpsCfg.good_tps) + ' TPS，低于 ' + escapeHtml(tpsCfg.warn_tps) + ' TPS 触发连续扣分</span>' +
        '</div>' +
        '<div class="s2p-aq-sp-row" style="padding:4px 0 8px;">' +
          '<div class="s2p-aq-sp-row-info">' +
            '<label class="s2p-aq-sp-row-label" for="s2p-sp-tps-enabled">启用低 TPS 自动扣分</label>' +
            '<p class="s2p-aq-sp-row-hint">基于流式解码速度 output_tokens / (duration_ms - first_token_ms) 统计，对推理模型或缓冲伪流式自动回退端到端 E2E 口径（过滤 &lt;32 output tokens 短回复与图视频请求）；高于扣分线不加不减，低于扣分线自动扣分降权。</p>' +
          '</div>' +
          '<div class="s2p-aq-sp-row-ctrl">' +
            '<label class="s2p-aq-switch">' +
              '<input id="s2p-sp-tps-enabled" type="checkbox" data-s2p-sp-field="scoring.tps.enabled"' + (tpsEnabled ? ' checked' : '') + ' />' +
              '<span class="s2p-aq-switch-track"><span class="s2p-aq-switch-thumb"></span></span>' +
            '</label>' +
          '</div>' +
        '</div>' +
        '<div class="s2p-aq-sp-form-grid-4"' + (!tpsEnabled ? ' style="opacity:0.6"' : '') + '>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-tps-good">正常基线 good_tps</label>' +
            '<input id="s2p-sp-tps-good" type="number" min="1" max="500" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.tps.good_tps" value="' + escapeHtml(tpsCfg.good_tps) + '" />' +
          '</div>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-tps-warn">扣分触发线 warn_tps</label>' +
            '<input id="s2p-sp-tps-warn" type="number" min="1" max="500" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.tps.warn_tps" value="' + escapeHtml(tpsCfg.warn_tps) + '" />' +
          '</div>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-tps-maxpen">最大扣分上限 (0~50)</label>' +
            '<input id="s2p-sp-tps-maxpen" type="number" min="0" max="50" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.tps.max_penalty" value="' + escapeHtml(tpsCfg.max_penalty) + '" />' +
          '</div>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-tps-minsamples">最少生效样本数</label>' +
            '<input id="s2p-sp-tps-minsamples" type="number" min="1" max="100" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.tps.min_samples" value="' + escapeHtml(tpsCfg.min_samples) + '" />' +
          '</div>' +
        '</div>' +
        '<div data-s2p-sp-zone="tps">' + renderZoneVisualHtml('tps', tpsCfg.good_tps, tpsCfg.warn_tps) + '</div>' +
        '<div data-s2p-sp-tps-preview="1">' + renderTPSPenaltyPreviewHtml(tpsCfg) + '</div>' +
      '</div>';
    }

    function renderSettingsTTFTPenaltyBlockHtml(sc) {
      var tpCfg = sc.ttft_penalty || DEFAULT_SCORING_CONFIG.ttft_penalty;
      var tpEnabled = tpCfg.enabled !== false;

      return '<div class="s2p-aq-thresh-block" data-s2p-sp-ttft-pen-block="1">' +
        '<div class="s2p-aq-thresh-head">' +
          '<span class="s2p-aq-thresh-title">首字延迟 (TTFT Avg) 绝对红线强制扣分</span>' +
          '<span class="s2p-aq-section-hint">只扣不加：TTFT 均值 &gt; ' + escapeHtml(formatLatency(tpCfg.warn_ms || 10000)) + ' 即强制从总分直接扣分并禁占 T1 主力</span>' +
        '</div>' +
        '<div class="s2p-aq-sp-row" style="padding:4px 0 8px;">' +
          '<div class="s2p-aq-sp-row-info">' +
            '<label class="s2p-aq-sp-row-label" for="s2p-sp-tp-enabled">启用高 TTFT 强制扣分 (scoring.ttft_penalty.enabled)</label>' +
            '<p class="s2p-aq-sp-row-hint">首字均值超红线后直接从综合总分连续扣减（不被同模型比烂或 0 错误/高缓存洗白）；扣分 ≥15 分时自动降入 T4 降级档，≥15s 触发硬熔断。</p>' +
          '</div>' +
          '<div class="s2p-aq-sp-row-ctrl">' +
            '<label class="s2p-aq-switch">' +
              '<input id="s2p-sp-tp-enabled" type="checkbox" data-s2p-sp-field="scoring.ttft_penalty.enabled"' + (tpEnabled ? ' checked' : '') + ' />' +
              '<span class="s2p-aq-switch-track"><span class="s2p-aq-switch-thumb"></span></span>' +
            '</label>' +
          '</div>' +
        '</div>' +
        '<div class="s2p-aq-sp-form-grid-3"' + (!tpEnabled ? ' style="opacity:0.6"' : '') + '>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-tp-warn">扣分触发红线 warn_ms (ms)</label>' +
            '<input id="s2p-sp-tp-warn" type="number" min="2000" max="60000" step="500" class="s2p-aq-input" data-s2p-sp-field="scoring.ttft_penalty.warn_ms" value="' + escapeHtml(tpCfg.warn_ms || 10000) + '"' + (!tpEnabled ? ' disabled' : '') + ' />' +
          '</div>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-tp-maxpen">最大扣分上限 (0~60)</label>' +
            '<input id="s2p-sp-tp-maxpen" type="number" min="0" max="60" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.ttft_penalty.max_penalty" value="' + escapeHtml(tpCfg.max_penalty != null ? tpCfg.max_penalty : 35) + '"' + (!tpEnabled ? ' disabled' : '') + ' />' +
          '</div>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-tp-minsamples">最少生效样本数</label>' +
            '<input id="s2p-sp-tp-minsamples" type="number" min="1" max="100" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.ttft_penalty.min_samples" value="' + escapeHtml(tpCfg.min_samples || 3) + '"' + (!tpEnabled ? ' disabled' : '') + ' />' +
          '</div>' +
        '</div>' +
      '</div>';
    }

    function renderSettingsPresetsBlockHtml(sc) {
      var presetKeys = ['balanced', 'aggressive', 'conservative'];
      var presetCardsHtml = presetKeys.map(function (pk) {
        var p = SCORING_PRESETS[pk];
        var active = sc.preset === pk ? ' s2p-aq-active' : '';
        return '<button type="button" class="s2p-aq-preset-card' + active + '" data-s2p-sp-preset="' + pk + '">' +
          '<span class="s2p-aq-preset-card-title">' + escapeHtml(p.title) + ' <span class="s2p-aq-drawer-meta-tag">' + escapeHtml(p.badge) + '</span></span>' +
          '<span class="s2p-aq-preset-card-desc">' + escapeHtml(p.desc) + '</span>' +
        '</button>';
      }).join('');

      return '<div class="s2p-aq-form-group">' +
        '<div class="s2p-aq-thresh-head">' +
          '<span class="s2p-aq-thresh-title">一键曲线预设</span>' +
          '<span class="s2p-aq-section-hint">当前预设: ' + escapeHtml(sc.preset || 'custom') + '</span>' +
        '</div>' +
        '<div class="s2p-aq-preset-cards" data-s2p-sp-preset-cards="1">' + presetCardsHtml + '</div>' +
      '</div>';
    }

    function renderSettingsV2TiersBlockHtml(v2Cfg) {
      var v2Tiers = (v2Cfg && v2Cfg.tiers) ? v2Cfg.tiers : DEFAULT_SCORING_CONFIG.v2.tiers;

      return '<div class="s2p-aq-thresh-block" data-s2p-sp-v2-block="1">' +
        '<div class="s2p-aq-thresh-head">' +
          '<span class="s2p-aq-thresh-title">Engine v2 离散 6 档优先级槽位与组内聚簇（1 ~ 1000）</span>' +
          '<span class="s2p-aq-section-hint">按 account_groups 分组平顶聚簇，仅在跨档时写入 Sub2API</span>' +
        '</div>' +
        '<div class="s2p-aq-v2-tier-grid">' +
          '<div class="s2p-aq-field"><label for="s2p-sp-v2-t1">T1 主力槽</label><input id="s2p-sp-v2-t1" type="number" min="1" max="1000" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.tiers.primary" value="' + escapeHtml(v2Tiers.primary) + '" /></div>' +
          '<div class="s2p-aq-field"><label for="s2p-sp-v2-t2">T2 备选槽</label><input id="s2p-sp-v2-t2" type="number" min="1" max="1000" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.tiers.secondary" value="' + escapeHtml(v2Tiers.secondary) + '" /></div>' +
          '<div class="s2p-aq-field"><label for="s2p-sp-v2-t3">T3 候补槽</label><input id="s2p-sp-v2-t3" type="number" min="1" max="1000" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.tiers.standby" value="' + escapeHtml(v2Tiers.standby) + '" /></div>' +
          '<div class="s2p-aq-field"><label for="s2p-sp-v2-t4">T4 降级槽</label><input id="s2p-sp-v2-t4" type="number" min="1" max="1000" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.tiers.degraded" value="' + escapeHtml(v2Tiers.degraded) + '" /></div>' +
          '<div class="s2p-aq-field"><label for="s2p-sp-v2-t5">T5 隔离槽</label><input id="s2p-sp-v2-t5" type="number" min="1" max="1000" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.tiers.quarantine" value="' + escapeHtml(v2Tiers.quarantine) + '" /></div>' +
          '<div class="s2p-aq-field"><label for="s2p-sp-v2-t6">T6 熔断槽</label><input id="s2p-sp-v2-t6" type="number" min="1" max="1000" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.tiers.dead" value="' + escapeHtml(v2Tiers.dead) + '" /></div>' +
        '</div>' +
        '<div class="s2p-aq-sp-form-grid-3" style="margin-top:10px">' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-v2-gap">组内平顶聚簇分差 (head_gap_points)</label>' +
            '<input id="s2p-sp-v2-gap" type="number" min="0" max="30" step="0.5" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.head_gap_points" value="' + escapeHtml(v2Cfg.head_gap_points) + '" />' +
          '</div>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-v2-hmin">主力底线分 (head_min_score)</label>' +
            '<input id="s2p-sp-v2-hmin" type="number" min="50" max="95" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.head_min_score" value="' + escapeHtml(v2Cfg.head_min_score) + '" />' +
          '</div>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-v2-minprov">主力最少有效样本 (min_proven_samples)</label>' +
            '<input id="s2p-sp-v2-minprov" type="number" min="1" max="100" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.min_proven_samples" value="' + escapeHtml(v2Cfg.min_proven_samples) + '" />' +
          '</div>' +
        '</div>' +
      '</div>';
    }

    function renderSettingsV2CanaryAndExploreHtml(v2Cfg) {
      var canaryEnabled = v2Cfg.canary_enabled !== false;
      var exploreDisabled = v2Cfg.cold_start_explore_enabled === false;

      return '<div class="s2p-aq-sp-row" style="padding:10px 0 8px;margin-top:8px;border-top:1px solid var(--s2p-aq-border, rgba(148,163,184,0.18));">' +
        '<div class="s2p-aq-sp-row-info">' +
          '<label class="s2p-aq-sp-row-label" for="s2p-sp-v2-canary">启用有界金丝雀探活 (canary_enabled)</label>' +
          '<p class="s2p-aq-sp-row-hint">隔离号冷却期满后仅允许以低于组内最优健康号的优先级短暂试探（熔断号严禁探活）；试探失败自动指数退避，绝不会出现死号反超健康主力。</p>' +
        '</div>' +
        '<div class="s2p-aq-sp-row-ctrl">' +
          '<label class="s2p-aq-switch">' +
            '<input id="s2p-sp-v2-canary" type="checkbox" data-s2p-sp-field="scoring.v2.canary_enabled"' + (canaryEnabled ? ' checked' : '') + ' />' +
            '<span class="s2p-aq-switch-track"><span class="s2p-aq-switch-thumb"></span></span>' +
          '</label>' +
        '</div>' +
      '</div>' +
      '<div class="s2p-aq-sp-form-grid-3"' + (!canaryEnabled ? ' style="opacity:0.55;"' : '') + '>' +
        '<div class="s2p-aq-field">' +
          '<label for="s2p-sp-v2-ccooldown">隔离冷却等待期 (分钟)</label>' +
          '<input id="s2p-sp-v2-ccooldown" type="number" min="5" max="1440" step="5" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.quarantine_wait_minutes" value="' + escapeHtml(v2Cfg.quarantine_wait_minutes) + '"' + (!canaryEnabled ? ' disabled' : '') + ' />' +
        '</div>' +
        '<div class="s2p-aq-field">' +
          '<label for="s2p-sp-v2-cwin">探活窗口超时 (分钟)</label>' +
          '<input id="s2p-sp-v2-cwin" type="number" min="5" max="120" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.canary_duration_minutes" value="' + escapeHtml(v2Cfg.canary_duration_minutes) + '"' + (!canaryEnabled ? ' disabled' : '') + ' />' +
        '</div>' +
        '<div class="s2p-aq-field">' +
          '<label for="s2p-sp-v2-cmax">每组同时探活上限 (1~5)</label>' +
          '<input id="s2p-sp-v2-cmax" type="number" min="1" max="5" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.max_canaries_per_group" value="' + escapeHtml(v2Cfg.max_canaries_per_group) + '"' + (!canaryEnabled ? ' disabled' : '') + ' />' +
        '</div>' +
      '</div>' +
      '<div class="s2p-aq-sp-row" style="padding:10px 0 8px;margin-top:8px;border-top:1px solid var(--s2p-aq-border, rgba(148,163,184,0.18));">' +
        '<div class="s2p-aq-sp-row-info">' +
          '<label class="s2p-aq-sp-row-label" for="s2p-sp-v2-explore">未开测速账号冷启动自适应调度 (cold_start_explore_enabled)</label>' +
          '<p class="s2p-aq-sp-row-hint">针对未开通 Sub2API 定时测速且无流量的健康账号：全组冷启动时自动归齐起跑线均摊首批流量；已有主力时每组单槽轮流短暂探索，采满少量请求即刻定级，零额外 Token 成本。</p>' +
        '</div>' +
        '<div class="s2p-aq-sp-row-ctrl">' +
          '<label class="s2p-aq-switch">' +
            '<input id="s2p-sp-v2-explore" type="checkbox" data-s2p-sp-field="scoring.v2.cold_start_explore_enabled"' + (!exploreDisabled ? ' checked' : '') + ' />' +
            '<span class="s2p-aq-switch-track"><span class="s2p-aq-switch-thumb"></span></span>' +
          '</label>' +
        '</div>' +
      '</div>' +
      '<div class="s2p-aq-sp-form-grid-3"' + (exploreDisabled ? ' style="opacity:0.55;"' : '') + '>' +
        '<div class="s2p-aq-field">' +
          '<label for="s2p-sp-v2-exp-dur">单槽探索超时 (2~60 分钟)</label>' +
          '<input id="s2p-sp-v2-exp-dur" type="number" min="2" max="60" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.explore_duration_minutes" value="' + escapeHtml(v2Cfg.explore_duration_minutes || 10) + '"' + (exploreDisabled ? ' disabled' : '') + ' />' +
        '</div>' +
        '<div class="s2p-aq-field">' +
          '<label for="s2p-sp-v2-exp-cd">探索冷却间隔 (10~1440 分钟)</label>' +
          '<input id="s2p-sp-v2-exp-cd" type="number" min="10" max="1440" step="10" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.explore_cooldown_minutes" value="' + escapeHtml(v2Cfg.explore_cooldown_minutes || 120) + '"' + (exploreDisabled ? ' disabled' : '') + ' />' +
        '</div>' +
        '<div class="s2p-aq-field">' +
          '<label for="s2p-sp-v2-exp-n">探索定级样本数 (1~20)</label>' +
          '<input id="s2p-sp-v2-exp-n" type="number" min="1" max="20" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.explore_min_samples" value="' + escapeHtml(v2Cfg.explore_min_samples || 2) + '"' + (exploreDisabled ? ' disabled' : '') + ' />' +
        '</div>' +
      '</div>';
    }

    function renderSettingsV2TTFTCircuitBreakHtml(v2Cfg) {
      var cbDisabled = v2Cfg.ttft_circuit_break_enabled === false;

      return '<div class="s2p-aq-sp-row" style="padding:10px 0 8px;margin-top:8px;border-top:1px solid var(--s2p-aq-border, rgba(148,163,184,0.18));">' +
        '<div class="s2p-aq-sp-row-info">' +
          '<label class="s2p-aq-sp-row-label" for="s2p-sp-v2-ttft-cb">启用高 TTFT 均值防误杀硬熔断 (ttft_circuit_break_enabled)</label>' +
          '<p class="s2p-aq-sp-row-hint">仅当 15m 窗持续满足【样本数达标 + 均值超阈值 + 多笔真实超慢请求 + 跨度达标 + 中位数/占比过慢 + 近5m仍慢】且连续确认 N 周期后，才由 T4 升级为 T5 隔离并可选停用调度；偶发抖动仅扣分降权不误杀，且受同组最大熔断比例上限保护。</p>' +
        '</div>' +
        '<div class="s2p-aq-sp-row-ctrl">' +
          '<label class="s2p-aq-switch">' +
            '<input id="s2p-sp-v2-ttft-cb" type="checkbox" data-s2p-sp-field="scoring.v2.ttft_circuit_break_enabled"' + (!cbDisabled ? ' checked' : '') + ' />' +
            '<span class="s2p-aq-switch-track"><span class="s2p-aq-switch-thumb"></span></span>' +
          '</label>' +
        '</div>' +
      '</div>' +
      '<div class="s2p-aq-sp-row" style="padding:6px 0 8px;' + (cbDisabled ? 'opacity:0.55;' : '') + '">' +
        '<div class="s2p-aq-sp-row-info">' +
          '<label class="s2p-aq-sp-row-label" for="s2p-sp-v2-ttft-cb-dis">熔断时同步停用调度 (schedulable=false)</label>' +
          '<p class="s2p-aq-sp-row-hint">仅插件主动停用的账号会在隔离期满后自动渐进恢复，绝不误开人工手动停用账号；触及同组上限时仅打至 T5(P600) 垫底。</p>' +
        '</div>' +
        '<div class="s2p-aq-sp-row-ctrl">' +
          '<label class="s2p-aq-switch">' +
            '<input id="s2p-sp-v2-ttft-cb-dis" type="checkbox" data-s2p-sp-field="scoring.v2.ttft_circuit_break_disable_schedulable"' + (v2Cfg.ttft_circuit_break_disable_schedulable !== false ? ' checked' : '') + (cbDisabled ? ' disabled' : '') + ' />' +
            '<span class="s2p-aq-switch-track"><span class="s2p-aq-switch-thumb"></span></span>' +
          '</label>' +
        '</div>' +
      '</div>' +
      '<div class="s2p-aq-sp-form-grid-3"' + (cbDisabled ? ' style="opacity:0.55;"' : '') + '>' +
        '<div class="s2p-aq-field">' +
          '<label for="s2p-sp-v2-ttft-cb-ms">TTFT 均值熔断阈值 (ms)</label>' +
          '<input id="s2p-sp-v2-ttft-cb-ms" type="number" min="3000" max="120000" step="1000" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.ttft_circuit_break_avg_ms" value="' + escapeHtml(v2Cfg.ttft_circuit_break_avg_ms || 15000) + '"' + (cbDisabled ? ' disabled' : '') + ' />' +
        '</div>' +
        '<div class="s2p-aq-field">' +
          '<label for="s2p-sp-v2-ttft-cb-n">15m 最小样本数 (2~100)</label>' +
          '<input id="s2p-sp-v2-ttft-cb-n" type="number" min="2" max="100" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.ttft_circuit_break_min_samples" value="' + escapeHtml(v2Cfg.ttft_circuit_break_min_samples || 5) + '"' + (cbDisabled ? ' disabled' : '') + ' />' +
        '</div>' +
        '<div class="s2p-aq-field">' +
          '<label for="s2p-sp-v2-ttft-cb-slow">最少真实慢请求数 (防单点)</label>' +
          '<input id="s2p-sp-v2-ttft-cb-slow" type="number" min="1" max="50" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.ttft_circuit_break_min_slow_count" value="' + escapeHtml(v2Cfg.ttft_circuit_break_min_slow_count || 3) + '"' + (cbDisabled ? ' disabled' : '') + ' />' +
        '</div>' +
        '<div class="s2p-aq-field">' +
          '<label for="s2p-sp-v2-ttft-cb-span">慢请求最小跨度 (秒，防瞬时)</label>' +
          '<input id="s2p-sp-v2-ttft-cb-span" type="number" min="30" max="900" step="30" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.ttft_circuit_break_min_span_seconds" value="' + escapeHtml(v2Cfg.ttft_circuit_break_min_span_seconds || 180) + '"' + (cbDisabled ? ' disabled' : '') + ' />' +
        '</div>' +
        '<div class="s2p-aq-field">' +
          '<label for="s2p-sp-v2-ttft-cb-ticks">连续确认周期数 (ticks)</label>' +
          '<input id="s2p-sp-v2-ttft-cb-ticks" type="number" min="1" max="20" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.ttft_circuit_break_confirm_ticks" value="' + escapeHtml(v2Cfg.ttft_circuit_break_confirm_ticks || 3) + '"' + (cbDisabled ? ' disabled' : '') + ' />' +
        '</div>' +
        '<div class="s2p-aq-field">' +
          '<label for="s2p-sp-v2-ttft-cb-cap">同组最大禁用比例 (10~80%)</label>' +
          '<input id="s2p-sp-v2-ttft-cb-cap" type="number" min="10" max="80" step="5" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.ttft_circuit_break_max_group_disable_pct" value="' + escapeHtml(v2Cfg.ttft_circuit_break_max_group_disable_pct || 50) + '"' + (cbDisabled ? ' disabled' : '') + ' />' +
        '</div>' +
        '<div class="s2p-aq-field">' +
          '<label for="s2p-sp-v2-ttft-cb-min">熔断隔离时长 (分钟)</label>' +
          '<input id="s2p-sp-v2-ttft-cb-min" type="number" min="5" max="1440" step="5" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.ttft_circuit_break_minutes" value="' + escapeHtml(v2Cfg.ttft_circuit_break_minutes || 60) + '"' + (cbDisabled ? ' disabled' : '') + ' />' +
        '</div>' +
        '<div class="s2p-aq-field s2p-aq-field-full" style="grid-column:1 / -1">' +
          '<label for="s2p-sp-pinned">固定保护账号 ID（逗号分隔，跳过所有自动与手动调权）</label>' +
          '<input id="s2p-sp-pinned" type="text" placeholder="例如: 101, 105, 208" class="s2p-aq-input" data-s2p-sp-field="scoring.scheduling.pinned_account_ids" value="' + escapeHtml(settings.pinnedInputText) + '" />' +
        '</div>' +
      '</div>';
    }

    function renderSettingsV2ControlBlockHtml(v2Cfg) {
      return '<div class="s2p-aq-thresh-block" data-s2p-sp-v2-ctrl="1">' +
        '<div class="s2p-aq-thresh-head">' +
          '<span class="s2p-aq-thresh-title">非对称驻留防抖、有界金丝雀与固定账号护栏</span>' +
          '<span class="s2p-aq-section-hint">降快升稳防震荡 · 金丝雀严格排在组内健康主力之后</span>' +
        '</div>' +
        '<div class="s2p-aq-sp-form-grid-4">' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-v2-margin">跨档滞回余量 (分)</label>' +
            '<input id="s2p-sp-v2-margin" type="number" min="0" max="20" step="0.5" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.tier_hysteresis_margin" value="' + escapeHtml(v2Cfg.tier_hysteresis_margin) + '" />' +
          '</div>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-v2-demote">降级确认周期 (ticks)</label>' +
            '<input id="s2p-sp-v2-demote" type="number" min="1" max="10" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.demote_confirm_ticks" value="' + escapeHtml(v2Cfg.demote_confirm_ticks) + '" />' +
          '</div>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-v2-promote">升级确认周期 (ticks)</label>' +
            '<input id="s2p-sp-v2-promote" type="number" min="1" max="20" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.promote_confirm_ticks" value="' + escapeHtml(v2Cfg.promote_confirm_ticks) + '" />' +
          '</div>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-v2-hold">最小稳定保持 (秒)</label>' +
            '<input id="s2p-sp-v2-hold" type="number" min="0" max="3600" step="30" class="s2p-aq-input" data-s2p-sp-field="scoring.v2.min_hold_seconds" value="' + escapeHtml(v2Cfg.min_hold_seconds) + '" />' +
          '</div>' +
        '</div>' +
        renderSettingsV2CanaryAndExploreHtml(v2Cfg) +
        renderSettingsV2TTFTCircuitBreakHtml(v2Cfg) +
      '</div>';
    }

    function renderSettingsV1CurveBlockHtml(sc) {
      return '<div class="s2p-aq-thresh-block" data-s2p-sp-v1-curve="1">' +
        '<div class="s2p-aq-thresh-head">' +
          '<span class="s2p-aq-thresh-title">非线性映射曲线参数（v1 兼容模式）</span>' +
          '<span class="s2p-aq-section-hint">调整后 180ms 内实时更新上方曲线与号池分布模拟</span>' +
        '</div>' +
        '<div class="s2p-aq-sp-form-grid-3">' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-pmin">最高优先级 (priority_min)</label>' +
            '<input id="s2p-sp-pmin" type="number" min="1" max="999" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.curve.priority_min" value="' + escapeHtml(sc.curve.priority_min) + '" />' +
          '</div>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-pmax">最低优先级 (priority_max)</label>' +
            '<input id="s2p-sp-pmax" type="number" min="2" max="1000" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.curve.priority_max" value="' + escapeHtml(sc.curve.priority_max) + '" />' +
          '</div>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-shead">头部切分分 (head_score_threshold)</label>' +
            '<input id="s2p-sp-shead" type="number" min="1" max="99" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.curve.head_score_threshold" value="' + escapeHtml(sc.curve.head_score_threshold) + '" />' +
          '</div>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-pceil">头部优先级上界 (head_priority_ceil)</label>' +
            '<input id="s2p-sp-pceil" type="number" min="2" max="999" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.curve.head_priority_ceil" value="' + escapeHtml(sc.curve.head_priority_ceil) + '" />' +
          '</div>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-gamma">尾部陡峭指数 γ (1.0~5.0)</label>' +
            '<input id="s2p-sp-gamma" type="number" min="1.0" max="5.0" step="0.1" class="s2p-aq-input" data-s2p-sp-field="scoring.curve.tail_steepness" value="' + escapeHtml(sc.curve.tail_steepness) + '" />' +
          '</div>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-hmode">头部映射模式 (head_bucket_mode)</label>' +
            '<select id="s2p-sp-hmode" class="s2p-aq-select" data-s2p-sp-field="scoring.curve.head_bucket_mode">' +
              '<option value="tiered"' + (sc.curve.head_bucket_mode === 'tiered' ? ' selected' : '') + '>3 档平顶分摊 (tiered)</option>' +
              '<option value="continuous"' + (sc.curve.head_bucket_mode === 'continuous' ? ' selected' : '') + '>连续整数映射 (continuous)</option>' +
            '</select>' +
          '</div>' +
        '</div>' +
      '</div>';
    }

    function renderSettingsV1ControlBlockHtml(sc) {
      return '<div class="s2p-aq-thresh-block" data-s2p-sp-v1-ctrl="1">' +
        '<div class="s2p-aq-thresh-head">' +
          '<span class="s2p-aq-thresh-title">防抖滞回、反饥饿与固定账号护栏（v1 兼容模式）</span>' +
          '<span class="s2p-aq-section-hint">防止优先级高频震荡并保护 VIP 固定账号</span>' +
        '</div>' +
        '<div class="s2p-aq-sp-row" style="padding:8px 0 12px;margin-bottom:10px;border-bottom:1px solid var(--s2p-aq-border, rgba(148,163,184,0.18));">' +
          '<div class="s2p-aq-sp-row-info">' +
            '<label class="s2p-aq-sp-row-label" for="s2p-sp-as-enabled">启用反饥饿探针 (anti_starvation.enabled)</label>' +
            '<p class="s2p-aq-sp-row-hint">默认开启：长期落入尾部且无流量的正常账号按冷却期拉回探测带；关闭后优先级严格按评分曲线单调排序，已驻留探测带的账号将在下次巡检归位。</p>' +
          '</div>' +
          '<div class="s2p-aq-sp-row-ctrl">' +
            '<label class="s2p-aq-switch">' +
              '<input id="s2p-sp-as-enabled" type="checkbox" data-s2p-sp-field="scoring.anti_starvation.enabled"' + (sc.anti_starvation.enabled !== false ? ' checked' : '') + ' />' +
              '<span class="s2p-aq-switch-track"><span class="s2p-aq-switch-thumb"></span></span>' +
            '</label>' +
          '</div>' +
        '</div>' +
        '<div class="s2p-aq-sp-form-grid-3">' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-cd">变更冷却期 (cooldown_seconds)</label>' +
            '<input id="s2p-sp-cd" type="number" min="0" max="86400" step="30" class="s2p-aq-input" data-s2p-sp-field="scoring.hysteresis.cooldown_seconds" value="' + escapeHtml(sc.hysteresis.cooldown_seconds) + '" />' +
          '</div>' +
          '<div class="s2p-aq-field">' +
            '<label for="s2p-sp-stepup">单次最大提权步长 (max_step_up)</label>' +
            '<input id="s2p-sp-stepup" type="number" min="1" max="1000" step="10" class="s2p-aq-input" data-s2p-sp-field="scoring.hysteresis.max_step_up" value="' + escapeHtml(sc.hysteresis.max_step_up) + '" />' +
          '</div>' +
          '<div class="s2p-aq-field"' + (sc.anti_starvation.enabled === false ? ' style="opacity:0.55;"' : '') + '>' +
            '<label for="s2p-sp-probep">反饥饿探测优先级 (probe_priority)</label>' +
            '<input id="s2p-sp-probep" type="number" min="1" max="1000" step="1" class="s2p-aq-input" data-s2p-sp-field="scoring.anti_starvation.probe_priority" value="' + escapeHtml(sc.anti_starvation.probe_priority) + '"' + (sc.anti_starvation.enabled === false ? ' disabled' : '') + ' />' +
          '</div>' +
          '<div class="s2p-aq-field s2p-aq-field-full" style="grid-column:1 / -1">' +
            '<label for="s2p-sp-pinned">固定保护账号 ID（逗号分隔，跳过所有自动与手动调权）</label>' +
            '<input id="s2p-sp-pinned" type="text" placeholder="例如: 101, 105, 208" class="s2p-aq-input" data-s2p-sp-field="scoring.scheduling.pinned_account_ids" value="' + escapeHtml(settings.pinnedInputText) + '" />' +
          '</div>' +
        '</div>' +
      '</div>';
    }

    function renderSettingsCard4Html(sc) {
      var mode = sc.scheduling.mode || 'dry_run';
      var ak = settings.adminKey || {};
      var keyConfigured = !!ak.configured || !!settings.autoApplyReady;
      var readyBadge = mode === 'auto'
        ? (keyConfigured
            ? '<span class="s2p-aq-badge s2p-aq-badge-healthy"><span class="s2p-aq-dot"></span><span>自动同步就绪 (API Key 已配置)</span></span>'
            : '<span class="s2p-aq-badge s2p-aq-badge-degraded"><span class="s2p-aq-dot"></span><span>未配置 Admin API Key（自动降级预演）</span></span>')
        : '<span class="s2p-aq-badge s2p-aq-badge-insufficient"><span class="s2p-aq-dot-hollow"></span><span>安全预演模式（不写 Sub2API）</span></span>';

      var algVer = (sc.algorithm_version || 'v2').toLowerCase();
      var isV2 = algVer === 'v2';
      var v2Cfg = sc.v2 || DEFAULT_SCORING_CONFIG.v2;
      var strategyParamsHtml = isV2
        ? (renderSettingsV2TiersBlockHtml(v2Cfg) + renderSettingsV2ControlBlockHtml(v2Cfg))
        : (renderSettingsV1CurveBlockHtml(sc) + renderSettingsV1ControlBlockHtml(sc));

      return '<section class="s2p-aq-sp-card">' +
        '<div class="s2p-aq-sp-card-head">' +
          '<div>' +
            '<div class="s2p-aq-sp-title-row">' +
              '<h2 class="s2p-aq-sp-title">智能动态评分与优先级调度策略</h2>' +
              '<span class="s2p-aq-alg-badge ' + (isV2 ? 's2p-aq-alg-badge-v2' : 's2p-aq-alg-badge-v1') + '">' + (isV2 ? '引擎 v2' : '引擎 v1') + '</span>' +
              readyBadge +
            '</div>' +
            '<p class="s2p-aq-sp-desc">结合模型归一化 TTFT、自适应样本池、低 TPS 护栏与分组离散槽位调度，实现组内主力平顶均分并发、病号稳定隔离且零回写震荡。</p>' +
          '</div>' +
        '</div>' +
        '<div class="s2p-aq-sp-card-body">' +
          renderSettingsSchedulingGateHtml(sc, isV2, mode) +
          renderDimensionCombinationSectionHtml(sc) +
          renderSettingsErrorPolicyBlockHtml(sc) +
          renderSettingsCacheRateBlockHtml(sc) +
          renderSettingsTPSBlockHtml(sc) +
          renderSettingsTTFTPenaltyBlockHtml(sc) +
          renderSettingsPresetsBlockHtml(sc) +
          strategyParamsHtml +
          (settings.draft.config_version ? '<div data-s2p-sp-group-sla-matrix="1">'+slaMatrix()+'</div><div class="s2p-aq-wi-sandbox" data-s2p-wi-slot>'+wiSandbox(settings)+'</div>' :
            '<div data-s2p-sp-curve-preview="1">' + renderCurvePreviewSectionHtml() + '</div>') +
        '</div>' +
      '</section>';
    }

    function renderDisableControlHtml() {
      if (settings.disabling) {
        return '<button type="button" class="s2p-aq-btn s2p-aq-btn-danger-solid" disabled>正在停用...</button>';
      }
      if (settings.confirmDisable) {
        return '<div class="s2p-aq-sp-danger-wrap">' +
          '<button type="button" class="s2p-aq-btn s2p-aq-btn-danger-solid" data-s2p-sp-disable-confirm="1">确认停用？</button>' +
          '<button type="button" class="s2p-aq-btn" data-s2p-sp-disable-cancel="1">取消</button>' +
        '</div>';
      }
      return '<button type="button" class="s2p-aq-btn s2p-aq-btn-danger-outline" data-s2p-sp-disable-start="1">停用插件</button>';
    }

    function refreshSettingsDiagnosticsOnly() {
      if (!settings.mounted) return;
      var seq = ++settings.diagnosticsReqSeq;
      if (settings.diagnosticsAbortController) {
        try { settings.diagnosticsAbortController.abort(); } catch (_) {}
      }
      var ctrl = typeof AbortController !== 'undefined' ? new AbortController() : null;
      settings.diagnosticsAbortController = ctrl;
      settings.diagnosticsLoading = true;
      renderSettingsPanel();

      var sig = ctrl ? ctrl.signal : undefined;
      var hReq = apiFetchRaw('/api/plugins/health', { noAuth: true, ignore404: true, signal: sig })
        .catch(function () { return settings.health; });
      var dReq = apiFetchRaw('/api/plugins/diagnostics', { ignore404: true, ignoreAuthError: true, signal: sig })
        .then(function (data) { return { ok: true, data: data }; })
        .catch(function (err) {
          if (err && err.name === 'AbortError') return { aborted: true };
          var kind = 'network';
          if (err && (err.code === 401 || err.code === 403)) kind = 'auth';
          else if (err && typeof err.code === 'number') kind = 'http';
          return { ok: false, error: kind };
        });

      Promise.all([hReq, dReq]).then(function (res) {
        if (!settings.mounted || seq !== settings.diagnosticsReqSeq) return;
        settings.diagnosticsLoading = false;
        if (res[0]) settings.health = res[0];
        var dRes = res[1];
        if (dRes && dRes.ok) {
          if (isValidDiagnosticsPayload(dRes.data)) {
            settings.diagnostics = dRes.data;
            settings.diagnosticsError = null;
            settings.diagnosticsUpdatedAt = Date.now();
          } else {
            settings.diagnostics = null;
            settings.diagnosticsError = null;
          }
        } else if (dRes && !dRes.aborted) {
          settings.diagnostics = null;
          settings.diagnosticsError = dRes.error || 'http';
        }
        renderSettingsPanel();
      }).catch(function () {
        if (!settings.mounted || seq !== settings.diagnosticsReqSeq) return;
        settings.diagnosticsLoading = false;
        renderSettingsPanel();
      });
    }

    function renderSettingsCard1HealthBadgeHtml() {
      var health = settings.health;
      if (settings.loading && !settings.diagnostics && !settings.diagnosticsError) {
        return '<span class="s2p-aq-badge s2p-aq-diag-badge-neutral" data-s2p-sp-health-badge="loading"><span class="s2p-aq-dot-hollow"></span><span>检测状态中...</span></span>';
      }
      if (settings.diagnosticsError) {
        var authTag = settings.diagnosticsError === 'auth'
          ? '<span class="s2p-aq-diag-subtag s2p-aq-diag-subtag-warn">需管理员鉴权</span>'
          : '';
        return '<span class="s2p-aq-badge s2p-aq-diag-badge-unavail" data-s2p-sp-health-badge="unavailable"><span class="s2p-aq-dot-hollow"></span><span>状态暂不可用</span></span>' + authTag;
      }
      var sum = evaluateDiagnosticsSummary(settings.diagnostics);
      var healthSaysDisabled = !!(health && Array.isArray(health.enabled_plugins) && health.enabled_plugins.indexOf(PLUGIN_ID) === -1);
      if ((sum && sum.pluginDisabled) || healthSaysDisabled) {
        return '<span class="s2p-aq-badge s2p-aq-diag-badge-neutral" data-s2p-sp-health-badge="disabled"><span class="s2p-aq-dot-hollow"></span><span>已停用</span></span>';
      }
      if (!sum) {
        if (health && health.status === 'degraded') {
          return '<span class="s2p-aq-badge s2p-aq-diag-badge-warn" data-s2p-sp-health-badge="degraded"><span class="s2p-aq-dot"></span><span>降级运行</span></span>';
        }
        return '<span class="s2p-aq-badge s2p-aq-diag-badge-unavail" data-s2p-sp-health-badge="unavailable"><span class="s2p-aq-dot-hollow"></span><span>状态暂不可用</span></span>';
      }
      if (sum.isHealthy) {
        return '<span class="s2p-aq-badge s2p-aq-badge-healthy" data-s2p-sp-health-badge="ok"><span class="s2p-aq-dot"></span><span>运行正常</span></span>';
      }
      var badgeCls = sum.isCrit ? 's2p-aq-diag-badge-crit' : 's2p-aq-diag-badge-warn';
      var subtagsHtml = sum.subtags.map(function (st) {
        var tagCls = st.level === 'crit' ? 's2p-aq-diag-subtag-crit' : 's2p-aq-diag-subtag-warn';
        return '<span class="s2p-aq-diag-subtag ' + tagCls + '">' + escapeHtml(st.text) + '</span>';
      }).join('');
      return '<span class="s2p-aq-badge ' + badgeCls + '" data-s2p-sp-health-badge="degraded"><span class="s2p-aq-dot"></span><span>降级运行</span></span>' + subtagsHtml;
    }

    function renderSettingsCard1DiagnosticsBlockHtml() {
      var sum = evaluateDiagnosticsSummary(settings.diagnostics);
      var unavail = !sum;
      var spinCls = settings.diagnosticsLoading ? ' s2p-aq-spin' : '';

      var items;
      if (unavail) {
        var subText = settings.loading ? '正在检测运行时诊断...' : '诊断接口暂不可用';
        items = [
          { label: '调度引擎', tone: '', dotCls: '', val: '—', sub: subText },
          { label: '本地持久化', tone: '', dotCls: '', val: '—', sub: subText },
          { label: '只读库与舱壁', tone: '', dotCls: '', val: '—', sub: subText },
          { label: '主动告警', tone: '', dotCls: '', val: '—', sub: subText }
        ];
      } else {
        var sc = sum.sc;
        var pe = sum.pe;
        var db = sum.db;
        var al = sum.al;

        // 1. 调度引擎
        var scTone = '';
        var scDot = 's2p-aq-diag-dot-ok';
        var scVal = '观察模式';
        if (sum.pluginDisabled || sc.mode === 'disabled') {
          scDot = 's2p-aq-diag-dot-neutral';
          scVal = '已停用';
        } else if (sum.schedFails > 0) {
          scTone = sum.schedFails >= 3 ? ' s2p-aq-diag-sp-item-crit' : ' s2p-aq-diag-sp-item-warn';
          scDot = sum.schedFails >= 3 ? 's2p-aq-diag-dot-crit' : 's2p-aq-diag-dot-warn';
          scVal = '异常 ×' + (sum.schedFails > 99 ? '99+' : String(sum.schedFails));
        } else if (sc.mode === 'auto') {
          if (sc.auto_apply_ready === false) {
            scTone = ' s2p-aq-diag-sp-item-warn';
            scDot = 's2p-aq-diag-dot-warn';
            scVal = '自动调权 (未就绪)';
          } else {
            scVal = '自动调权';
          }
        } else {
          scDot = 's2p-aq-diag-dot-neutral';
          scVal = '观察模式';
        }
        var scHeartbeat = sc.last_tick_at ? formatAgeFromIso(sc.last_tick_at) : '—';
        var scCred = sc.auto_apply_ready ? '凭据就绪' : '未配Key';
        var scSub = '最近心跳 ' + scHeartbeat + ' · ' + scCred;

        // 2. 本地持久化
        var peTone = '';
        var peDot = 's2p-aq-diag-dot-ok';
        var peVal = '落盘正常';
        if (sum.safeGuard) {
          peTone = ' s2p-aq-diag-sp-item-crit';
          peDot = 's2p-aq-diag-dot-crit';
          peVal = '落盘保护中';
        } else if (sum.persistErr) {
          peTone = ' s2p-aq-diag-sp-item-crit';
          peDot = 's2p-aq-diag-dot-crit';
          peVal = '写盘异常';
        }
        var peSub = '状态: ' + (pe.state_healthy === false ? '异常' : '正常') + ' · 审计: ' + (pe.audit_healthy === false ? '异常' : '正常');

        // 3. 只读库与舱壁
        var dbTone = '';
        var dbDot = 's2p-aq-diag-dot-ok';
        var dbVal = '—';
        if (db.status === 'disabled') {
          dbDot = 's2p-aq-diag-dot-neutral';
          dbVal = '—';
        } else if (sum.dbErr) {
          dbTone = ' s2p-aq-diag-sp-item-crit';
          dbDot = 's2p-aq-diag-dot-crit';
          dbVal = '连接异常';
        } else {
          if (sum.dbTimeouts > 0 || db.status === 'degraded') {
            dbTone = ' s2p-aq-diag-sp-item-warn';
            dbDot = 's2p-aq-diag-dot-warn';
          }
          dbVal = '连接 ' + (db.pool_acquired != null ? db.pool_acquired : 0) + '/' + (db.pool_max != null ? db.pool_max : 0);
        }
        var dbOlapStr = (db.status === 'disabled' || db.olap_inflight == null || db.olap_max == null)
          ? '—/—'
          : (db.olap_inflight + '/' + db.olap_max);
        var dbSub = '重型舱壁 ' + dbOlapStr + ' · 1h超时 ' + sum.dbTimeouts;

        // 4. 主动告警
        var alTone = '';
        var alDot = 's2p-aq-diag-dot-ok';
        var alVal = '运行正常';
        var firingN = Number(al.firing_count) || 0;
        if (al.enabled === false) {
          alDot = 's2p-aq-diag-dot-neutral';
          alVal = '已关闭';
        } else if (sum.alertDelivFail > 0 || sum.alertDropped > 0) {
          alTone = ' s2p-aq-diag-sp-item-warn';
          alDot = 's2p-aq-diag-dot-warn';
          alVal = '投递异常';
        } else if (firingN > 0) {
          alTone = ' s2p-aq-diag-sp-item-warn';
          alDot = 's2p-aq-diag-dot-warn';
          alVal = '触发中 ' + firingN;
        }
        var alSub = '24h投递失败 ' + sum.alertDelivFail + ' · 队列丢弃 ' + sum.alertDropped;

        items = [
          { label: '调度引擎', tone: scTone, dotCls: scDot, val: scVal, sub: scSub },
          { label: '本地持久化', tone: peTone, dotCls: peDot, val: peVal, sub: peSub },
          { label: '只读库与舱壁', tone: dbTone, dotCls: dbDot, val: dbVal, sub: dbSub },
          { label: '主动告警', tone: alTone, dotCls: alDot, val: alVal, sub: alSub }
        ];
      }

      var cardsHtml = items.map(function (it) {
        var dotHtml = it.dotCls ? ('<span class="s2p-aq-dot ' + it.dotCls + '" aria-hidden="true"></span>') : '';
        return '<div class="s2p-aq-diag-sp-item' + it.tone + '">' +
          '<span class="s2p-aq-sp-stat-label">' + escapeHtml(it.label) + '</span>' +
          '<div class="s2p-aq-diag-sp-val">' + dotHtml + '<span>' + escapeHtml(it.val) + '</span></div>' +
          '<span class="s2p-aq-diag-sp-sub">' + escapeHtml(it.sub) + '</span>' +
        '</div>';
      }).join('');

      return '<div class="s2p-aq-diag-sp-block" data-s2p-sp-diag-block="1">' +
        '<div class="s2p-aq-diag-sp-head">' +
          '<span class="s2p-aq-diag-sp-title">运行时诊断摘要</span>' +
          '<button type="button" class="s2p-aq-diag-sp-refresh" data-s2p-sp-diag-refresh="1"' + (settings.diagnosticsLoading ? ' disabled' : '') + '>' +
            '<span class="' + spinCls + '" aria-hidden="true">↻</span> 刷新状态' +
          '</button>' +
        '</div>' +
        '<div class="s2p-aq-diag-sp-grid">' + cardsHtml + '</div>' +
      '</div>';
    }

    function renderSettingsPanel() {
      if (!settings.panelEl) return;
      var prevDetails = settings.panelEl.querySelector('[data-s2p-sp-dim-advanced="1"]');
      if (prevDetails) {
        settings.dimWeightsOpen = !!prevDetails.open;
      }
      var cfg = settings.draft;
      var health = settings.health;
      var dbStatus = health && health.database ? health.database : (settings.loading ? 'loading' : 'unknown');
      var dbDot = dbStatus === 'ok'
        ? '<span class="s2p-aq-dot" style="background:var(--s2p-healthy-dot)"></span><span class="s2p-aq-val-healthy">正常 (只读)</span>'
        : (dbStatus === 'error'
          ? '<span class="s2p-aq-dot" style="background:var(--s2p-unhealthy-dot)"></span><span class="s2p-aq-val-unhealthy">连接异常</span>'
          : '<span class="s2p-aq-val-muted">' + (settings.loading ? '检测中...' : '未连接') + '</span>');

      var opsSub = settings.opsEnabled === false
        ? '⚠ Ops 监控未开启（错误率暂缺）'
        : (settings.opsEnabled === true ? 'Sub2API Ops 监控已开启' : 'PostgreSQL 只读遥测');

      var uptimeStr = health && health.uptime_sec != null ? formatUptime(health.uptime_sec) : (settings.loading ? '加载中...' : '—');
      var hostVerStr = health && health.version ? ('plugin-host ' + health.version) : 'Sidecar 独立运行时';

      var winPillsHtml = WINDOWS.map(function (w) {
        var active = cfg.default_window === w ? ' s2p-aq-active' : '';
        return '<button type="button" class="s2p-aq-seg-btn' + active + '" data-s2p-sp-win="' + w + '">' + w + '</button>';
      }).join('');

      var refreshPresets = [
        { v: 0, l: '关闭' },
        { v: 15, l: '15s' },
        { v: 30, l: '30s' },
        { v: 60, l: '60s' }
      ].map(function (p) {
        var active = Number(cfg.auto_refresh_seconds) === p.v ? ' s2p-aq-active' : '';
        return '<button type="button" class="s2p-aq-preset-chip' + active + '" data-s2p-sp-refresh-preset="' + p.v + '">' + p.l + '</button>';
      }).join('');

      var validationErr = validateConfigPayload(cfg);
      var statusCls = 's2p-aq-sp-status';
      var statusLabel = settings.statusText;
      if (validationErr) {
        statusCls += ' s2p-aq-sp-status-err';
        statusLabel = '⚠ ' + validationErr;
      } else if (settings.statusType === 'ok') {
        statusCls += ' s2p-aq-sp-status-ok';
      } else if (settings.statusType === 'err') {
        statusCls += ' s2p-aq-sp-status-err';
      } else if (settings.dirty) {
        statusCls += ' s2p-aq-sp-status-warn';
        statusLabel = '有未保存的更改';
      }

      settings.panelEl.innerHTML =
        // ---- Card 1: 插件状态与运行环境 ----
        '<section class="s2p-aq-sp-card">' +
          '<div class="s2p-aq-sp-card-head">' +
            '<div>' +
              '<div class="s2p-aq-sp-title-row">' +
                '<h2 class="s2p-aq-sp-title">账号质量监控插件</h2>' +
                '<span class="s2p-aq-sp-ver-badge">v' + escapeHtml(PLUGIN_VERSION) + '</span>' +
                renderSettingsCard1HealthBadgeHtml() +
              '</div>' +
              '<p class="s2p-aq-sp-desc">通过独立 Sidecar 遥测网关实时聚合 Sub2API 只读数据，不修改 Sub2API 源码与主库表结构。</p>' +
            '</div>' +
          '</div>' +
          '<div class="s2p-aq-sp-card-body">' +
            '<div class="s2p-aq-sp-stats-grid">' +
              '<div class="s2p-aq-sp-stat-box">' +
                '<span class="s2p-aq-sp-stat-label">数据连接</span>' +
                '<div class="s2p-aq-sp-stat-val">' + dbDot + '</div>' +
                '<span class="s2p-aq-sp-stat-sub">' + escapeHtml(opsSub) + '</span>' +
              '</div>' +
              '<div class="s2p-aq-sp-stat-box">' +
                '<span class="s2p-aq-sp-stat-label">宿主运行时长</span>' +
                '<div class="s2p-aq-sp-stat-val">' + escapeHtml(uptimeStr) + '</div>' +
                '<span class="s2p-aq-sp-stat-sub">' + escapeHtml(hostVerStr) + '</span>' +
              '</div>' +
              '<div class="s2p-aq-sp-stat-box">' +
                '<span class="s2p-aq-sp-stat-label">作用页面</span>' +
                '<div class="s2p-aq-sp-stat-val">账号管理 · 系统设置</div>' +
                '<span class="s2p-aq-sp-stat-sub">/admin/accounts, /admin/settings</span>' +
              '</div>' +
            '</div>' +
            renderSettingsCard1DiagnosticsBlockHtml() +
            '<div class="s2p-aq-sp-quick-bar">' +
              '<button type="button" class="s2p-aq-btn" data-s2p-sp-goto-accounts="1">前往账号管理查看实时指标 →</button>' +
              '<div data-s2p-sp-danger-slot="1">' + renderDisableControlHtml() + '</div>' +
            '</div>' +
          '</div>' +
        '</section>' +

        // ---- Card 2: 采集口径与默认视图 ----
        '<section class="s2p-aq-sp-card">' +
          '<div class="s2p-aq-sp-card-head">' +
            '<div>' +
              '<h2 class="s2p-aq-sp-title">采集口径与默认视图</h2>' +
              '<p class="s2p-aq-sp-desc">配置账号管理页面的默认统计窗口、轮询频率以及 Failover 切流与鉴权错误归因规则。</p>' +
            '</div>' +
          '</div>' +
          '<div class="s2p-aq-sp-card-body">' +
            '<div class="s2p-aq-sp-row">' +
              '<div class="s2p-aq-sp-row-info">' +
                '<span class="s2p-aq-sp-row-label">默认统计时间窗口</span>' +
                '<p class="s2p-aq-sp-row-hint">打开账号管理页面时默认加载的时间范围（可在工具栏随时切换）。</p>' +
              '</div>' +
              '<div class="s2p-aq-sp-row-ctrl">' +
                '<div class="s2p-aq-seg" data-s2p-sp-win-group="1">' + winPillsHtml + '</div>' +
              '</div>' +
            '</div>' +
            '<div class="s2p-aq-sp-row">' +
              '<div class="s2p-aq-sp-row-info">' +
                '<label class="s2p-aq-sp-row-label" for="s2p-sp-refresh">自动刷新间隔 (秒)</label>' +
                '<p class="s2p-aq-sp-row-hint">填 0 表示关闭自动轮询；开启时允许范围 10 ~ 300 秒（标签页切后台自动暂停）。</p>' +
              '</div>' +
              '<div class="s2p-aq-sp-row-ctrl">' +
                '<input id="s2p-sp-refresh" type="number" min="0" max="300" step="1" class="s2p-aq-sp-num-input" data-s2p-sp-field="auto_refresh_seconds" value="' + escapeHtml(cfg.auto_refresh_seconds) + '" />' +
                '<div class="s2p-aq-preset-group" data-s2p-sp-refresh-presets="1">' + refreshPresets + '</div>' +
              '</div>' +
            '</div>' +
            '<div class="s2p-aq-sp-row">' +
              '<div class="s2p-aq-sp-row-info">' +
                '<label class="s2p-aq-sp-row-label" for="s2p-sp-failover">默认计入 Failover 已恢复失败</label>' +
                '<p class="s2p-aq-sp-row-hint">开启后，账号触发上游错误并被自动切流至其他账号成功恢复的事件也会计入该账号错误率，防止「静默慢死」账号隐身。</p>' +
              '</div>' +
              '<div class="s2p-aq-sp-row-ctrl">' +
                '<label class="s2p-aq-switch">' +
                  '<input id="s2p-sp-failover" type="checkbox" data-s2p-sp-field="include_recovered_failovers"' + (cfg.include_recovered_failovers ? ' checked' : '') + ' />' +
                  '<span class="s2p-aq-switch-track"><span class="s2p-aq-switch-thumb"></span></span>' +
                '</label>' +
              '</div>' +
            '</div>' +
            '<div class="s2p-aq-sp-row">' +
              '<div class="s2p-aq-sp-row-info">' +
                '<label class="s2p-aq-sp-row-label" for="s2p-sp-auth">401 / 403 鉴权错误立即标红</label>' +
                '<p class="s2p-aq-sp-row-hint">窗口内一旦检测到 ≥1 次 401/403 或 OAuth 凭证异常，立即判定为「异常」并标红告警，不受最小有效样本数豁免。</p>' +
              '</div>' +
              '<div class="s2p-aq-sp-row-ctrl">' +
                '<label class="s2p-aq-switch">' +
                  '<input id="s2p-sp-auth" type="checkbox" data-s2p-sp-field="auth_error_immediate_unhealthy"' + (cfg.auth_error_immediate_unhealthy ? ' checked' : '') + ' />' +
                  '<span class="s2p-aq-switch-track"><span class="s2p-aq-switch-thumb"></span></span>' +
                '</label>' +
              '</div>' +
            '</div>' +
            '<div class="s2p-aq-sp-row">' +
              '<div class="s2p-aq-sp-row-info">' +
                '<label class="s2p-aq-sp-row-label" for="s2p-sp-minsample">最小有效样本数</label>' +
                '<p class="s2p-aq-sp-row-hint">允许范围 1 ~ 1000。窗口内总请求数低于该值时标记为「样本不足」，避免冷启动单次偶发抖动误报。</p>' +
              '</div>' +
              '<div class="s2p-aq-sp-row-ctrl">' +
                '<input id="s2p-sp-minsample" type="number" min="1" max="1000" step="1" class="s2p-aq-sp-num-input" data-s2p-sp-field="min_sample_count" value="' + escapeHtml(cfg.min_sample_count) + '" />' +
              '</div>' +
            '</div>' +
          '</div>' +
        '</section>' +

        // ---- Card 3: 健康度评分与异常阈值 ----
        '<section class="s2p-aq-sp-card">' +
          '<div class="s2p-aq-sp-card-head">' +
            '<div>' +
              '<h2 class="s2p-aq-sp-title">健康度评分与异常阈值</h2>' +
              '<p class="s2p-aq-sp-desc">调整 TTFT P95 首字延迟与错误率的三区间分级边界，保存后立即应用于账号健康度判定与表格高亮。</p>' +
            '</div>' +
          '</div>' +
          '<div class="s2p-aq-sp-card-body">' +
            '<div class="s2p-aq-thresh-block">' +
              '<div class="s2p-aq-thresh-head">' +
                '<span class="s2p-aq-thresh-title">TTFT P95 首字延迟阈值 (ms)</span>' +
                '<span class="s2p-aq-section-hint">良好上限 100~60000ms · 异常下限 200~120000ms</span>' +
              '</div>' +
              '<div class="s2p-aq-thresh-inputs">' +
                '<div class="s2p-aq-field">' +
                  '<label for="s2p-sp-tgood">良好上限 (ms)</label>' +
                  '<input id="s2p-sp-tgood" type="number" min="100" max="60000" step="50" class="s2p-aq-input" data-s2p-sp-field="ttft_p95_good_ms" value="' + escapeHtml(cfg.thresholds.ttft_p95_good_ms) + '" />' +
                '</div>' +
                '<div class="s2p-aq-field">' +
                  '<label for="s2p-sp-twarn">异常下限 (ms)</label>' +
                  '<input id="s2p-sp-twarn" type="number" min="200" max="120000" step="100" class="s2p-aq-input" data-s2p-sp-field="ttft_p95_warn_ms" value="' + escapeHtml(cfg.thresholds.ttft_p95_warn_ms) + '" />' +
                '</div>' +
              '</div>' +
              '<div data-s2p-sp-zone="ttft">' + renderZoneVisualHtml('ttft', cfg.thresholds.ttft_p95_good_ms, cfg.thresholds.ttft_p95_warn_ms) + '</div>' +
            '</div>' +

            '<div class="s2p-aq-thresh-block">' +
              '<div class="s2p-aq-thresh-head">' +
                '<span class="s2p-aq-thresh-title">错误率阈值 (%)</span>' +
                '<span class="s2p-aq-section-hint">良好上限 0~100% · 异常下限 0.1~100%</span>' +
              '</div>' +
              '<div class="s2p-aq-thresh-inputs">' +
                '<div class="s2p-aq-field">' +
                  '<label for="s2p-sp-egood">良好上限 (%)</label>' +
                  '<input id="s2p-sp-egood" type="number" min="0" max="100" step="0.1" class="s2p-aq-input" data-s2p-sp-field="error_rate_good_pct" value="' + escapeHtml(cfg.thresholds.error_rate_good_pct) + '" />' +
                '</div>' +
                '<div class="s2p-aq-field">' +
                  '<label for="s2p-sp-ewarn">异常下限 (%)</label>' +
                  '<input id="s2p-sp-ewarn" type="number" min="0.1" max="100" step="0.1" class="s2p-aq-input" data-s2p-sp-field="error_rate_warn_pct" value="' + escapeHtml(cfg.thresholds.error_rate_warn_pct) + '" />' +
                '</div>' +
              '</div>' +
              '<div data-s2p-sp-zone="err">' + renderZoneVisualHtml('err', cfg.thresholds.error_rate_good_pct, cfg.thresholds.error_rate_warn_pct) + '</div>' +
            '</div>' +
          '</div>' +
        '</section>' +

        // ---- Card 4: 智能动态评分与非线性优先级映射 ----
        renderSettingsCard4Html(cfg.scoring) +
        renderFinSettings(cfg.finops) +

        // ---- Card 5: 高危故障与熔断主动告警 ----
        renderSettingsCard5AlertsHtml(cfg.scoring) +

        // ---- Independent Action Bar (Strictly Outside Native <form>) ----
        '<div class="s2p-aq-sp-action-bar">' + wiConflict(settings) +
          '<span class="' + statusCls + '" data-s2p-sp-status="1">' + escapeHtml(statusLabel) + '</span>' +
          '<div class="s2p-aq-sp-action-btns">' +
            '<button type="button" class="s2p-aq-btn s2p-aq-btn-lg" data-s2p-sp-reset="1">恢复默认</button>' +
            '<button type="button" class="s2p-aq-btn s2p-aq-btn-primary s2p-aq-btn-lg" data-s2p-sp-save="1"' + ((settings.saving || !!validationErr) ? ' disabled' : '') + '>' + (settings.saving ? '保存中...' : '保存插件配置') + '</button>' +
          '</div>' +
        '</div>';

      if (pendingFinSettings && !settings.loading) {
        pendingFinSettings = false;
        jumpFlash(settings.panelEl.querySelector('#s2p-finops-settings-card'));
      }
      if (pendingScrollToAlertCard) {
        pendingScrollToAlertCard = false;
        window.setTimeout(scrollAndHighlightAlertCard, 60);
      }
      syncAlertTimers();
    }

    function updateSettingsLiveFeedbackInPlace() {
      if (!settings.panelEl) return;
      var cfg = settings.draft;
      var ttftZone = settings.panelEl.querySelector('[data-s2p-sp-zone="ttft"]');
      if (ttftZone) {
        ttftZone.innerHTML = renderZoneVisualHtml('ttft', cfg.thresholds.ttft_p95_good_ms, cfg.thresholds.ttft_p95_warn_ms);
      }
      var errZone = settings.panelEl.querySelector('[data-s2p-sp-zone="err"]');
      if (errZone) {
        errZone.innerHTML = renderZoneVisualHtml('err', cfg.thresholds.error_rate_good_pct, cfg.thresholds.error_rate_warn_pct);
      }
      var cacheZone = settings.panelEl.querySelector('[data-s2p-sp-zone="cache"]');
      if (cacheZone && cfg.scoring && cfg.scoring.cache_rate) {
        cacheZone.innerHTML = renderZoneVisualHtml('cache', cfg.scoring.cache_rate.good_pct, cfg.scoring.cache_rate.warn_pct);
      }
      var tpsZone = settings.panelEl.querySelector('[data-s2p-sp-zone="tps"]');
      if (tpsZone && cfg.scoring && cfg.scoring.tps) {
        tpsZone.innerHTML = renderZoneVisualHtml('tps', cfg.scoring.tps.good_tps, cfg.scoring.tps.warn_tps);
      }
      var tpsPreview = settings.panelEl.querySelector('[data-s2p-sp-tps-preview="1"]');
      if (tpsPreview && cfg.scoring && cfg.scoring.tps) {
        tpsPreview.innerHTML = renderTPSPenaltyPreviewHtml(cfg.scoring.tps);
      }

      // Sync refresh preset active states
      var presets = settings.panelEl.querySelectorAll('[data-s2p-sp-refresh-preset]');
      for (var i = 0; i < presets.length; i++) {
        var pv = parseInt(presets[i].getAttribute('data-s2p-sp-refresh-preset'), 10);
        presets[i].classList.toggle('s2p-aq-active', Number(cfg.auto_refresh_seconds) === pv);
      }

      // Sync curve preset active states
      var curvePresets = settings.panelEl.querySelectorAll('[data-s2p-sp-preset]');
      for (var cp = 0; cp < curvePresets.length; cp++) {
        var cpk = curvePresets[cp].getAttribute('data-s2p-sp-preset');
        curvePresets[cp].classList.toggle('s2p-aq-active', cfg.scoring && cfg.scoring.preset === cpk);
      }

      // Sync cache scene preset active states
      var activeCacheKey = detectActiveCachePresetKey(cfg.scoring && cfg.scoring.cache_rate);
      var cachePresetBtns = settings.panelEl.querySelectorAll('[data-s2p-sp-cache-preset]');
      for (var cpi = 0; cpi < cachePresetBtns.length; cpi++) {
        var cpKey = cachePresetBtns[cpi].getAttribute('data-s2p-sp-cache-preset');
        cachePresetBtns[cpi].classList.toggle('s2p-aq-active', activeCacheKey === cpKey);
      }

      var validationErr = validateConfigPayload(cfg);
      var statusEl = settings.panelEl.querySelector('[data-s2p-sp-status="1"]');
      var saveBtn = settings.panelEl.querySelector('[data-s2p-sp-save="1"]');
      if (statusEl) {
        statusEl.className = 's2p-aq-sp-status' + (validationErr ? ' s2p-aq-sp-status-err' : (settings.dirty ? ' s2p-aq-sp-status-warn' : ''));
        statusEl.textContent = validationErr ? ('⚠ ' + validationErr) : (settings.dirty ? '有未保存的更改' : settings.statusText);
      }
      if (saveBtn) {
        saveBtn.disabled = settings.saving || !!validationErr;
      }
    }

    function onSettingsPanelInput(e) {
      var filter=e.target&&e.target.getAttribute&&e.target.getAttribute('data-wi-filter');
      if(filter){
        if(e.type==='input')return;
        if(filter==='accounts')wiOnly=e.target.checked;
        if(filter==='groups')wiShowAll=!e.target.checked;
        if(filter==='group')wiGroup=e.target.value;
        wiPaint(settings);return;
      }
      var target = e.target;
      if (!target || typeof target.getAttribute !== 'function') return;
      if (finSettingsInput(e, target)) return;
      if (target.getAttribute('data-s2p-sp-admin-key-input') === '1') {
        settings.adminKeyInput = target.value || '';
        var akSaveBtn = settings.panelEl && settings.panelEl.querySelector('[data-s2p-sp-admin-key-save="1"]');
        if (akSaveBtn) {
          akSaveBtn.disabled = settings.adminKeySaving || settings.adminKeyClearing || !settings.adminKeyInput.trim();
        }
        return;
      }

      // Card 5: Alerting policy controls & channel enable switch
      var alertChToggle = target.getAttribute('data-s2p-alert-ch-toggle');
      if (alertChToggle) {
        if (e.type === 'input') return;
        toggleAlertChannelEnabled(alertChToggle, !!target.checked);
        return;
      }
      var alertPolField = target.getAttribute('data-s2p-alert-policy');
      if (alertPolField) {
        if (alertPolField === 'enabled' || alertPolField === 'batch_aggregate') {
          if (e.type === 'input') return;
          alerts.policyDraft[alertPolField] = !!target.checked;
          alerts.policyDirty = true;
          alerts.policyStatusType = 'warn';
          renderSettingsPanel();
          return;
        }
        if (alertPolField === 'cooldown_minutes' || alertPolField === 'max_alerts_per_hour') {
          alerts.policyDraft[alertPolField] = target.value === '' ? NaN : parseInt(target.value, 10);
          alerts.policyDirty = true;
          alerts.policyStatusType = 'warn';
          updateAlertPolicyFooterInPlace();
          return;
        }
      }
      var alertRuleKey = target.getAttribute('data-s2p-alert-rule');
      if (alertRuleKey) {
        if (e.type === 'input') return;
        if (alertRuleKey === 'recovery_notify') {
          alerts.policyDraft.send_recovery = !!target.checked;
        } else {
          if (!alerts.policyDraft.rules) alerts.policyDraft.rules = cloneDefaultAlertPolicy().rules;
          if (!alerts.policyDraft.rules[alertRuleKey]) alerts.policyDraft.rules[alertRuleKey] = { enabled: true, severity: 'high' };
          alerts.policyDraft.rules[alertRuleKey].enabled = !!target.checked;
          if (finRules[alertRuleKey]) renderSettingsPanel();
        }
        alerts.policyDirty = true;
        alerts.policyStatusType = 'warn';
        updateAlertPolicyFooterInPlace();
        return;
      }

      var dimToggleKey = target.getAttribute('data-s2p-sp-dim-toggle');
      if (dimToggleKey) {
        // Handle on 'change' only to avoid double firing with 'input'
        if (e.type === 'input') return;
        var scDims = settings.draft.scoring.dimensions || normalizeDimensionsObj(null);
        var nextVal = !!target.checked;
        if (!nextVal) {
          var remaining = 0;
          for (var di = 0; di < DIMENSION_DEFS.length; di++) {
            var k = DIMENSION_DEFS[di].key;
            if (k !== dimToggleKey && scDims[k]) remaining++;
          }
          if (remaining < 1) {
            target.checked = true;
            return;
          }
        }
        scDims[dimToggleKey] = nextVal;
        settings.draft.scoring.dimensions = scDims;
        settings.dirty = true;
        settings.statusType = 'warn';
        renderSettingsPanel();
        scheduleCurvePreview();
        return;
      }

      var field = target.getAttribute('data-s2p-sp-field');
      if (!field) return;

      settings.dirty = true;
      settings.statusType = 'warn';

      if (field === 'include_recovered_failovers' || field === 'auth_error_immediate_unhealthy') {
        settings.draft[field] = !!target.checked;
      } else if (field === 'auto_refresh_seconds' || field === 'min_sample_count') {
        settings.draft[field] = target.value === '' ? NaN : parseInt(target.value, 10);
      } else if (field === 'ttft_p95_good_ms' || field === 'ttft_p95_warn_ms') {
        settings.draft.thresholds[field] = target.value === '' ? NaN : parseInt(target.value, 10);
      } else if (field === 'error_rate_good_pct' || field === 'error_rate_warn_pct') {
        settings.draft.thresholds[field] = target.value === '' ? NaN : parseFloat(target.value);
      } else if (field === 'scoring.enabled') {
        settings.draft.scoring.enabled = !!target.checked;
      } else if (field === 'scoring.latency.allow_duration_fallback') {
        if (e.type === 'input') return;
        settings.draft.scoring.latency.allow_duration_fallback = !!target.checked;
        renderSettingsPanel();
        scheduleCurvePreview();
        return;
      } else if (field === 'scoring.reliability.exempt_non_upstream') {
        if (e.type === 'input') return;
        if (!settings.draft.scoring.reliability) {
          settings.draft.scoring.reliability = Object.assign({}, DEFAULT_SCORING_CONFIG.reliability);
        }
        settings.draft.scoring.reliability.exempt_non_upstream = !!target.checked;
        settings.draft.scoring.reliability.use_explicit_zero_weights = true;
      } else if (field.indexOf('scoring.reliability.weight_') === 0) {
        var rwKey = field.split('.')[2];
        if (!settings.draft.scoring.reliability) {
          settings.draft.scoring.reliability = Object.assign({}, DEFAULT_SCORING_CONFIG.reliability);
        }
        settings.draft.scoring.reliability[rwKey] = target.value === '' ? NaN : parseFloat(target.value);
        settings.draft.scoring.reliability.use_explicit_zero_weights = true;
      } else if (field.indexOf('scoring.weights.') === 0) {
        var wKey = field.split('.')[2];
        settings.draft.scoring.weights[wKey] = target.value === '' ? NaN : parseFloat(target.value);
        updateDimensionVisualsInPlace();
        scheduleCurvePreview();
      } else if (field === 'scoring.cache_rate.good_pct' || field === 'scoring.cache_rate.warn_pct') {
        var crFKey = field.split('.')[2];
        if (!settings.draft.scoring.cache_rate) {
          settings.draft.scoring.cache_rate = Object.assign({}, DEFAULT_SCORING_CONFIG.cache_rate);
        }
        settings.draft.scoring.cache_rate[crFKey] = target.value === '' ? NaN : parseFloat(target.value);
        scheduleCurvePreview();
      } else if (field === 'scoring.cache_rate.min_input_tokens' || field === 'scoring.cache_rate.min_requests') {
        var crIKey = field.split('.')[2];
        if (!settings.draft.scoring.cache_rate) {
          settings.draft.scoring.cache_rate = Object.assign({}, DEFAULT_SCORING_CONFIG.cache_rate);
        }
        settings.draft.scoring.cache_rate[crIKey] = target.value === '' ? NaN : parseInt(target.value, 10);
        scheduleCurvePreview();
      } else if (field === 'scoring.tps.enabled') {
        if (e.type === 'input') return;
        if (!settings.draft.scoring.tps) {
          settings.draft.scoring.tps = Object.assign({}, DEFAULT_SCORING_CONFIG.tps);
        }
        settings.draft.scoring.tps.enabled = !!target.checked;
        renderSettingsPanel();
        updateSettingsLiveFeedbackInPlace();
        scheduleCurvePreview();
        return;
      } else if (field === 'scoring.tps.good_tps' || field === 'scoring.tps.warn_tps' || field === 'scoring.tps.max_penalty') {
        var tpsFKey = field.split('.')[2];
        if (!settings.draft.scoring.tps) {
          settings.draft.scoring.tps = Object.assign({}, DEFAULT_SCORING_CONFIG.tps);
        }
        settings.draft.scoring.tps[tpsFKey] = target.value === '' ? NaN : parseFloat(target.value);
        scheduleCurvePreview();
      } else if (field === 'scoring.tps.min_samples') {
        if (!settings.draft.scoring.tps) {
          settings.draft.scoring.tps = Object.assign({}, DEFAULT_SCORING_CONFIG.tps);
        }
        settings.draft.scoring.tps.min_samples = target.value === '' ? NaN : parseInt(target.value, 10);
        scheduleCurvePreview();
      } else if (field === 'scoring.ttft_penalty.enabled') {
        if (e.type === 'input') return;
        if (!settings.draft.scoring.ttft_penalty) {
          settings.draft.scoring.ttft_penalty = Object.assign({}, DEFAULT_SCORING_CONFIG.ttft_penalty);
        }
        settings.draft.scoring.ttft_penalty.enabled = !!target.checked;
        renderSettingsPanel();
        updateSettingsLiveFeedbackInPlace();
        scheduleCurvePreview();
        return;
      } else if (field === 'scoring.ttft_penalty.max_penalty') {
        if (!settings.draft.scoring.ttft_penalty) {
          settings.draft.scoring.ttft_penalty = Object.assign({}, DEFAULT_SCORING_CONFIG.ttft_penalty);
        }
        settings.draft.scoring.ttft_penalty.max_penalty = target.value === '' ? NaN : parseFloat(target.value);
        scheduleCurvePreview();
      } else if (field === 'scoring.ttft_penalty.warn_ms' || field === 'scoring.ttft_penalty.min_samples') {
        var tpIKey = field.split('.')[2];
        if (!settings.draft.scoring.ttft_penalty) {
          settings.draft.scoring.ttft_penalty = Object.assign({}, DEFAULT_SCORING_CONFIG.ttft_penalty);
        }
        settings.draft.scoring.ttft_penalty[tpIKey] = target.value === '' ? NaN : parseInt(target.value, 10);
        scheduleCurvePreview();
      } else if (field === 'scoring.curve.priority_min' || field === 'scoring.curve.priority_max' || field === 'scoring.curve.head_priority_ceil') {
        var cKey = field.split('.')[2];
        settings.draft.scoring.curve[cKey] = target.value === '' ? NaN : parseInt(target.value, 10);
        settings.draft.scoring.preset = 'custom';
        syncCurveBoundsDependencies(settings.draft.scoring);
        scheduleCurvePreview();
      } else if (field === 'scoring.curve.head_score_threshold' || field === 'scoring.curve.tail_steepness') {
        var fKey = field.split('.')[2];
        settings.draft.scoring.curve[fKey] = target.value === '' ? NaN : parseFloat(target.value);
        settings.draft.scoring.preset = 'custom';
        scheduleCurvePreview();
      } else if (field === 'scoring.curve.head_bucket_mode') {
        settings.draft.scoring.curve.head_bucket_mode = target.value;
        scheduleCurvePreview();
      } else if (field === 'scoring.hysteresis.cooldown_seconds' || field === 'scoring.hysteresis.max_step_up') {
        var hKey = field.split('.')[2];
        settings.draft.scoring.hysteresis[hKey] = target.value === '' ? NaN : parseInt(target.value, 10);
        settings.draft.scoring.preset = 'custom';
      } else if (field === 'scoring.anti_starvation.enabled') {
        if (e.type === 'input') return;
        settings.draft.scoring.anti_starvation.enabled = !!target.checked;
        renderSettingsPanel();
        updateSettingsLiveFeedbackInPlace();
        return;
      } else if (field === 'scoring.anti_starvation.probe_priority') {
        settings.draft.scoring.anti_starvation.probe_priority = target.value === '' ? NaN : parseInt(target.value, 10);
      } else if (field.indexOf('scoring.v2.tiers.') === 0) {
        var tierK = field.split('.')[3];
        if (!settings.draft.scoring.v2) {
          settings.draft.scoring.v2 = JSON.parse(JSON.stringify(DEFAULT_SCORING_CONFIG.v2));
        }
        if (!settings.draft.scoring.v2.tiers) {
          settings.draft.scoring.v2.tiers = Object.assign({}, DEFAULT_SCORING_CONFIG.v2.tiers);
        }
        settings.draft.scoring.v2.tiers[tierK] = target.value === '' ? NaN : parseInt(target.value, 10);
        settings.draft.scoring.preset = 'custom';
        scheduleCurvePreview();
      } else if (field === 'scoring.v2.canary_enabled') {
        if (e.type === 'input') return;
        if (!settings.draft.scoring.v2) {
          settings.draft.scoring.v2 = JSON.parse(JSON.stringify(DEFAULT_SCORING_CONFIG.v2));
        }
        settings.draft.scoring.v2.canary_enabled = !!target.checked;
        renderSettingsPanel();
        updateSettingsLiveFeedbackInPlace();
        scheduleCurvePreview();
        return;
      } else if (
        field === 'scoring.v2.ttft_circuit_break_enabled' ||
        field === 'scoring.v2.ttft_circuit_break_disable_schedulable' ||
        field === 'scoring.v2.cold_start_explore_enabled'
      ) {
        if (e.type === 'input') return;
        var v2BKey = field.split('.')[2];
        if (!settings.draft.scoring.v2) {
          settings.draft.scoring.v2 = JSON.parse(JSON.stringify(DEFAULT_SCORING_CONFIG.v2));
        }
        settings.draft.scoring.v2[v2BKey] = !!target.checked;
        renderSettingsPanel();
        updateSettingsLiveFeedbackInPlace();
        scheduleCurvePreview();
        return;
      } else if (
        field === 'scoring.v2.head_gap_points' ||
        field === 'scoring.v2.head_min_score' ||
        field === 'scoring.v2.min_proven_samples' ||
        field === 'scoring.v2.tier_hysteresis_margin'
      ) {
        var v2FKey = field.split('.')[2];
        if (!settings.draft.scoring.v2) {
          settings.draft.scoring.v2 = JSON.parse(JSON.stringify(DEFAULT_SCORING_CONFIG.v2));
        }
        settings.draft.scoring.v2[v2FKey] = target.value === '' ? NaN : parseFloat(target.value);
        settings.draft.scoring.preset = 'custom';
        scheduleCurvePreview();
      } else if (
        field === 'scoring.v2.demote_confirm_ticks' ||
        field === 'scoring.v2.promote_confirm_ticks' ||
        field === 'scoring.v2.min_hold_seconds' ||
        field === 'scoring.v2.quarantine_wait_minutes' ||
        field === 'scoring.v2.canary_duration_minutes' ||
        field === 'scoring.v2.canary_backoff_base_minutes' ||
        field === 'scoring.v2.max_canaries_per_group' ||
        field === 'scoring.v2.auth_lock_minutes' ||
        field === 'scoring.v2.ttft_circuit_break_avg_ms' ||
        field === 'scoring.v2.ttft_circuit_break_min_samples' ||
        field === 'scoring.v2.ttft_circuit_break_min_slow_count' ||
        field === 'scoring.v2.ttft_circuit_break_min_span_seconds' ||
        field === 'scoring.v2.ttft_circuit_break_confirm_ticks' ||
        field === 'scoring.v2.ttft_circuit_break_max_group_disable_pct' ||
        field === 'scoring.v2.ttft_circuit_break_minutes' ||
        field === 'scoring.v2.explore_duration_minutes' ||
        field === 'scoring.v2.explore_cooldown_minutes' ||
        field === 'scoring.v2.explore_min_samples'
      ) {
        var v2IKey = field.split('.')[2];
        if (!settings.draft.scoring.v2) {
          settings.draft.scoring.v2 = JSON.parse(JSON.stringify(DEFAULT_SCORING_CONFIG.v2));
        }
        settings.draft.scoring.v2[v2IKey] = target.value === '' ? NaN : parseInt(target.value, 10);
        settings.draft.scoring.preset = 'custom';
        scheduleCurvePreview();
      } else if (field === 'scoring.scheduling.pinned_account_ids') {
        settings.pinnedInputText = target.value;
        settings.draft.scoring.scheduling.pinned_account_ids = parsePinnedIds(target.value);
      }

      updateSettingsLiveFeedbackInPlace();
    }

    function syncCurveBoundsDependencies(sc) {
      var pMin = sc.curve.priority_min;
      var pMax = sc.curve.priority_max;
      if (!isNaN(pMin) && !isNaN(pMax) && pMin < pMax) {
        if (sc.anti_starvation.demoted_priority_threshold < pMin) sc.anti_starvation.demoted_priority_threshold = pMin;
        if (sc.anti_starvation.demoted_priority_threshold > pMax) sc.anti_starvation.demoted_priority_threshold = pMax;
        if (Array.isArray(sc.curve.head_tiers)) {
          for (var i = 0; i < sc.curve.head_tiers.length; i++) {
            if (sc.curve.head_tiers[i].priority < pMin) sc.curve.head_tiers[i].priority = pMin;
            if (sc.curve.head_tiers[i].priority > pMax) sc.curve.head_tiers[i].priority = pMax;
          }
        }
      }
    }

    function onSettingsPanelClick(e) {
      var target = e.target;
      if (!target || typeof target.closest !== 'function') return;

      var finBtn = target.closest('[data-fin-act]');
      if (finBtn) { finSettingsClick(finBtn); return; }
      var wi=target.closest('[data-s2p-wi]');
      if(wi){wiClick(wi);return;}
      var winBtn = target.closest('[data-s2p-sp-win]');
      if (winBtn) {
        var w = winBtn.getAttribute('data-s2p-sp-win');
        if (w && WINDOWS.indexOf(w) !== -1) {
          settings.draft.default_window = w;
          settings.dirty = true;
          var group = settings.panelEl.querySelectorAll('[data-s2p-sp-win]');
          for (var i = 0; i < group.length; i++) {
            group[i].classList.toggle('s2p-aq-active', group[i].getAttribute('data-s2p-sp-win') === w);
          }
          updateSettingsLiveFeedbackInPlace();
        }
        return;
      }

      var presetBtn = target.closest('[data-s2p-sp-refresh-preset]');
      if (presetBtn) {
        var val = parseInt(presetBtn.getAttribute('data-s2p-sp-refresh-preset'), 10);
        if (!isNaN(val)) {
          settings.draft.auto_refresh_seconds = val;
          settings.dirty = true;
          var inputEl = settings.panelEl.querySelector('[data-s2p-sp-field="auto_refresh_seconds"]');
          if (inputEl) inputEl.value = String(val);
          updateSettingsLiveFeedbackInPlace();
        }
        return;
      }

      if (target.closest('[data-s2p-sp-diag-refresh]')) {
        refreshSettingsDiagnosticsOnly();
        return;
      }

      if (target.closest('[data-s2p-sp-goto-accounts]')) {
        navigateToRoute(HOST_DOM.routes.accounts, '');
        return;
      }

      if (target.closest('[data-s2p-sp-disable-start]')) {
        settings.confirmDisable = true;
        var slot = settings.panelEl.querySelector('[data-s2p-sp-danger-slot="1"]');
        if (slot) slot.innerHTML = renderDisableControlHtml();
        return;
      }

      if (target.closest('[data-s2p-sp-disable-cancel]')) {
        settings.confirmDisable = false;
        var slotCancel = settings.panelEl.querySelector('[data-s2p-sp-danger-slot="1"]');
        if (slotCancel) slotCancel.innerHTML = renderDisableControlHtml();
        return;
      }

      if (target.closest('[data-s2p-sp-disable-confirm]')) {
        disablePluginFromSettings();
        return;
      }

      var algVerBtn = target.closest('[data-s2p-sp-alg-ver]');
      if (algVerBtn) {
        var av = algVerBtn.getAttribute('data-s2p-sp-alg-ver');
        if (av === 'v1' || av === 'v2') {
          settings.draft.scoring.algorithm_version = av;
          settings.dirty = true;
          settings.statusText = av === 'v2'
            ? '已切换至 Engine v2 分组离散调度引擎，点击「保存插件配置」生效'
            : '已切换至 Engine v1 兼容曲线回滚模式，点击「保存插件配置」生效';
          settings.statusType = 'warn';
          renderSettingsPanel();
          fetchCurvePreviewNow();
        }
        return;
      }

      var modeBtn = target.closest('[data-s2p-sp-sched-mode]');
      if (modeBtn) {
        var sm = modeBtn.getAttribute('data-s2p-sp-sched-mode');
        if (sm === 'dry_run' || sm === 'auto') {
          settings.draft.scoring.scheduling.mode = sm;
          scheduleCurvePreview();
          settings.dirty = true;
          renderSettingsPanel();
        }
        return;
      }

      var dimPresetBtn = target.closest('[data-s2p-sp-dim-preset]');
      if (dimPresetBtn) {
        var dpk = dimPresetBtn.getAttribute('data-s2p-sp-dim-preset');
        for (var dpi = 0; dpi < DIMENSION_PRESETS.length; dpi++) {
          if (DIMENSION_PRESETS[dpi].key === dpk) {
            var dp = DIMENSION_PRESETS[dpi];
            settings.draft.scoring.dimensions = Object.assign({}, dp.dims);
            settings.draft.scoring.latency.allow_duration_fallback = dp.allow_duration_fallback;
            settings.dirty = true;
            settings.statusText = '已切换维度场景「' + dp.title + '」，点击「保存插件配置」生效';
            settings.statusType = 'warn';
            renderSettingsPanel();
            scheduleCurvePreview();
            break;
          }
        }
        return;
      }

      var missingPolBtn = target.closest('[data-s2p-sp-missing-policy]');
      if (missingPolBtn) {
        var mp = missingPolBtn.getAttribute('data-s2p-sp-missing-policy');
        if (mp === 'hold_priority' || mp === 'fallback_prior') {
          settings.draft.scoring.scheduling.missing_active_data_policy = mp;
          settings.dirty = true;
          settings.statusType = 'warn';
          renderSettingsPanel();
          scheduleCurvePreview();
        }
        return;
      }

      var cachePresetBtn = target.closest('[data-s2p-sp-cache-preset]');
      if (cachePresetBtn) {
        var cpKey = cachePresetBtn.getAttribute('data-s2p-sp-cache-preset');
        for (var cpi = 0; cpi < CACHE_RATE_SCENE_PRESETS.length; cpi++) {
          if (CACHE_RATE_SCENE_PRESETS[cpi].key === cpKey) {
            var preset = CACHE_RATE_SCENE_PRESETS[cpi];
            settings.draft.scoring.cache_rate = {
              good_pct: preset.good_pct,
              warn_pct: preset.warn_pct,
              min_input_tokens: preset.min_input_tokens,
              min_requests: preset.min_requests
            };
            settings.dirty = true;
            settings.statusText = '已切换缓存场景「' + preset.label + '」，点击「保存插件配置」生效';
            settings.statusType = 'warn';
            renderSettingsPanel();
            scheduleCurvePreview();
            break;
          }
        }
        return;
      }

      var curvePresetBtn = target.closest('[data-s2p-sp-preset]');
      if (curvePresetBtn) {
        var pk = curvePresetBtn.getAttribute('data-s2p-sp-preset');
        if (pk && SCORING_PRESETS[pk]) {
          SCORING_PRESETS[pk].apply(settings.draft.scoring);
          syncCurveBoundsDependencies(settings.draft.scoring);
          settings.dirty = true;
          settings.statusText = '已应用预设「' + SCORING_PRESETS[pk].title + '」，点击「保存插件配置」生效';
          settings.statusType = 'warn';
          renderSettingsPanel();
          fetchCurvePreviewNow();
        }
        return;
      }

      if (target.closest('[data-s2p-sp-reset]')) {
        var version=settings.draft.config_version;
        settings.draft = cloneDefaultConfig(); settings.draft.config_version=version;settings.draft.scoring.group_policies={};
        settings.pinnedInputText = '';
        settings.dirty = true;
        settings.statusText = '已填充默认值，点击「保存插件配置」生效';
        settings.statusType = 'warn';
        renderSettingsPanel();
        fetchCurvePreviewNow();
        return;
      }

      if (target.closest('[data-s2p-sp-admin-key-toggle]')) {
        settings.adminKeyVisible = !settings.adminKeyVisible;
        var akInput = settings.panelEl && settings.panelEl.querySelector('[data-s2p-sp-admin-key-input="1"]');
        var akToggle = settings.panelEl && settings.panelEl.querySelector('[data-s2p-sp-admin-key-toggle="1"]');
        if (akInput) akInput.type = settings.adminKeyVisible ? 'text' : 'password';
        if (akToggle) akToggle.textContent = settings.adminKeyVisible ? '隐藏' : '显示';
        return;
      }

      if (target.closest('[data-s2p-sp-admin-key-save]')) {
        saveAdminKeyFromSettings();
        return;
      }

      if (target.closest('[data-s2p-sp-admin-key-clear]')) {
        clearAdminKeyFromSettings();
        return;
      }

      // Card 5: Alerting interactive actions
      if (target.closest('[data-s2p-alert-open-history]')) {
        navigateToRoute(HOST_DOM.routes.accounts, '');
        pendingAutoOpenAlertsTab = true;
        return;
      }
      if (target.closest('[data-s2p-alert-reload]')) {
        loadAlertConfig(false);
        return;
      }
      var muteBtn = target.closest('[data-s2p-alert-mute]');
      if (muteBtn) {
        var mins = parseInt(muteBtn.getAttribute('data-s2p-alert-mute'), 10);
        if (mins > 0) setAlertMuteMinutes(mins);
        return;
      }
      if (target.closest('[data-s2p-alert-unmute]')) {
        setAlertMuteMinutes(0);
        return;
      }
      var addChBtn = target.closest('[data-s2p-alert-add-ch]');
      if (addChBtn && !addChBtn.disabled) {
        var preset = addChBtn.getAttribute('data-s2p-alert-add-ch');
        openAlertChannelModal('create', '', preset === '1' ? 'feishu' : preset, addChBtn);
        return;
      }
      var editChBtn = target.closest('[data-s2p-alert-ch-edit]');
      if (editChBtn) {
        openAlertChannelModal('edit', editChBtn.getAttribute('data-s2p-alert-ch-edit'), '', editChBtn);
        return;
      }
      var testChBtn = target.closest('[data-s2p-alert-ch-test]');
      if (testChBtn && !testChBtn.disabled) {
        testAlertChannelFromCard(testChBtn.getAttribute('data-s2p-alert-ch-test'));
        return;
      }
      var dismissTestBtn = target.closest('[data-s2p-alert-dismiss-test]');
      if (dismissTestBtn) {
        var dtId = dismissTestBtn.getAttribute('data-s2p-alert-dismiss-test');
        if (dtId) delete alerts.testResults[dtId];
        renderSettingsPanel();
        return;
      }
      var delStartBtn = target.closest('[data-s2p-alert-ch-del]');
      if (delStartBtn) {
        var delId = delStartBtn.getAttribute('data-s2p-alert-ch-del');
        alerts.confirmDeleteId = alerts.confirmDeleteId === delId ? '' : delId;
        renderSettingsPanel();
        return;
      }
      if (target.closest('[data-s2p-alert-del-cancel]')) {
        alerts.confirmDeleteId = '';
        renderSettingsPanel();
        return;
      }
      var delConfirmBtn = target.closest('[data-s2p-alert-del-confirm]');
      if (delConfirmBtn && !delConfirmBtn.disabled) {
        deleteAlertChannel(delConfirmBtn.getAttribute('data-s2p-alert-del-confirm'));
        return;
      }
      var cdPresetBtn = target.closest('[data-s2p-alert-cd-preset]');
      if (cdPresetBtn) {
        var cdVal = parseInt(cdPresetBtn.getAttribute('data-s2p-alert-cd-preset'), 10);
        if (cdVal >= 5) {
          alerts.policyDraft.cooldown_minutes = cdVal;
          alerts.policyDirty = true;
          alerts.policyStatusType = 'warn';
          var cdInput = settings.panelEl && settings.panelEl.querySelector('[data-s2p-alert-policy="cooldown_minutes"]');
          if (cdInput) cdInput.value = String(cdVal);
          updateAlertPolicyFooterInPlace();
        }
        return;
      }
      if (target.closest('[data-s2p-alert-policy-save]')) {
        saveAlertPolicy();
        return;
      }

      if (target.closest('[data-s2p-sp-save]')) {
        if (alerts.policyDirty && !validateAlertPolicyDraft(alerts.policyDraft)) {
          saveAlertPolicy();
        }
        saveSettingsPanelConfig();
      }
    }

    function saveAdminKeyFromSettings() {
      var rawKey = String(settings.adminKeyInput || '').trim();
      if (!rawKey || settings.adminKeySaving || settings.adminKeyClearing) return;
      settings.adminKeySaving = true;
      settings.adminKeyMsg = '正在向 Sub2API 校验并保存 Admin API Key...';
      settings.adminKeyMsgType = 'muted';
      renderSettingsPanel();

      apiFetch('/scheduling/admin-key', {
        method: 'PUT',
        body: { api_key: rawKey, verify: true }
      }).then(function (res) {
        if (!settings.mounted) return;
        settings.adminKeySaving = false;
        settings.adminKeyInput = '';
        settings.adminKeyVisible = false;
        if (res && typeof res === 'object') {
          settings.adminKey = {
            configured: !!res.configured,
            source: res.source || 'ui',
            masked_key: res.masked_key || '',
            ui_configured: !!res.ui_configured,
            env_configured: !!res.env_configured,
            auto_apply_ready: !!res.auto_apply_ready
          };
          settings.autoApplyReady = !!res.auto_apply_ready;
        }
        var curMode = settings.draft && settings.draft.scoring && settings.draft.scoring.scheduling && settings.draft.scoring.scheduling.mode;
        settings.adminKeyMsg = curMode === 'auto'
          ? '✓ 校验通过并已保存，后台自动回填凭据已生效'
          : '✓ 校验通过并已保存（切至「后台自动同步 (auto)」并点击下方「保存插件配置」即可开启定时回填）';
        settings.adminKeyMsgType = 'ok';
        renderSettingsPanel();
      }).catch(function (err) {
        if (!settings.mounted) return;
        if (err && err.code === 404) return;
        settings.adminKeySaving = false;
        settings.adminKeyMsg = '校验保存失败：' + ((err && err.message) || '网络异常');
        settings.adminKeyMsgType = 'err';
        renderSettingsPanel();
      });
    }

    function clearAdminKeyFromSettings() {
      if (settings.adminKeySaving || settings.adminKeyClearing) return;
      settings.adminKeyClearing = true;
      settings.adminKeyMsg = '正在清除页面保存的 Admin API Key...';
      settings.adminKeyMsgType = 'muted';
      renderSettingsPanel();

      apiFetch('/scheduling/admin-key', {
        method: 'DELETE'
      }).then(function (res) {
        if (!settings.mounted) return;
        settings.adminKeyClearing = false;
        if (res && typeof res === 'object') {
          settings.adminKey = {
            configured: !!res.configured,
            source: res.source || 'none',
            masked_key: res.masked_key || '',
            ui_configured: !!res.ui_configured,
            env_configured: !!res.env_configured,
            auto_apply_ready: !!res.auto_apply_ready
          };
          settings.autoApplyReady = !!res.auto_apply_ready;
        }
        settings.adminKeyMsg = settings.adminKey.env_configured
          ? '已清除页面保存的 Key（当前回退使用环境变量 SUB2API_ADMIN_API_KEY）'
          : '已清除页面保存的 Admin API Key';
        settings.adminKeyMsgType = 'ok';
        renderSettingsPanel();
      }).catch(function (err) {
        if (!settings.mounted) return;
        if (err && err.code === 404) return;
        settings.adminKeyClearing = false;
        settings.adminKeyMsg = '清除失败：' + ((err && err.message) || '网络异常');
        settings.adminKeyMsgType = 'err';
        renderSettingsPanel();
      });
    }

    function saveSettingsPanelConfig(reviewed,ack,reason,problem,finish) {
      var err = validateConfigPayload(settings.draft);
      if (err) {
        updateSettingsLiveFeedbackInPlace();
        return;
      }
      if(!reviewed&&settings.draft.config_version){wiSubmit(settings);return;}
      var payload = mergeConfig(settings.draft);
      withExpectedVersion(payload, settings.draft.config_version);
      payload.enforce_what_if_gate=true;
      payload.high_risk_ack=!!ack;
      payload.change_reason=reason||'';
      payload.scoring.group_policies=payload.scoring.group_policies||{};
      settings.saving = true;
      settings.statusText = '正在保存配置...';
      settings.statusType = 'muted';
      renderSettingsPanel();

      apiFetch('/config', {
        method: 'PUT',
        body: payload
      }).then(function (saved) {
        if (!settings.mounted) return;
        if(finish)finish();settings.conflict=null;
        settings.saving = false;
        state.config = mergeConfig(saved || payload);
        applyThresholdsFromConfig(state.config);
        settings.draft = mergeConfig(saved || payload);
        settings.pinnedInputText = formatPinnedIds(settings.draft.scoring && settings.draft.scoring.scheduling && settings.draft.scoring.scheduling.pinned_account_ids);
        settings.dirty = false;
        settings.autoApplyReady = !!(
          state.config.scoring &&
          state.config.scoring.enabled &&
          state.config.scoring.scheduling &&
          state.config.scoring.scheduling.mode === 'auto' &&
          settings.adminKey &&
          settings.adminKey.configured
        );
        settings.statusText = '✓ 已保存，账号管理页缓存已即时刷新';
        settings.statusType = 'ok';
        writeStorage(STORAGE_KEY_WINDOW, state.config.default_window);
        writeStorage(STORAGE_KEY_FAILOVER, state.config.include_recovered_failovers ? 'true' : 'false');
        state.metricsCache.clear();
        invalidateSchedCachesAndRefresh();
        renderSettingsPanel();
        fetchCurvePreviewNow();
      }).catch(function (saveErr) {
        if (!settings.mounted) return;
        if (problem) {
          settings.saving = false;
          settings.statusText = '';
          renderSettingsPanel();
          problem(saveErr);
          return;
        }
        if (saveErr && saveErr.code === 404) return;
        settings.saving = false;
        settings.statusText = '保存失败：' + ((saveErr && saveErr.message) || '网络异常');
        settings.statusType = 'err';
        renderSettingsPanel();
      });
    }

    function disablePluginFromSettings() {
      if (settings.disabling) return;
      settings.disabling = true;
      var slot = settings.panelEl && settings.panelEl.querySelector('[data-s2p-sp-danger-slot="1"]');
      if (slot) slot.innerHTML = renderDisableControlHtml();

      apiFetchRaw('/api/plugins/' + PLUGIN_ID + '/disable', {
        method: 'POST',
        ignore404: true
      }).then(function () {
        handlePluginDisabledExit('manual');
      }).catch(function (err) {
        if (!settings.mounted) return;
        settings.disabling = false;
        settings.confirmDisable = false;
        settings.statusText = '停用插件失败：' + ((err && err.message) || '网络异常');
        settings.statusType = 'err';
        renderSettingsPanel();
      });
    }

    function isOwnPluginNode(node) {
      return !!(node && node.nodeType === 1 && node.getAttribute && node.getAttribute('data-s2p-plugin') === PLUGIN_ID);
    }

    function hasNativeMutation(mutations) {
      for (var i = 0; i < mutations.length; i++) {
        var m = mutations[i];
        var tgt = m.target;
        if (tgt && tgt.closest && (
          tgt.closest('#s2p-aq-portal') ||
          tgt.closest('#settings-panel-account-quality') ||
          tgt.closest('[data-s2p-plugin="' + PLUGIN_ID + '"]')
        )) {
          continue;
        }
        if (m.type === 'childList') {
          var hasNativeNode = false;
          for (var a = 0; a < m.addedNodes.length; a++) {
            if (!isOwnPluginNode(m.addedNodes[a])) {
              hasNativeNode = true;
              break;
            }
          }
          if (!hasNativeNode) {
            for (var r = 0; r < m.removedNodes.length; r++) {
              if (!isOwnPluginNode(m.removedNodes[r])) {
                hasNativeNode = true;
                break;
              }
            }
          }
          if (!hasNativeNode) continue;
        }
        return true;
      }
      return false;
    }

    function mountSettings() {
      if (settings.mounted) return;
      settings.mounted = true;
      ensureStylesheet();
      window.addEventListener('hashchange', onSettingsHashChange);

      settings.observer = new MutationObserver(function (mutations) {
        if (hasNativeMutation(mutations)) scheduleSettingsSync();
      });
      settings.observer.observe(document.body, { childList: true, subtree: true });
      syncSettingsDOM();
    }

    function unmountSettings() {
      if (settings.mounted) clearJumpFlash();
      if (!settings.mounted && !settings.panelEl && !settings.tabBtnEl) return;
      settings.mounted = false;

      if (settings.observer) {
        settings.observer.disconnect();
        settings.observer = null;
      }
      if (settings.rafId) {
        window.cancelAnimationFrame(settings.rafId);
        settings.rafId = null;
      }
      if (settings.abortController) {
        try { settings.abortController.abort(); } catch (_) {}
        settings.abortController = null;
      }
      settings.diagnosticsReqSeq += 1;
      if (settings.diagnosticsAbortController) {
        try { settings.diagnosticsAbortController.abort(); } catch (_) {}
        settings.diagnosticsAbortController = null;
      }
      settings.diagnosticsLoading = false;
      settings.diagnostics = null;
      settings.diagnosticsError = null;
      settings.diagnosticsUpdatedAt = 0;
      if (settings.curveTimer) {
        window.clearTimeout(settings.curveTimer);
        settings.curveTimer = null;
      }
      if (settings.curveAbortController) {
        try { settings.curveAbortController.abort(); } catch (_) {}
        settings.curveAbortController = null;
      }
      closeAlertChannelModal(true);
      if (alerts.configAbortController) {
        try { alerts.configAbortController.abort(); } catch (_) {}
        alerts.configAbortController = null;
      }
      stopAlertTimers();
      resetAlertTransientState();
      window.removeEventListener('hashchange', onSettingsHashChange);

      if (settings.tabsEl) {
        settings.tabsEl.removeEventListener('click', onSettingsTabsClick);
      }

      deactivateSettingsTab(true);

      if (settings.tabBtnEl) {
        settings.tabBtnEl.remove();
        settings.tabBtnEl = null;
      }
      if (settings.panelEl) {
        settings.panelEl.remove();
        settings.panelEl = null;
      }

      // Guarantee zero residual classes on native Settings DOM
      var overrideTabs = document.querySelectorAll('.s2p-aq-tab-override');
      for (var a = 0; a < overrideTabs.length; a++) {
        overrideTabs[a].classList.remove('s2p-aq-tab-override');
      }
      var hiddenNative = document.querySelectorAll('.s2p-aq-native-hidden');
      for (var b = 0; b < hiddenNative.length; b++) {
        hiddenNative[b].classList.remove('s2p-aq-native-hidden');
      }

      settings.formEl = null;
      settings.tabsEl = null;
      settings.loading = false;
      settings.saving = false;
      settings.disabling = false;
      settings.confirmDisable = false;
      settings.dirty = false;
    }

    /* -------------------- Lifecycle: mount(ctx) & unmount() -------------------- */

    function mountAccounts() {
      if (state.mounted) return;
      state.mounted = true;
      state.authPaused = false;
      state.lastError = null;
      state.backoffActive = false;

      ensureStylesheet();

      document.addEventListener('click', onDocumentClick, true);
      document.addEventListener('mouseover', onDocumentMouseOver, true);
      document.addEventListener('mouseout', onDocumentMouseOut, true);
      document.addEventListener('keydown', onDocumentKeyDown);
      document.addEventListener('visibilitychange', onVisibilityChange);
      window.addEventListener('resize', onWindowResize);

      state.observer = new MutationObserver(function (mutations) {
        // Ignore mutations inside any plugin-owned DOM subtree (portal, toolbar, injected cells)
        // AND ignore pure additions/removals of our own injected plugin nodes on host containers.
        if (hasNativeMutation(mutations)) scheduleSync();
      });
      state.observer.observe(document.body, { childList: true, subtree: true });

      syncDOM();
      loadInitialConfig();
      if (pendingAutoOpenAlertsTab) {
        pendingAutoOpenAlertsTab = false;
        window.setTimeout(function () {
          if (state.mounted) openSchedPanel('alerts');
        }, 50);
      }
    }

    function mount(ctx) {
      document.addEventListener('keydown',wiKey,true);
      var route = (ctx && ctx.route) ? ctx.route : window.location.pathname;
      if (matchRouteKey(route, [HOST_DOM.routes.settings])) {
        mountSettings();
      } else {
        mountAccounts();
      }
    }

    function unmount(opts) {
      document.removeEventListener('keydown',wiKey,true);
      gateClose();slaClose();wiStop(settings);settings.busy=false;settings.conflict=null;settings.wiData=null;settings.wiPending=false;settings.wiError='';
      var preserveSettingsNav = !!(opts && opts.isRouteTransition && opts.nextRoute === HOST_DOM.routes.settings);
      var preserveAccountsNav = !!(opts && opts.isRouteTransition && opts.nextRoute === HOST_DOM.routes.accounts);
      if (!preserveSettingsNav && !preserveAccountsNav) {
        clearPendingNavigation();
      }
      unmountSettings();
      closeAlertChannelModal(true);
      stopAlertTimers();
      resetAlertTransientState();
      alerts.histReqSeq += 1;
      if (alerts.histAbortController) {
        try { alerts.histAbortController.abort(); } catch (_) {}
        alerts.histAbortController = null;
      }
      if (alerts.configAbortController) {
        try { alerts.configAbortController.abort(); } catch (_) {}
        alerts.configAbortController = null;
      }
      alerts.histLoading = false;
      alerts.histLoadingMore = false;
      alerts.histData = null;
      alerts.histError = null;
      alerts.histExpanded = Object.create(null);

      if (state.mounted) {
        state.mounted = false;
        closeIntervention(true);
        closeDiagnosticDrawer();
        Object.keys(sched.pinPendingIds).forEach(function (id) {
          var ctrl = sched.pinPendingIds[id].controller;
          if (ctrl) ctrl.abort();
        });
        setAuditAccount('');

        // 1. Disconnect observers
        if (state.observer) {
          state.observer.disconnect();
          state.observer = null;
        }

        // 2. Clear timers, cancel in-flight requests, detach global listeners
        if (state.rafId) {
          window.cancelAnimationFrame(state.rafId);
          state.rafId = null;
        }
        if (state.fetchTimer) {
          window.clearTimeout(state.fetchTimer);
          state.fetchTimer = null;
        }
        if (state.rowFlashTimer) {
          window.clearTimeout(state.rowFlashTimer);
          state.rowFlashTimer = null;
        }
        stopCountdownTimer();
        hideTooltip();

        if (state.configController) {
          try { state.configController.abort(); } catch (_) {}
          state.configController = null;
        }
        abortAllBatchControllers();
        state.batchBarrierSeq = 0;
        state.lastSuccessBatchSeq = 0;
        if (state.diagController) {
          try { state.diagController.abort(); } catch (_) {}
          state.diagController = null;
        }
        state.diagReqSeq += 1;
        state.diagLoading = false;
        state.diagLastFetchAt = 0;
        state.diagnostics = null;
        state.diagnosticsError = null;
        state.diagnosticsUpdatedAt = 0;
        state.diagPopoverOpen = false;
        if (state.diagPopoverEl) {
          state.diagPopoverEl.remove();
          state.diagPopoverEl = null;
        }
        if (state.detailController) {
          try { state.detailController.abort(); } catch (_) {}
          state.detailController = null;
        }
        closeRollbackModal(true);
        sched.reqSeq += 1;
        sched.auditReqSeq += 1;
        sched.applySeq += 1;
        if (sched.applyAbortController && sched.applyIsDryRun) {
          try { sched.applyAbortController.abort(); } catch (_) {}
        }
        sched.applyAbortController = null;
        sched.applyIsDryRun = false;
        sched.applying = false;
        if (sched.abortController) {
          try { sched.abortController.abort(); } catch (_) {}
          sched.abortController = null;
        }
        if (sched.auditAbortController) {
          try { sched.auditAbortController.abort(); } catch (_) {}
          sched.auditAbortController = null;
        }
        if (sched.toolbarOverviewAbortController) {
          try { sched.toolbarOverviewAbortController.abort(); } catch (_) {}
          sched.toolbarOverviewAbortController = null;
        }
        sched.toolbarOverviewSeq += 1;
        clearAuditTimers();
        clearGroupTopologyTimers();
        clearFinOpsTransientState({ removeTip: true });
        clearSchedLoadingFlags();
        sched.finView = 'accounts';
        sched.finRiskOnly = false;
        sched.finSortBy = { accounts: 'score', groups: 'gross_margin', models: 'gross_margin' };
        sched.finSortDir = { accounts: 'desc', groups: 'desc', models: 'desc' };
        sched.open = false;
        sched.el = null;
        sched.confirmApplyLive = false;
        sched.periodPreset = 'single';
        sched.periodStartDate = '';
        sched.periodEndDate = '';
        sched.dailyData = null;
        sched.periodData = null;
        sched.overviewData = null;
        sched.auditData = null;
        sched.auditError = null;
        sched.auditTrigger = 'all';
        sched.auditOnlyReal = false;
        sched.auditOnlyIssues = false;
        sched.auditExpandedRuns = Object.create(null);
        sched.auditDefaultExpandedDone = false;
        sched.auditBanner = null;
        sched.auditPausedAutoInSession = false;
        sched.auditCopiedRunId = '';
        sched.auditHighlightedRunId = '';
        sched.periodExpandedIds = Object.create(null);
        sched.dailySearch = '';
        sched.overviewSearch = '';
        sched.groupTopologyCollapsed = false;
        sched.groupTopologyOnlyAbnormal = false;
        sched.groupTopologyShowAllHealthy = false;
        sched.overviewGroupFilter = null;
        sched.pinPendingIds = Object.create(null);
        sched.pendingScrollToTopology = false;

        document.removeEventListener('click', onDocumentClick, true);
        document.removeEventListener('mouseover', onDocumentMouseOver, true);
        document.removeEventListener('mouseout', onDocumentMouseOut, true);
        document.removeEventListener('keydown', onDocumentKeyDown);
        document.removeEventListener('visibilitychange', onVisibilityChange);
        window.removeEventListener('resize', onWindowResize);
      }

      // 3. Remove ALL DOM nodes carrying data-s2p-plugin="account-quality"
      var nodes = document.querySelectorAll('[data-s2p-plugin="' + PLUGIN_ID + '"]');
      for (var i = 0; i < nodes.length; i++) {
        nodes[i].remove();
      }
      state.toolbarEl = null;
      state.portalEl = null;
      state.tooltipEl = null;
      state.popoverEl = null;
      state.drawerEl = null;
      state.modalEl = null;
      state.styleLinkEl = null;

      // 4. Strip s2p-aq-* classes & render keys from native rows / cards / settings
      var styledNodes = document.querySelectorAll('.s2p-aq-row-unhealthy, .s2p-aq-row-dimmed, .s2p-aq-row-flash, .s2p-aq-card-dimmed, .s2p-aq-tab-override, .s2p-aq-native-hidden, [data-s2p-render-key]');
      for (var j = 0; j < styledNodes.length; j++) {
        styledNodes[j].classList.remove('s2p-aq-row-unhealthy', 's2p-aq-row-dimmed', 's2p-aq-row-flash', 's2p-aq-card-dimmed', 's2p-aq-tab-override', 's2p-aq-native-hidden');
        styledNodes[j].removeAttribute('data-s2p-render-key');
      }

      // 5. Restore all modified colspans on virtual scroll & empty-state rows
      var spanTds = document.querySelectorAll('td[data-s2p-orig-colspan]');
      for (var k = 0; k < spanTds.length; k++) {
        var orig = spanTds[k].getAttribute('data-s2p-orig-colspan');
        if (orig) spanTds[k].setAttribute('colspan', orig);
        spanTds[k].removeAttribute('data-s2p-orig-colspan');
      }

      // Reset transient runtime state
      state.popoverOpen = false;
      state.popoverCacheOrder = 'asc';
      state.popoverTpsOrder = 'asc';
      state.batchThresholds = null;
      state.drawerAccountId = null;
      state.drawerData = null;
      state.modalOpen = false;
      state.focusGrade = null;
      state.visibleIds = [];
      state.metricsCache.clear();
      state.failedIds.clear();
      state.inFlightIds.clear();
      state.accountNames.clear();
      state.isFetching = false;
      state.lastSummaryKey = '';
    }

    return {
      id: PLUGIN_ID,
      routes: MOUNT_ROUTES,
      mount: mount,
      unmount: unmount
    };
  }

  /* ========================================================================
     3. Global Runtime Registry: window.__SUB2API_PLUGINS__ (v1.0)
     ======================================================================== */

  function matchRouteKey(pathname, routes) {
    var cleanPath = (pathname || '/').replace(/\/+$/, '') || '/';
    for (var i = 0; i < routes.length; i++) {
      var target = String(routes[i] || '').replace(/\/+$/, '') || '/';
      if (cleanPath === target || cleanPath.indexOf(target + '/') === 0) {
        return target;
      }
    }
    return null;
  }

  function initGlobalRuntime() {
    if (window.__SUB2API_PLUGINS__ && window.__SUB2API_PLUGINS__.version === '1.0') {
      return window.__SUB2API_PLUGINS__;
    }

    var registry = Object.create(null);
    var mountedRouteMap = Object.create(null);
    var lastPathname = window.location.pathname;
    var routeCheckTimer = null;

    function syncRoutes() {
      var pathname = window.location.pathname;
      lastPathname = pathname;
      var ids = Object.keys(registry);
      for (var i = 0; i < ids.length; i++) {
        var id = ids[i];
        var plugin = registry[id];
        if (!plugin) continue;
        var matchedRoute = matchRouteKey(pathname, plugin.routes || []);
        var prevRoute = mountedRouteMap[id] || null;
        if (matchedRoute !== prevRoute) {
          if (prevRoute) {
            mountedRouteMap[id] = null;
            try {
              plugin.unmount({ isRouteTransition: true, nextRoute: matchedRoute });
            } catch (_) {}
          }
          if (matchedRoute) {
            mountedRouteMap[id] = matchedRoute;
            try {
              plugin.mount({ route: pathname, rootEl: document.body });
            } catch (_) {
              mountedRouteMap[id] = null;
            }
          }
        }
      }
    }

    function ensureHistoryWatch() {
      if (window.__SUB2API_PLUGINS_WATCHED__) return;
      window.__SUB2API_PLUGINS_WATCHED__ = true;

      var wrapHistory = function (method) {
        var orig = window.history[method];
        if (typeof orig !== 'function') return;
        window.history[method] = function () {
          var res = orig.apply(this, arguments);
          window.setTimeout(syncRoutes, 0);
          return res;
        };
      };
      wrapHistory('pushState');
      wrapHistory('replaceState');
      window.addEventListener('popstate', syncRoutes);
      window.addEventListener('hashchange', syncRoutes);
    }

    function ensureRoutePoller() {
      if (routeCheckTimer) return;
      routeCheckTimer = window.setInterval(function () {
        if (Object.keys(registry).length === 0) {
          window.clearInterval(routeCheckTimer);
          routeCheckTimer = null;
          return;
        }
        if (window.location.pathname !== lastPathname) {
          syncRoutes();
        }
      }, 500);
    }

    ensureHistoryWatch();

    var runtime = {
      version: '1.0',
      register: function (plugin) {
        if (!plugin || !plugin.id) return;
        disabledExitHandled = false;
        if (registry[plugin.id]) {
          runtime.unmount(plugin.id);
        }
        registry[plugin.id] = plugin;
        ensureRoutePoller();
        if (document.readyState === 'loading') {
          document.addEventListener('DOMContentLoaded', syncRoutes, { once: true });
        } else {
          syncRoutes();
        }
      },
      unmount: function (pluginId) {
        var plugin = registry[pluginId];
        if (plugin) {
          delete registry[pluginId];
          delete mountedRouteMap[pluginId];
          try {
            plugin.unmount();
          } catch (_) {}
        }
        if (Object.keys(registry).length === 0 && routeCheckTimer) {
          window.clearInterval(routeCheckTimer);
          routeCheckTimer = null;
        }
      },
      unmountAll: function () {
        var ids = Object.keys(registry);
        for (var i = 0; i < ids.length; i++) {
          runtime.unmount(ids[i]);
        }
        clearPluginDisabledNotice();
        disabledExitHandled = false;
      }
    };

    window.__SUB2API_PLUGINS__ = runtime;
    return runtime;
  }

  var runtime = initGlobalRuntime();
  runtime.register(createAccountQualityPlugin());
})();
