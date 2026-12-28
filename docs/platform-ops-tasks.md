# 三平台运营任务（platform-ops）

> 适用于二开新增的三个源码集成平台：**WorkBuddy**（腾讯 CodeBuddy）、**Qoder**（阿里）、**Trae**。
> 移植自 workbuddy2api-panel / qoder2api-hub / trae-workbuddy-switch 的定时运营能力。

## 架构

- 共享基建：`backend/internal/service/platform_ops.go`
  - `PlatformOpsTask{ID, Platform, Name, Hours, Interval, RunOne, IncludeDisabled}` 任务描述
  - `RunPlatformOpsTask`：账号级互斥锁 + `extra["ops_state"][taskID]` 状态记录（LastRun/LastOK/LastErr/Streak/Retries/NextRun）+ 当日失败退避（10min→30min，最多 2 次，跨日重置）
  - `nextDailyFire(now, hours, loc)`：每日定点计算（移植自 workbuddy2api-panel scheduler），时区默认 Asia/Shanghai，账号 `extra["ops_timezone"]`（IANA 名）可覆盖
  - 按账号分钟打散（`latestAccountDailySlot` / `traeOpsTaskDue` 账号参数，2026-12-26 起）：Hours 定点任务的实际触发点在 `HH:00 + sha256(taskID|accountID|日期|hour) % (spread+1)` 分钟处确定性偏移（默认 `spread=30` 分钟，即整点后 0~30 分钟内按账号分散触发，同日同账号重启不变），避免多账号整点齐发上游签到/额度接口；`NextRun` 失败退避顺延优先级不变，手动触发不受影响。env `PLATFORM_OPS_JITTER_MINUTES` 可调整窗口分钟数（上限 60），设 `0` 或负值恢复整点触发（无稳定账号 ID 时亦回退整点）。
  - `PlatformOpsRunner` 注册表：各平台 OpsService 构造时自注册
- 每平台一个 OpsService（`<platform>_ops_service.go`），克隆 CNProviderBalanceCheckService 的 Start/Stop/runOnce + ticker 骨架（tick 1min，按定点/NextRun 判定到期）。**当前构造即启动，无配置开关**（已知遗留）。
- 通用 HTTP 端点（`handler/admin/platform_ops_handler.go`，无需为任务写路由）：
  - `GET  /api/v1/admin/platform-ops/tasks` — 全平台任务目录
  - `GET  /api/v1/admin/platform-ops/accounts/:id` — 单账号全部任务描述 + 最近状态
  - `POST /api/v1/admin/platform-ops/accounts/:id/tasks/:task` — 手动执行（业务失败返回 `{done:false, error}`，状态已落库）

## 任务清单（时刻为账号时区）

### WorkBuddy（`workbuddy_ops_service.go`，10 项）

| 任务 ID | 名称 | 时刻 | 说明 |
|---|---|---|---|
| session | 会话上报/心跳 | 默认每分钟评估 | 首次上报会话，后续按上游返回间隔心跳；普通 401 走协调刷新、明确吊销停止心跳；退避见下文 |
| checkin | 每日签到 | 09, 21 | DailyCheckin（幂等）；成功后刷新余额（解冻 `wb_no_credit` 罚停） |
| travel | 猫猫旅行 | 09, 21 | 派出 + 领奖闭环 |
| activity | 活跃上报 | 10 | ReportChatActivity |
| keepalive | token 到期检查 | 22 | 只在接近过期时协调刷新；不再每天强制轮换、不清除 RT 拒绝退避 |
| blackcat | 夜猫子 | 23 | 仅夜间窗口内执行 |
| growth | 成长任务 | 01 | 一键完成（内置 chat_5/first_buddy/black_cat 动作；其余 14 个桌面事件类任务未移植，pkg 层留 ReportChatActivity 扩展通道）；企业账号跳过 |
| growth_sweep | 成长任务补领 | 4h 间隔 | 扫描已完成但未领奖的任务 |
| compensation | 补偿检查领取 | 6h 间隔 | 先查状态，待领才领 |
| balance | 余额刷新 | 30min 间隔 | → `extra["wb_quota"]`（remain/total/expiring_at） |

#### WorkBuddy 会话生命周期（2026-12-28）

- `session` 使用现有运营任务运行器，默认每分钟评估；仍受运行器 tick、同账号串行任务耗时和平台任务禁用/间隔配置影响，不是硬实时定时器。
- 设备授权时生成并保存 `credentials.device_id`，会话上报沿用该 ID；旧导入账号没有该字段时使用按 realm/uid 稳定派生的 ID。不会采集或伪造设备风控 token。
- 认证请求沿用账号代理；不会改写网关转发协议、域名与已有刷新锁/CAS 保护。
- 状态保存在 `extra.wb_session`，包含 `state`、`reported`、`last_heartbeat_at`、`next_heartbeat_at`、`interval_seconds`、`failures`、HTTP 状态码与业务 code；不记录 token、上游响应正文或请求 ID。
- 上游心跳间隔支持信封顶层与 `data` 内的 `next_heartbeat_seconds`，解析限制 10–3600 秒；本地至少间隔 60 秒。404/501 退避 30 分钟，网络/5xx 退避 1→2→4→5 分钟，遵守更长的 `Retry-After`。
- 普通 401 记录为 `unauthorized`，允许一次经过现有协调器的刷新尝试，但不清除已记录的 RT 拒绝退避；本次观察后至少等待 5 分钟。只有 HTTP 401 且结构化 `externalRevocation=true` 或明确吊销文案才记录 `revoked` 并停止当前凭据的心跳，不直接禁用账号。
- 重授权清空旧心跳状态；token/设备 ID/realm/版本变化使指纹失效，下一轮重新上报。在途旧凭据的观察不覆盖新登录的状态；状态指纹校验也会忽略并发写入的旧观察。
- 刷新端点不再将无 `invalid_token` 挑战的 HTML 401 拦截页、普通 403 权限拒绝认定为 RT 终态失效；业务 12153、明确 Bearer `invalid_token` 及非 HTML 的认证 401 继续按凭据拒绝处理。此区别仅适用于凭据刷新判定，普通心跳 401 仍不是吊销证据。
- 管理端账号运营任务可手动执行 `session` 查看结果；手动探测也尊重已记录的心跳退避。`keepalive` 只检查是否需要刷新；管理员“刷新 token”仍保留显式强刷语义。

### Qoder（`qoder_ops_service.go`，5 项）

| 任务 ID | 名称 | 时刻 | 说明 |
|---|---|---|---|
| checkin | 每日签到 | 09, 21 | 领 Credits（幂等：已领/未开放按成功）；成功后刷额度解冻 `qd_no_credit` |
| pro_welfare | Pro 福利包 | 09, 21 | eligibility → claim（无资格/已领按成功） |
| campaigns | 活动扫描 | 10 | 仅 CLAIMABLE 条目领取（幂等） |
| keepalive | token 保活 | 22 | RefreshAccountToken（PAT 账号经 personal_token 重交换）；IncludeDisabled |
| balance | 额度刷新 | 6h 间隔 | QuotaUsage + UserPlan → `extra["qd_quota"]`（remain/used/total/plan） |

### Trae（`trae_ops_service.go`，3 项）

| 任务 ID | 名称 | 时刻 | 说明 |
|---|---|---|---|
| checkin | 每日签到 | 09 | 签到状态预检 + claim |
| credits_monitor | 积分到期监控 | 10 | 临期账号写 `expiring_soon` 标记 + 日志告警 |
| usage_refresh | 积分额度刷新 | 6h 间隔 | → `extra["trae_quota"]` |

## 额度快照（extra 键）

| 平台 | extra 键 | 字段 |
|---|---|---|
| workbuddy | `wb_quota` | remain / total / expiring_at / updated_at |
| qoder | `qd_quota` | remain / used / total / plan / updated_at |
| trae | `trae_quota` | 积分与到期信息（含 `expiring_soon`） |

手动查询端点：`GET /api/v1/admin/{workbuddy|qoder|trae}/accounts/:id/quota`（查询同时落快照）。

## 今日积分消耗（二开统计）

账号列表 usage 列的三平台额度胶囊旁会显示「今日 N」——该账号当日经网关消耗的积分合计。

- **数据来源**：上游每个响应的 usage 字段（qoder 复数 `credits`、workbuddy 单数 `credit`），网关在 `RecordUsage` 时累加，与余额快照（remain/total）是不同口径：一个是**消耗**、一个是**剩余**。
- **存储**：`account_daily_credits(account_id, day, credits)`（迁移 `242_so_account_daily_credits.sql`），按 `timezone.Today()`（缺省 Asia/Shanghai）分日；账号删除级联清理。
- **下发**：经既有 `POST /api/v1/admin/accounts/today-stats/batch` 的 `WindowStats.credits` 字段（仅 qoder/workbuddy 有值；该接口有 30s 快照缓存，展示最多滞后 30s）。
- **注意**：仅统计经本网关的流量；直连上游或参考项目产生的消耗不计入。计费失败/超时的请求若未记录 usage，也不会累加（best-effort 语义）。

## 与上游同步的关系

`platform_ops.go` / `platform_ops_handler.go` / 三平台 ops 服务与 wire 接线均为纯新增文件，上游同步时无冲突面；`token_refresh_service.go`、`handler/handler.go`、`handler/wire.go`、`cmd/server/wire_gen.go`、`server/routes/admin.go` 的三平台注册行需手工合并（详见 CHANGELOG-SO.md 各批次条目）。
