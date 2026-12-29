# sub2api-so 二开变更记录

> 规则：二开变更（无论是否经 `sub2api-upstream-sync` 技能）都必须记录于本文件，新条目追加到文件末尾，每条含：日期、功能描述、改动文件/模块、是否影响与上游合并。
> 基准：`UPSTREAM-BASE`（单行完整哈希）只在完整上游同步后前移；手动移植只记本文件、不改基准（唯一例外见 10-13 收口条目）。
> 整理记录：2026-10-12 / 10-13 / 10-15 / 10-23 / 10-26 / 12-16 六次压缩，只保留功能事实、关键决策、合并冲突面与已知缺口；根因推导、逐条测试输出、逐提交哈希与逐文件清单见 git 历史（压缩前 HEAD：12-16=`25d4ad3`、10-26=`145baaa`、10-23=`82fc11f`、10-15=`f5aa70c`、10-13=`45cf4c6`）。12-16 压缩将 v0.2.20~v0.2.28 上游同步并入「同步历史」表、将 11-03~12-04 三平台移植收敛入「平台移植源同步」节，并同步刷新「当前状态」与高冲突面。

## 当前状态（2026-12-16 核实）

| 项 | 状态 |
|---|---|
| 上游基准 | `UPSTREAM-BASE`=`1579f708`（v0.2.29）；`backend/cmd/server/VERSION`=0.2.29 |
| 移植源基准 | `PORTER-BASE`：`workbuddy2api-panel` `a19c78fc`（已选择性移植至 `2ab3239b`，待续大项未结暂不推进）、`qoder2api-hub` `f0b41e46`（已选择性移植至 `7daeb2f`，待续大项未结暂不推进）、`trae-workbuddy-switch` `c985474c`（2026-12-26 推进） |
| 后端 | 代码 = v0.2.29 + 二开（三平台源码集成、composite 上游账号池 + attempt 局部平台回填、Antigravity 直接模型模式与 `retrieveUserQuotaSummary` 额度组、推理档位全量透传、OpenCode reasoning 回放收口、`models.dev` 后台 12h 异步缓存、账号/计费/网关定制）；模型能力测评已于 10-23 移除；v0.2.29 接入 GPT-6.3 Astra、API Key 忽略 default 档位计费降级、非流式断开续跑计费、按窗口选择自动重置卡；Go 1.27.5 |
| 前端 | 二开：功能入口裁剪 + UI/UX 体系重构 + 仪表盘/用量统计/账号表格增强；模型能力中心收敛为模型清单单页（无评分）；用量统计含「按 API 统计用量」与模型分布折叠；v0.2.29 同步 GPT-6.3 Astra 模型清单/Key 弹窗与 OpenAI 账号「忽略上游 default 档位降级」「自动重置卡窗口选择」表单 |
| 数据库 | 官方迁移序列终态（裁剪期 drop 的表由 `deploy/restore-upstream-schema.sql` 恢复，可重放幂等）；二开迁移命名 `NNN_so_*.sql`；上游 v0.2.23 已占用 252（`252_channel_pricing_ultrafast_multiplier.sql`），后续二开迁移从 **253** 起 |
| 验证基线 | 2026-12-16（同步 v0.2.29）后端 `go build`/`go vet` 通过，`go test -tags=unit ./...` 仅余 CLAUDE.md 记录的 8 项存量失败与时间敏感项 `TestOllamaProbeCallback_StaleLongDoesNotOverrideNewShort`（两项 composite 存量失败本次未复现）；前端 `vue-tsc`/`vue-tsc -b` + `vitest`（305 文件 / 2567 用例）+ `vite build` 全绿（本机无 pnpm，直接调用 `node_modules/.bin`） |
| 线上实例 | `sub2api:0.2.28-so-20261208`（NAS Compose `/vol2/1000/docker/sub2api/`；旧 tag 均保留作回滚点）；2026-12-16 `models.dev` 异步化尚未构建部署 |

- **功能边界**：支付永久不同步（2026-10-08 用户指示；上游 #7881 EasyPay 回调签名修复未同步，启用支付前需补）；en 语言包永久跳过；Gemini 显式缓存链路（`gemini_cached_content*.go`、`gemini_models_endpoints.go`）维持裁剪；前端已删入口的官方功能视为隐藏（后端接口与表随官方保留）。
- **运行约束**：`step_up_enabled` 禁止开启（二开无 TOTP UI）；生产 `config.yaml` 的 `totp.encryption_key` 必须保留现值（支付/备份/插件 AES 加密复用）；多副本部署不得混跑 2026-12-04 前后的三平台凭据刷新 worker（旧版无账号共锁）。
- **待办**：`GetUserUsageTrend` 的 `metric` 参数后端已同步，自研仪表盘 UI 未接入（`GatewayDashboard.vue` 仅透传 `allow-metric-toggle`）；`AccountTestService.modelMetadataRegistryAt` 现只写不读，可后续清理。

## 前端裁剪范围（同步时「本地已删」即跳过；上游命中的改动由技能标记 MISSING_IN_SO）

- 渠道管理（渠道监控保留，分组定价最小复用 `components/admin/channel/types.ts`）、支付、公告、兑换码、优惠码、订阅管理、模型广场、可用渠道页
- OAuth 登录（GitHub/Google/LinuxDo/WeChat/DingTalk/OIDC）、TOTP/Passkey/Step-up、代理/IP 管理（ProxiesView、ProxySelector）
- 语言切换（固定 zh）、KeysView IP 黑白名单、UsersView 订阅列（`include_subscriptions` 保留）、登录/注册仅邮箱密码（`aff_code` 透传保留）
- 版本徽标 `VersionBadge.vue` 永久移除「立即更新」与更新失败重试入口；保留版本提示、检查更新、更新日志和现有版本回退，后端更新接口不删。
- `skills/sub2api-admin` CLI 移除 redeem-codes 命令组

## 同步口径与高冲突面

- **口径**：按文件三路判定——二开未改则覆盖；改过则 `git merge-file`；上游新增文件先查是否引用已裁剪模块。
- **仪表盘**：`components/dashboard/GatewayDashboard.vue`（自研 admin/user 双 scope；user 视角绝不触达 admin 接口）。
- **账号 UI**：`CreateAccountModal.vue`（二开 `platformOptions`、三平台设备流与 Antigravity extra，不恢复代理 UI 仅保留 `proxy_id: null` 对齐契约）、`EditAccountModal.vue`、`AccountUsageCell.vue`（二开 Antigravity `buckets` 额度组 + `precise-percent`）、`CNProviderQuotaCell.vue`、`OpenAIQuotaResetCell.vue`、`PlatformOpsQuotaCell.vue`、`UsageProgressBar.vue`、`AccountActionMenu.vue`（三平台重新授权按钮已隐藏）。
- **网关 CC 漏斗与三平台**：`openai_gateway_cc_pipeline.go`（`sendCCUpstreamRequest` / `resolveCCFallbackTarget` / idle 超时包装）、`openai_gateway_chat_completions_raw.go`（`expandSSEDataLine` 逐行处理）、`openai_gateway_forward.go`、`openai_gateway_{responses,messages}_chat_fallback.go`、`openai_gateway_service.go`（`Credits`）、`openai_gateway_usage.go`（今日积分累计）、`pkg/apicompat/*`（工具参数解包、output_config、Responses 同轮合并与 reasoning 追加）。
- **composite 账号池**：v0.2.28 起采用上游账号池为主线；二开 `ContextWithSelectedAccountPlatform` 仅作 attempt 局部平台回填（禁止写回 `c.Request` ctx 以免绕过 per-attempt 策略门）；文本入口保持单值平台参数由 ctx 候选池驱动。高冲突：`composite_platform.go`、`composite_route_resolver.go`、`gateway_scheduling.go`、`openai_gateway_scheduling.go`、`openai_account_scheduler.go`、`openai_gateway_handler.go`。
- **账号、模型与限流**：`account.go`（Antigravity 空映射直通）、`account_test_service.go` / `upstream_models.go`（三平台目录 + `models.dev` 后台 12h 异步刷新、同步零外网请求）、`antigravity_quota_fetcher.go`（只查 `retrieveUserQuotaSummary` 额度组，不走 `fetchAvailableModels`）、`account_usage_service.go`（`Credits` + `UpstreamErrors`）、`gemini_messages_compat_service.go`（多轮 contents 归一与尾部非 functionResponse 拆分，工具 Schema 已收口为上游 Vertex 白名单）、`ratelimit_service.go`、`token_refresh_service.go`、`oauth_refresh_api.go`、`account_repo.go`。
- **计费与推理回放**：`gateway_usage_billing.go` / `billing_service.go`（显式缓存存储计费裁剪）、`openai_compat_model.go` / `openai_gateway_request_body.go` / `openai_gateway_passthrough.go`（显式 effort 全量透传 + DeepSeek 无显式 effort 默认 high + OpenCode reasoning 整条剔除）。
- **用量统计**：`usage_handler.go`、`routes/user.go`、`usage_service.go`、`usage_log_repo_apikey_stats.go`、`ModelDistributionChart.vue` 折叠、`UsageApiKeyStatsCard.vue` / `ApiKeyUsageTable.vue`、用户 `UsageView.vue`（统计卡拆至 `usage-stats` 页）。
- **装配与设置**：`cmd/server/wire.go` / `wire_gen.go`（手工保留三平台、daily credit setter、`AccountTestService.Stop()`，不引入 `geminiCachedContentService`）、`service/wire.go`、`handler/{handler,wire,gateway_handler}.go`、`server/routes/{admin,gateway}.go`、`repository/scheduler_cache.go`、`platformCatalog.builtin.json`、`router/index.ts`、`AppSidebar.vue`、`AccountsView.vue`、`SettingsView.vue`、`RiskControlView.vue`、`MCPOAuthAuthorizeView.vue`。
- **其它结构性二开**：`components/admin/channel/types.ts` 内联定价类型；全站 dense 紧凑化（118 文件，确定性映射可重放）；`cmd/server/main.go` 嵌入 IANA tzdata（Windows 裸跑必需）；UI 基准规范 `docs/ACCOUNT_TABLE_UI_SPEC.md`。

## 已知坑点

- **后端测试**：`backend/config.yaml`、`backend/data/config.yaml` 会污染 viper，`go test` 前临时挪走、测后恢复。
- **上游拉取**：`git pull --ff-only` 不取 tag，必须 `git fetch --tags`；遇 force push 分叉先 cherry 比对再 `reset --hard` 对齐。
- **pnpm 与 lock**：`frontend/pnpm-workspace.yaml` 必须同时保留 `packages: ['.']` 与 `overrides:`（与 `package.json#pnpm.overrides` 逐项一致），防止 pnpm 10+ 本机安装洗掉 overrides；修改 overrides 或同步 lockfile 后须用 **pnpm 9.15.9** 重生成 `pnpm-lock.yaml`。
- **Dockerfile 分叉**：根 `Dockerfile`（Go 1.27.4 + Corepack 固定 `pnpm@9.15.9`，`NPM_CONFIG_REGISTRY` 同时传递给 Corepack）是**唯一有效构建路径**；`deploy/Dockerfile.bundle` 自 10-21 起已失效（pnpm 11 与 pnpm 9 lock 不兼容且缺 resources 权限修复）。
- **fnOS 文件权限**：NAS 工作区 fs mode 恒为 000，Dockerfile `COPY` 进镜像须显式 `chmod`（入口 755、resources `a+rX`）；NAS 容器内跑前端构建需在 `node:24-alpine` 容器内挂载 `/vol2` 宿主路径。
- **迁移 checksum**：`migrations_runner.go` 的 `migrationChecksumCompatibilityRules` 放行历史 checksum 漂移；换二进制前需审计全库 checksum。
- **前端改动**：须 `pnpm build` 重建 `backend/internal/web/dist` 后重启容器才可见（so-dev 为编译期内嵌）。
- `psql` 连接用 `127.0.0.1`（localhost 有 IPv6 问题）；`frontend/pnpm-workspace.yaml` 的 `allowBuilds` 需将 esbuild/vue-demi 置 true。

## 构建链与部署流水

- **构建路径**：NAS 与 CI 一律用根 `Dockerfile`（`deploy/build-and-deploy-nas.sh` 默认，Go 1.27.4 + `pnpm@9.15.9` + `NPM_CONFIG_REGISTRY` 透传 Corepack）。
- **so-dev Docker 栈**（`deploy/docker-compose.so-dev.yml`）：backend `go run -tags embed` 热跑（`golang:1.27.4`）+ PG16 + Redis7；后端 `127.0.0.1:8088`，`AUTO_SETUP=true`；`frontend/.env.development.local` 设 `VITE_DEV_PROXY_TARGET=http://127.0.0.1:8088`。
- **本机构建/发布**：`./build-so.sh` / `release-so.ps1`；离线分发包 `deploy/build-docker-tar.sh`（bundle 待对齐根 Dockerfile 后启用）。
- **NAS 一键更新**：`deploy/build-and-deploy-nas.sh`（11-11 起去掉交互确认，全程自动执行）——构建 `sub2api:<版本>-so-<日期>`（同日递增 `-2/-3…`）→ 归档 `/vol2/1000/DockerImages/` → 自动 `pg_dump` 到 `data/backup_predeploy_*.sql`（`SKIP_DB_BACKUP=1` 可跳过）→ 改写 compose `image:` → `docker compose up -d` → 验 healthy + `/health`。容器重建会触发 fnOS SMB 共享短暂丢失，守护脚本自动恢复。
- **生产部署铁律**（换官方系后端二进制时）：停机 → `pg_dump` → **先** `psql -f deploy/restore-upstream-schema.sql` → **后** 换二进制启动观察迁移重放。
- **线上镜像演进**：`0.2.17-so-20261026-2` → … → `0.2.22-so-20261117` → `0.2.23-so-20261118-4` → … → `0.2.28-so-20261208`（当前线上，均保留回滚）。

## 同步历史（上游基准推进）

| 版本 | 日期 | 区间（BASE → NEW） | 规模（提交/文件） | 要点 |
|---|---|---|---|---|
| v0.2.4 | 09-09/10 | 建立于 `5de5e2be`；VERSION → `98d86915` | — | 基于 v0.2.4 完整复制建立，随即前端裁剪 |
| v0.2.5 | 09-15 | `98d86915 → 881f3202` | 197/447 | OpenCode 平台、站点类型/订阅开关、API Key 批量编辑 |
| v0.2.6 | 09-18 | `881f3202 → 8b69738d` | 55/132 | Codex 292 ticket（v0.2.7 被上游移除） |
| v0.2.7 | 09-19 | `8b69738d → 1a9d49e1` | 19/118 | 上游 force push 重写历史；Seedance Ark 视频 |
| v0.2.8 | 09-23 | `1a9d49e1 → a3eb7ef3` | 150+/473 | OpenCode Go 用量窗口、GPT-6 Sol/Luna、Opus 5.5、Grok 4.7 |
| 后端基线重置 | 09-24 | 后端整体换回官方 v0.2.8 | — | 解除后端结构性裁剪冲突；前端保持二开 |
| v0.2.9 | 09-28 | `a3eb7ef3 → 9a62841f` | 70/117 | 分组白名单 `*`、客户端断开统一 499 |
| v0.2.10 | 10-03 | `9a62841f → a60a2954` | 30/118 | Sonnet 5.5、Claude 重置额度状态、风控白名单 |
| v0.2.11 | 10-03 | `a60a2954 → 42bc7f6c` | 22/90 | Claude 重置额度兑换、API Key 创建限制、在途余额预留、GPT-6.1 Sol |
| v0.2.13 | 10-03 | `42bc7f6c → b8dece90`（跨 v0.2.12） | 37/157 | TypeSafe 平台、充值赠送阶梯（仅后端）；跳过支付/en/ChannelsView |
| v0.2.14 | 10-08 | `b8dece90 → 5fc0e48` | ~90/180 | ops TPS 百分位、setup 安全修复 #7850、vue 3.5.43；支付跳过 |
| v0.2.15 | 10-09 | `5fc0e48 → 3a6fd1c9` | 20/140 | Cline/Command Code 平台、provider profile 重构、Go 1.27.2 |
| v0.2.16（部分） | 10-13 | `3a6fd1c9 → 4d9ac3e4`（收口） | 51 非合并/213 | 移植 17 提交；未纳入项视为永久放弃 |
| v0.2.17 | 10-16 | `4d9ac3e4 → b0a02a33` | 48/153 | composite OAuth 歧义路由、GPT-5.5 retirement、Gemini 4 Argon、共享容量 429 退避；支付整体跳过 |
| v0.2.19 | 10-29 | `b0a02a33 → a3298b46`（跨 v0.2.18） | 121/354 | 范围授权管理员密钥、Grok 目录诊断、按张计费、Gemini 生图开关/2.x 下线、流断开计费、Vertex API Key 补齐、GPT-6.1 Terra、Go 1.27.3 |
| v0.2.20 | 11-07 | `a3298b46 → 6b4b37db` | 107/458 | MCP 管理服务端（迁移 249）、注册邮箱精确黑名单、OpenAI 生图尺寸分流（1K/2K/4K）、网关内存/body 预算安全、管理密钥统计与全权模式、vue-i18n v11 |
| v0.2.21 | 11-11 | `6b4b37db → 530c5e3a` | 83/202 | Claude Fable/Mythos 5.2、OpenAI page_context/cache-write TTL（迁移 250）、cgroup 内存预算、API Key 列表覆盖索引（迁移 249_notx）、Antigravity 主动查询按钮 |
| v0.2.22 | 11-17 | `530c5e3a → 15871f90` | 186/339 | 分组强制 OpenAI Ultra Fast（迁移 251）、OpenAI 透传模型过滤、Vertex 多区域、Gemini 4 Carbon/Hydrogen、用户计费通道合并、TCP keepalive、Go 1.27.4；显式缓存继续裁剪 |
| v0.2.23 | 11-18 | `15871f90 → 2af3f1e1` | 32/90 | GPT-6.2 Sol/Astra、Ultrafast 时点倍率与渠道倍率（迁移 252）、缓存用量互斥桶与 `CalculateCostUnified`、CC 读前 flush 与空闲超时 |
| v0.2.24 | 11-20 | `2af3f1e1 → 328db26f` | 110/190 | JSON 重复键冲突中间件、Exa Web 搜索、ToolSearch/Claude 5.5 thinking/DeepSeek Anthropic thinking、Responses 缓冲链路、Antigravity 裸 429 作用域、新用户默认平台配额 |
| v0.2.25 | 11-24 | `328db26f → 0f66714` | 15/91 | 请求头覆写身份上报变量（`{{user_id}}` 等）、上游分组同步、OpenAI 错误透传脱敏与 `invalid_encrypted_content` 修复、gorilla/websocket 升级 |
| v0.2.26 | 11-30 | `0f66714 → f53641e` | 78/201 | Gemini 工具历史补 thought signature、DeepSeek 默认 effort=high、Kimi K3.1 Pro、Antigravity QUOTA_EXHAUSTED 429 立即换号与小数额度、图片 URL 审核、用量表用户名列与上游错误数 |
| v0.2.27 | 12-03 | `f53641e → 6679025` | 46/197 | 内容审核排除账户与快路径、Codex ETag/首字节前连接重置重试/`Retry-After`、Antigravity 中段 system 保留、Gemini 工具 Schema 收口为 Vertex 白名单、Gemini 4 正式价 |
| v0.2.28 | 12-07 | `6679025 → aa5d53f` | 236/446 | **composite 切上游账号池架构**、Ollama Cloud 平台、Gemini 原生 Responses 与签名硬化、Codex WS 消息上限/请求压缩/gzip 上游请求、上游价格系数；跳过支付/en/显式缓存 |
| v0.2.29 | 12-16 | `aa5d53f → 1579f70` | 20/102 | GPT-6.3 Astra、API Key 忽略 default 档位计费降级、非流式断开续跑计费、自动重置卡按窗口选择、标准 Anthropic API Key 探测收窄、转发模型冷却、Go 1.27.5；跳过支付/en/显式缓存 |

## 平台移植源同步（PORTER-BASE）

- **当前权威源与基准**：
  - **WorkBuddy**：2026-11-17 起权威源由 `workbuddy2api-hub`（Python）切回 `workbuddy2api-panel`（Go，`misakano7545/workbuddy2api-panel`）。`PORTER-BASE` 锚定 `a19c78fc`（2026-11-06 对齐点），此后在 11-17 / 11-20 / 11-23 / 12-04 累计选择性移植至 `9585d08`（因救援/续写体系未结，暂不推进基准）。
  - **Qoder**：`qoder2api-hub`，`PORTER-BASE` 锚定 `f0b41e46`（11-17），此后在 11-20 / 11-23 / 12-04 选择性移植至 `f915fc9`（因 Responses 托管工具/外部搜索未结，暂不推进基准）。
  - **Trae**：`trae-workbuddy-switch`，`PORTER-BASE` 已推进至 `c985474c`（2026-12-26）。
- **已移植核心能力汇总（10-16 ~ 12-04）**：
  - **WorkBuddy（`pkg/workbuddy` + `service/*workbuddy*`）**：
    - 协议与身份：CN 桌面 `5.11.3` / global `5.9.4`、CLI `2.176.0`/`2.165.0`、`X-Product: SaaS`、`X-Private-Data`、CN 专属 `X-Client-*`、桌面 chat 兼容档 `WB_DESKTOP_CHAT_COMPAT=1`、global 兜底 system 中性化、sanitize 整句中性化 + `scrubInjectedIdentity` 收窄至 assistant/reasoning。
    - 工具与内容：`deepNormalizeSchema` 深度硬化（`$ref` 展开、pattern 转译、`dropUnusableTools`）、`tool_choice="none"` 保留声明、三段+重排工具配对（`reorderEarlyToolResults` + 无独立轮次标记的相邻工具批次合并）、空 text 段补空格、`reasoning_content` 镜像、内联 `<think:SUF>` 拆分、Responses 回放同轮 assistant 合并与 reasoning 追加（`apicompat`）。
    - 错误与限流：11-128 换号、11140 `wb_restricted`、11158 模型级 24h 锁、11134 归 `upstream_busy`（回填 `Retry-After`）、11151/11152/11103/11102/14401 请求/模型级不罚号、6020/6021/网关裸 429 归渠道繁忙 503（12-04）、模型级软限流写 `(账号,模型)` 冷却、401 仅 JSON/WWW-Authenticate 触发强刷、无结束信号 EOF 不报成功（12-04）。
    - 语音/搜索/运营：官方 TTS/ASR（`POST /v1/audio/{speech,transcriptions}`，TTS 以 `speech.audio.done` 判完整，ASR 3MB+64KiB 上限）、联网搜索（`POST /v1/search/messages`）、小程序链式任务 + Buddy 盲盒 + 任务清扫 + 补偿先查后领、企业额度缺字段报错且不发租户头、签到失败硬词压过 already、凭据刷新全路径共用账号锁 + 条件写回（12-04）。
  - **Qoder（`pkg/qoder` + `service/*qoder*`）**：
    - 协议与身份：对齐 qodercli 1.1.75 / 桌面 0.4.8、企业 VPC 专属域（`QD_CN_VPC_ENDPOINT` / `vpc_endpoint`）、窗口级稳定 `session_id` + 提问级稳定 `chat_record_id`/`business.id`（LRU + 头键优先）、`business.model_key` 计费归因、namespace 递归展开、Kimi 原生工具协议与结构化历史、可选 `QD_OMIT_DEFAULT_SYSTEM_PROMPT`、415 JSON/form 刷新回退、动态显示名索引与 `lmodel`（QoDuck）目录。
    - SSE 守卫与回放：`NormalizeToolCallIndices`、伪 XML `<tool_call>` 还原（`RecoverToolTags`）、`GuardNamelessToolCalls`、`GuardTruncatedToolArgs`（`QODER_TOOL_ECHO_MODE=lenient` 可切换）、`GuardUnstructuredToolEcho`、坏 JSON 参数修复、usage 垫底帧保序、零有效帧不补成功终态（12-04）、Anthropic 工具参数双重编码解包与 `ANTHROPIC_THINKING_MODE`。
    - 错误/额度/搜索/签到：10605 排队 429 冷却、403 额度拒绝（112 冷却 30m / 110 冷却至 0 点）、测试连接改用免费 `Qwen3.8-Flash`、明确结构化模型解析拒绝停重试（12-04）、四桶额度构成（含 SOTA `dedicatedResourcePackages` + 过期包剔除）+ 端点探测 + 积分消耗、会话缓存保温（`QD_CACHE_KEEPALIVE` 默认关）、官方 Web 搜索（接入 `POST /v1/search/messages`，`WebFetch` 客户端已备）、签到每日活动判据与严格拒绝语义（仅回执未报金额时回填面额）。
  - **Trae（`pkg/trae` + `service/*trae*`）**：
    - 协议与流式：JWT 续期 1.107.1 协议 + 明确撤销码 `20101`/`040012` 停止续期（12-04）、Max Mode 24h 单飞缓存、对话会话身份稳定化（`prompt_cache_key` > `metadata.session_id` > 内容指纹 > `user`）、`toolCallAccumulator` 跨帧累加、usage 缓存命中三态（`*uint64` + `prompt_cache_pool_record`）、上下文超限翻译（`/v1/models` 上限 900k）、`4027` 归请求错误且三协议按提交态回错（12-04）。
    - 额度与运营：积分包名取顶层 `group_name`/`display_desc`、过期包不计入可用余额、临期窗口 7 天（11-17 随源从 14 天回调）、`trae_no_credit` 严格耗尽罚停与自动恢复、流内错误入 `ops_error_logs`。
  - **三平台通用**：raw CC 上游流 idle 超时（`cc_upstream_idle.go`，WorkBuddy CN 默认 60s，`WB_STREAM_IDLE_TIMEOUT_SECS` 可配）；通用管理端刷新入口不再把三平台交给默认 Anthropic OAuth 刷新。
- **用户明确跳过 / 长期不移植（勿重复评估）**：
  - WorkBuddy：CodeArts 第三 realm、媒体/生图/生视频/3D/MCP 系列（11-04 裁定）、sanitize DeepSeek Harness 改写与积分到期取最早（10-22 裁定）、panel 号池/面板/代理槽/更新器/wb_webagent ACP。
  - 暂缓待续大项（未移植，后续独立评估）：WorkBuddy 自动续写/救援体系（narration/toolonly/continue）、Qoder Responses 托管工具（`web_search_call`/`open_page`）与外部搜索后端（SearXNG/Tavily/Brave/Serper）。
  - Qoder / Trae：桌面端/面板 UI、钥匙串/本地快照、模型降级链 P13、跨平台降级、换区 failover、Python 异常族/JSONL 并发修复（Go + DB 免疫）。

## 变更时间线

### 2026-09

- **09-09~09-11 前端 UI/UX 重构**：确立 `docs/ACCOUNT_TABLE_UI_SPEC.md` 基线；仪表盘 Bento 栅格与运维 SLA 色标；全站间距 dense 化（118 文件，确定性映射可重放）。合并：UI 层大面积二开。
- **09-14~09-22 仪表盘与用量统计**：统一 `GatewayDashboard`（admin/user 双 scope）；拆出「用量统计」页（`/usage-stats`）；默认时间「今天」、新增今日 Token 请求统计与 API 密钥用量统计；`OpsDashboard.vue` 可由上游覆盖。合并：`GatewayDashboard.vue` 高冲突。
- **09-26→10-13 账号用量窗口**：多轮迭代后回归上游 v0.2.15 纵排 `UsageProgressBar`；`AccountUsageCell.vue`/`CNProviderQuotaCell.vue` 与上游同构。

### 2026-10

- **10-03~10-12 管理台与构建**：资源健康大盘、流量走势双模式、分组负载分布（3:1 布局）；离线打包脚本（bundle 已于 10-21 失效）。
- **10-12 三平台源码集成（workbuddy / qoder / trae）**：完整接入登记与侧边栏分组菜单（`/admin/accounts/p/:platform`、`account_menu_hidden_platforms`）、CC 网关漏斗（`sendCCUpstreamRequest`）、设备/PKCE OAuth 与刷新链、平台运营任务（`platform_ops.go`、`docs/platform-ops-tasks.md`）、额度快照与 `*_no_credit` 停调度/自动恢复、凭据直传预览上游模型。合并：`pkg/{workbuddy,qoder,trae}` 与三平台服务纯新增，触点文件见「高冲突面」。
- **10-13 账号菜单与今日积分**：① 添加账号按平台菜单预选（`defaultPlatform`）+ `account_menu_default_platform`；② 迁移 `242_so_account_daily_credits.sql`（`account_daily_credits`）+ 列表「今日 N」胶囊。合并：`openai_gateway_{usage,response_handling}.go`、`CreateAccountModal.vue`、`AccountsView.vue`。
- **10-13 Antigravity 直接模型模式**：空映射 = 直通（不自动注入默认映射），测试走 live 目录。合并：`account.go`、`antigravity_gateway_service.go`、`account_test_service.go`、`account_handler.go`。
- **10-15~10-23 模型能力测评（已移除）**：曾建私有测评体系（迁移 243~249），10-23 整体移除（仅保留模型清单单页），迁移 `250_so_drop_model_benchmark.sql` 幂等清理三表与记录。
- **10-16 复合分组同族多平台统一调度**：原二开实现将同族多平台从 fail-closed 改为合并池，并引入 `ContextWithSelectedAccountPlatform` 回填实际平台；**已于 12-07 同步 v0.2.28 时收口为主线上游账号池架构**（仅保留 attempt 局部回填）。
- **10-16~10-17 三平台重新授权隐藏 + Antigravity 额度组**：隐藏三平台重新授权按钮；Antigravity 用量改走 `v1internal:retrieveUserQuotaSummary`（按 `gemini`/`claude-gpt` 额度组 5h/weekly 展示，取代恒返回 1 的 `fetchAvailableModels`）。合并：`antigravity_quota_fetcher.go`、`account_usage_service.go`、`AccountUsageCell.vue`。
- **10-20 推理档位全量透传**：废除 `max→xhigh` 白名单，显式 `xhigh`/`max` 原样透传（群组 `max_reasoning_effort` 上限策略保留）。合并：`apicompat/anthropic_to_responses.go`、`openai_compat_model.go`、`openai_gateway_{messages,messages_chat_fallback,request_body}.go`。
- **10-26 OpenCode（Zen）多轮会话 400 收口**：新增 `SanitizeOpenCodeResponsesReasoningReplay` 整条剔除 `input` 内无 summary 的 reasoning item（门控：OpenCode 账号或 `opencode.ai` 主机），挂普通与透传两条路径。合并：`openai_gateway_{request_body,forward,passthrough}.go`。
- **10-26 用量统计增强**：模型分布默认 Top 6 + 展开/收起；管理端/用户端新增「按 API 统计用量」（新增 `GET /api/v1/usage/dashboard/api-keys-usage-stats`，含 DST 日历日解析与 limit 提示）。合并：`usage_handler.go`、`routes/user.go`、`usage_service.go`、`usage_log_repo_apikey_stats.go`。
- **10-16 / 10-29 上游同步 v0.2.17 / v0.2.19**：见「同步历史」表；补齐 Vertex API Key Express 模式，维持支付/en/显式缓存裁剪。

### 2026-11

- **11-03 / 11-06 移植源同步与 Trae 线上修复**：移植 qoder/trae 多项缺陷修复（见「平台移植源同步」）；修复 Trae 积分耗尽未罚停（`trae_no_credit`）、流内错误入 `ops_error_logs` 与会话身份稳定化。真机对照确认 SOLO CN 当前流量未启用前缀缓存计费（非解析/会话 ID 缺陷）。
- **11-07 / 11-11 上游同步 v0.2.20 / v0.2.21**：见「同步历史」表；接入 MCP 管理服务端（裁剪 step-up）、注册邮箱黑名单、生图尺寸分流、Fable/Mythos 5.2；11-09 修复 pnpm 9/12 `overrides` 失配（确立 `package.json` + `pnpm-workspace.yaml` 双写约定）；11-11 `deploy/build-and-deploy-nas.sh` 去掉交互确认。
- **11-17 移植源切换 + 同步 v0.2.22**：WorkBuddy 权威源切至 `workbuddy2api-panel`；完成 qoder/trae 全量 + panel 高优先级移植；同步 v0.2.22（Ultra Fast、Vertex 多区域、Go 1.27.4，同日修复 `qoder/realms.go` 与 `wire_gen.go` 两处编译漏项并部署 NAS）。
- **11-18 同步 v0.2.23 + Gemini/Antigravity Agent 修复**：同步 GPT-6.2、Ultrafast 渠道倍率（迁移 252）；修复 Gemini/Antigravity 多轮 `functionResponse` 归 user / 丢弃尾部纯 thinking 轮、`/v1/responses` 接入 Gemini 平台（v0.2.28 已切换为上游原生实现）、Antigravity 截断 `thought_signature` 整流与 OAuth 刷新超时提至 30s 且超时不罚不可调度。
- **11-20 / 11-23 / 11-24 / 11-30 上游同步 v0.2.24~v0.2.26 与三平台同步**：见「同步历史」与「平台移植源同步」；适配分组 `I18n` 裁剪、`proxy_id: null` API 契约、DeepSeek 默认 effort=high（保留显式全透传）及修复 `model_protocol_catalog_test.go` 时钟 flake。

### 2026-12

- **12-03 上游同步 v0.2.27**：见「同步历史」表；Gemini 工具 Schema 清洗收口为上游 Vertex 字段白名单（删除二开激进的 `allOf`/`prefixItems` 预处理），同步保留中段 system 消息与内容审核排除账户。
- **12-04 WorkBuddy 限流修复 + 三平台同步 + Corepack 镜像**：
  - WorkBuddy 6020 排队与网关裸 429 归渠道繁忙 503（回填 `Retry-After`），模型级软限流改为 `(账号,模型)` 冷却，不再连坐整池（`pkg/workbuddy/errors.go`、`service/openai_gateway_workbuddy.go`）。
  - 三平台移植工具回放、EOF 终态 fail-closed 与凭据刷新共锁（见「平台移植源同步」；`PORTER-BASE` Trae 推进至 `b9e4fbb5`）。
  - 根 `Dockerfile` 将 `NPM_CONFIG_REGISTRY` 同步传递给 Corepack 并固定 `pnpm@9.15.9`。
- **12-07 上游同步 v0.2.27 → v0.2.28**：见「同步历史」表；核心架构切为主线 **composite 账号池**（保留二开 `ContextWithSelectedAccountPlatform` attempt 局部回填，修复写回请求 ctx 的副作用），接入 Ollama Cloud、Gemini 原生 Responses 与签名硬化、Codex WS/压缩/gzip，已构建部署至 NAS（`sub2api:0.2.28-so-20261208`）。
- **12-16 模型能力同步改为后台 12h 异步刷新 `models.dev` 缓存**：
  - **问题**：`AccountTestService.SyncUpstreamModelCatalog` 在需要补全能力元数据时同步拉取 `https://models.dev/api.json`（原始 7MB / gzip 726KB），NAS 直连耗时 ~30s，导致所有平台点击「同步上游支持的模型」极慢或触发前端 30s 超时且缓存落空。
  - **改动**（`service/upstream_models.go`、`service/account_test_service.go`、`service/wire.go`、`cmd/server/wire.go`、`cmd/server/wire_gen.go`）：
    - 新增 `AccountTestService.Start()` / `Stop()` 后台刷新循环（启动异步首刷，此后每 `12h` 刷新一次，单次超时 `2m`，响应体上限 `32 MiB`，不走账号代理/凭据，失败保留旧缓存），并接入 `ProvideAccountTestService` 与 `provideCleanup`。
    - 同步路径改为 `lookupModelsDevMetadata` 纯读内存缓存（无有效 `base_url` 或缓存未就绪直接跳过），彻底消除同步路径对 `models.dev` 的外网阻塞；导出 `RefreshModelsDevRegistry(ctx)` 供后台循环与测试预热。
  - **测试与合并影响**：更新 `upstream_models_test.go`、`openai_codex_context_window_test.go`、`grok_model_catalog_sync_test.go`、`account_handler_available_models_test.go`、`wire_gen_test.go`，新增同步不触网与 12h 异步刷新/失败保留旧缓存单测并全部通过。高冲突面为 `upstream_models.go`、`account_test_service.go`、`cmd/server/wire{,_gen}.go`、`service/wire.go`，后续上游同步需保留「同步零 models.dev 请求 + 12h 后台刷新 + cleanup Stop」语义；无迁移、无前端改动，`UPSTREAM-BASE` 与 `VERSION` 不变。
- **12-16 上游同步 v0.2.28 → v0.2.29**：见下方「同步 v0.2.29」节；接入 GPT-6.3 Astra 与 GPT-6.3 持久推理档位策略、API Key 忽略 default 档位计费降级开关、自动重置卡按 5h/7d 窗口选择、Anthropic 非流式断开续跑计费（`gateway.non_stream_client_disconnect_timeout` 默认 1800）、标准 Anthropic API Key 探测收窄及 Go 1.27.5；保留二开推理档位全量透传语义。

### 同步 v0.2.29（2026-12-16）

- **区间与规模**：`aa5d53fe → 1579f708`（20 提交 / 102 文件，+6542/-301）。二开侧：34 覆盖、15 上游新增、38 三路自动合并、9 冲突手工裁决、5 跳过、1 上游删除（`assets/partners/logos/cctk.jpg`）。
- **同步功能**：
  - **GPT-6.3 Astra**（`41e965a28` 等 8 个提交）：模型常量/清单 `pkg/openai/codex_gpt63_astra.json`、模型元数据与别名映射、定价（沿用 6.2 Astra $8/$40 与 fast 倍率 2.0）、缓存写溢价、长上下文订阅豁免、Responses/WebSocket/Chat 采样清理、日期快照保留、持久推理档位分组策略与 `max` 默认保留。
  - **API Key 忽略上游 default 档位计费降级**（`afa162bea`、`1d7159208`、`386c4d917`）：账号 extra `openai_ignore_default_service_tier_downgrade`，仅对非 `api.openai.com` 自定义中转地址生效，支持创建/编辑/批量编辑/导入/CRS 同步，地址变更时清理旧选择；前端 `openaiServiceTierBilling.ts` 与表单开关。
  - **自动重置卡按窗口选择**（`98e6ae4a3`、`150f8af16`）：新增 5h/7d 触发条件开关（`auto_reset_credit_{5,7}d_disabled`）、调度/状态机/校验硬化、调度缓存额外字段白名单；前端编辑表单勾选与校验。
  - **Anthropic 非流式断开续跑计费**（`770329039`）：新增配置 `gateway.non_stream_client_disconnect_timeout`（默认 1800），`gateway_nonstream_drain.go` 与 `nonstream_client_disconnect.go` 在客户端断开后继续等待上游完成并计费（保持并发槽位），覆盖 Messages/ChatCompletions/Responses 入口。
  - **Anthropic API Key 标准探测**（`d408be943`、`328009bd1`）：官方 `api.anthropic.com` 的 API Key 使用标准探测载荷/头；OAuth 与第三方中转仍保留 Claude Code 探测。
  - **转发模型冷却**（`3406fe721`）：`model_rate_limit.go` 在 OpenAI 平台按上游转发模型键检查冷却。
  - **依赖与工具链**（`a47c0f645`）：Go 1.27.5、`golang.org/x/net v0.64.0`（GO-2026-7052）及 `x/{crypto,mod,sync,term,sys,text,tools}` 同步升级，根/`backend`/`deploy` Dockerfile 镜像 `golang:1.27.5-alpine`。
  - **赞助商清理**（`fa5fcab5f`、`87d122ded`）：README 三语删除 CCTK/Modelflare 条目与 logo。
- **冲突裁决**：
  - `openai_gateway_request_body.go`：保留二开 10-20「推理档位全量透传」语义（`normalizeOpenAIReasoningEffort` 保留 `xhigh`/`max` 原样，`normalizeOpenAIReasoningEffortForModel` 忽略模型不降档），不引入上游 `usesLegacyOpenAIMaxEffort` 旧模型 `max→xhigh` 降档；其余 OpenCode reasoning 剔除、`SanitizeOpenCodeResponsesReasoningReplay` 等本地改动保留。
  - `openai_compat_model_test.go`、`openai_gpt56_max_test.go`、`openai_reasoning_effort_candidates_test.go`、`openai_ws_v2_passthrough_adapter_effort_test.go`：保留二开「所有模型 `max` 透传」断言，吸收上游新增用例（未登记模型/未知别名/未来模型/旧日期快照等），旧模型与旧日期快照按本地语义断言 `max`；WS 测试保留本地 `NonGPT56PreservesMax` 命名并合并上游 `updateFromResponseCreate` 断言。
  - `openai_gateway_messages_chat_fallback.go`：保留本地 `openAICompatAnthropicReasoningEffort` 提前计算及 WorkBuddy/Trae 图片丢弃、平台错误分类、think 拆分等二开逻辑，并入上游 GPT-6.3 采样清理条件。
  - `README.md` / `README_CN.md` / `README_JA.md`：保留本地赞助商链接/条目排版（WandAPI、AIGoCode、BmoPlus 等），采用上游删除 CCTK/Modelflare 的改动。
- **跳过项**：
  - `frontend/src/i18n/locales/en/admin/accounts.ts`：en 语言包永久跳过。
  - `.github/workflows/{backend-ci,release,security-scan}.yml`：二开仓库无此目录（MISSING_IN_SO）。
  - `assets/partners/logos/modelflare.png`：二开已不存在；`assets/partners/logos/cctk.jpg` 与上游同步删除。
  - 支付链路、显式缓存链路、已裁剪前端入口零变更（`git status` 复核）。
- **测试适配**：4 个服务测试文件按本地推理透传语义调整（见冲突裁决）；新增 `openai_gpt63_test.go`、`openai_gpt63_policy_test.go`、`gateway_nonstream_drain*_test.go`、`nonstream_client_disconnect*_test.go`、`account_test_service_anthropic_standard_test.go`、`account/crs_sync_service_tier_billing_test.go` 等上游测试原样通过。
- **依赖/构建链**：Go 1.27.5；`go mod tidy` 无额外变更；Dockerfile `GOLANG_IMAGE=golang:1.27.5-alpine`；pnpm/前端依赖无变化（无 lock 变更）。
- **验证**：后端 `go build ./...`、`go vet ./...` 通过；`go test -tags=unit ./...` 仅余 8 项 CLAUDE.md 存量失败（`TestResolveGeminiThinkingVariant`、`TestConfiguredUpstreamModelsForCapabilitySyncSkipsInjectedAntigravityPassthroughs`、`TestApplyOpenAICompatModelNormalization`、`TestEveryGatewayPOSTRouteIsClassifiedForPromptAuditCoverage`、`TestNormalizeAnthropicHistoryToolInputUnwrapsDoubleEncoding`、`TestRealmFallbacks`、`TestRecoverTruncatedEchoSwallowed`、`TestSchedulerMetadataKeepsOpenAICapabilities`）与时间敏感项 `TestOllamaProbeCallback_StaleLongDoesNotOverrideNewShort`；两条 composite 存量失败本次未复现。前端 `vue-tsc --noEmit`、`vue-tsc -b`、`vitest run`（305 文件 / 2567 用例）、`vite build` 全绿（本机无 pnpm，直接调用 `node_modules/.bin`）。版本一致性：`backend/cmd/server/VERSION`=0.2.29、`resolve-version.sh`=0.2.29、上游 tag `v0.2.29`。
- **合并影响**：支付链路与 en 语言包零变更；无数据库迁移；高冲突面 `openai_gateway_request_body.go`、`openai_compat_model.go`、`openai_gateway_forward.go`、`openai_gateway_usage.go` 等已按二开语义保留并通过构建/单测。

- **12-16 平台移植源同步（workbuddy2api-panel / qoder2api-hub / trae-workbuddy-switch）**：
  - **来源区间与提交**：
    - WorkBuddy `workbuddy2api-panel`：上次同步 `9585d086` → HEAD `1f1e9fa9`（2026-12-16，151 提交；PORTER-BASE 仍锚定 `a19c78fc`，因自动续写/救援体系未结暂不推进）。
    - Qoder `qoder2api-hub`：上次同步 `f915fc9f` → HEAD `56a01047`（2026-12-16；PORTER-BASE 仍锚定 `f0b41e46`，因 Responses 托管工具/外部搜索未结暂不推进）。
    - Trae `trae-workbuddy-switch`：基准 `b9e4fbb5` → HEAD `91fe172d`（2026-12-16；本次已全部裁决并推进基准）。
  - **已移植项**：
    - **WorkBuddy（W1/W2/W3/W4/W5/W5b/W6/W7/W8/W9/W11）**：
      - W1 出站指纹头族对齐：版本 CN `5.12.3` / global `5.12.4`、CLI `2.181.0`；X-Client-* 双 realm（global product `workbuddy-ai`）；移除机器/会话 ID 与浏览器头；RPC/billing/checkin UA 分层（checkin 路径 CN `WorkBuddy/<ver>`）；`headers.go`、`client.go`。
      - W2/W3/W4/W6 小修包：余额/积分包按 `CapacityUnit` 过滤非积分单位（`billing.go`）；工具 schema `pattern` 拒绝 NUL 码位引用（`tool_schema.go`）；工具描述走身份脱敏（`sanitize.go`、`client.go`）；SSE `choices:[]` 补空 delta choice（`openai_gateway_workbuddy.go`、`openai_gateway_chat_completions_raw.go`）。
      - W5 11-128 建议重发：同号同 body 最多重发 2 次（400ms/800ms），耗尽后 400 带“换号无效”提示，不罚号/不换号（`advisory.go`、`openai_gateway_workbuddy.go`、`openai_gateway_cc_pipeline.go`）。
      - W5b 图片整形：`ShapeChatBody` 去重/限量/字节预算驱逐/OverBudget 413，env `WB2A_SHAPE_MAX_BYTES`/`WB2A_SHAPE_MAX_IMAGES`（`shape.go`、`openai_gateway_cc_pipeline.go`）。
      - W7/W8/W11 运维包：旅行仅在 arrived 领奖后 / idle 派出前开盲盒（`tasks.go`、`workbuddy_ops_service.go`）；连登 `launch_date`/`makeup_dates` 窗口 + 自动补签（`tasks.go`、`workbuddy_ops_service.go`）；签到活动三态预检（active/end_time 判关闭）提前短路（`tasks.go`、`workbuddy_ops_service.go`）。
      - W9 会话缓存键：`X-BuddyHub-Session-ID` → `h-`+sha256 稳定键，优先于 body 会话字段并回填 `X-Conversation-ID`（`client.go`、`headers.go`、`openai_gateway_workbuddy.go`、CC 漏斗/raw 路径）。
    - **Qoder（Q1/Q2/Q3/T8/T9）**：
      - Q1/Q2/Q3：结构化工具历史白名单补 `minimax`/`mmodel`（`baseprompt.go`）；活动条目 `achievement_completed` 三态指针 + 明确证据判定卡成就 + 桌面端登录引导（`accounts.go`）；签到/SSE 守卫三态 fail-closed：无名工具调用改 `missing_tool_name`、空回合/仅思考/缺工具调用/截断参数分别给出 `reasoning_only`/`empty_tool_turn`/`missing_tool_call`/`truncated_arguments`（`sse.go`、`errors.go`）。
      - T8 出站脱敏：对齐 Trae `outbound::sanitize` 表，新增 ZCode/Harness 身份句、大小写不敏感 header/kv 清理（规则由脚本字节级提取生成 `sanitize_rules_generated.go`、`baseprompt.go`）。
      - T9 未计费提示：`usage.billable=false` 时流式/非流式附加 `x_buddy_switch_unbilled_model` 字段与响应头，不改状态码/usage（`unbilled.go`、`openai_gateway_qoder.go`）。
    - **Trae（T1/T2/T3/T4/T5/T6）**：
      - T1：token 续期窗口改为 240h（`trae_oauth_service.go`）。
      - T2：错误治理分类对齐 `pool.rs`（SessionDead 永久罚停；AuthExpired/AuthRejected/PlanLimit/SoftRate/Business 429；4023 客户端 400；11148/4027 请求级 400；Server 502），含 `relogin_required` 与 HTTP/流内统一处置（`openai_gateway_trae.go`、`openai_gateway_source_integrated_errors.go`）。
      - T3：签到三态与设备：claim 体 `{"req_source":1}`、解析 `credits`/`extra_credits`；9095 done / 9074 ineligible；code=0 必须回读 `checked_in==true` 才算成功（未翻转 ineligible、读回未知不落终态）；同变体共享设备号回落逐账号派生；当日终态写入 `extra["trae_checkin_terminal"]` 并短路，手动清错（`ClearAccountError`）清除终态（`checkin.go`、`usage.go`、`trae_ops_service.go`、`admin_account.go`）。
      - T4：请求归一化（孤儿工具结果/空结果占位/图片搬 user/并行结果重排/相邻同角色合并/tool_choice=none 历史转文本/工具名大小写保留）+ Kimi JSON Schema 重写（本地 `$ref` 内联与环保留、单支 anyOf/oneOf 塌陷、enum 补 type、去根 `$schema`）（`payload.go`）。
      - T5：SSE 修复：ReasoningGate 累计/增量去重（8KB 窗口、UTF-8 边界安全）、裸 `data: [DONE]` 终态与命名 done 统一收尾且不重复、截断 EOF 502、`length` 丢弃残缺工具调用、文本工具标签扫描（GLM/Kimi/Qwen/Anthropic，代码围栏透传、空块保留、按声明 tools + 模型/env `BUDDY_SWITCH_TRAE_TEXT_TOOL_SCAN` 门控）（`sse.go`、`text_tools.go`、`openai_gateway_trae.go`、CC 漏斗）。
      - T6：Responses `input_tokens_details.cached_tokens` 对 Trae 兜底整数 0（保留内部缓存三态账本语义）（`apicompat/types.go`、`apicompat/chatcompletions_responses_bridge.go`、`openai_gateway_responses_chat_fallback.go`）。
  - **未移植/跳过项**：
    - WorkBuddy W10 DSML 残片处理：用户未选择，未实现。
    - WorkBuddy 自动续写/救援体系、Qoder Responses 托管工具/外部搜索：既有暂缓大项，继续阻塞对应 PORTER-BASE 推进。
    - 源仓库中 UI/CI/部署/文档/面板类提交不适用，未移植。
  - **测试**：新增 `pkg/{qoder,workbuddy,trae,apicompat}` 与 `service` 的 2026-12-16 回归测试；更新 W1 头族、W5 拦截语义、Qoder 无名工具 fail-closed、Trae 分类/续期/签到请求体与截断 SSE 等旧断言。
  - **验证**：Go 1.27.5 `go build ./...`、`go vet ./...` 通过；`go test -tags=unit ./...`（临时移走 `config.yaml`/`data/config.yaml` 后恢复）仅余 CLAUDE.md 存量失败（`TestNormalizeAnthropicHistoryToolInputUnwrapsDoubleEncoding`、`TestRealmFallbacks`、`TestRecoverTruncatedEchoSwallowed`、`TestSchedulerMetadataKeepsOpenAICapabilities`、`TestEveryGatewayPOSTRouteIsClassifiedForPromptAuditCoverage`、`TestResolveGeminiThinkingVariant`、`TestConfiguredUpstreamModelsForCapabilitySyncSkipsInjectedAntigravityPassthroughs`、`TestApplyOpenAICompatModelNormalization`）及已知时间敏感项 `TestOllamaProbeCallback_StaleLongDoesNotOverrideNewShort`；三平台包与 apicompat 新增用例全部通过。
  - **合并影响**：`pkg/{qoder,workbuddy,trae}` 与三平台服务为纯二开；`apicompat/types.go`、`apicompat/chatcompletions_responses_bridge.go`、`openai_gateway_responses_chat_fallback.go` 有新增字段/分支，上游同步时保留 `EnsureCachedTokens`（仅 Trae 启用）与 `CachedTokensPresent` 序列化语义；`admin_account.go` 仅新增 Trae 终态清理钩子；无迁移、无前端改动；`UPSTREAM-BASE` 与 `VERSION` 不变。

- **12-16 WorkBuddy 积分中心（用量/积分观测）**：
  - **功能描述**：新增 WorkBuddy 积分中心管理页（概览与逐包到期分布 / 余额水位趋势 / 按小时、天、账号、模型的积分与 Token 消耗分析 / 积分变动审计流水），管理端 `/api/v1/admin/credits/*` 6 个端点；使用记录表补充单请求实测积分 `upstream_credits` 列，用量统计页展示实测积分汇总；余额刷新任务由 6h 调整为 30m 驱动水位采样，签到/补偿/手动查询/定时刷新写入来源标签流水；账本记录窗口内实测积分消耗 `measured_credits`。
  - **可靠性与口径修复**：Token 统计统一走 `billingUsageTokens()` 剥离缓存读/写，避免 `total_tokens` 重复计缓存；余额观测改为账号级 Postgres 事务 advisory lock + 先读持久化基线（最近快照与最近流水取更新者）再写快照/流水，修复多副本重复记账与重启后首次观测吞掉变动；请求用量改为内存聚合 + 5s 异步批量落库；新增每日保留策略任务（raw 快照 14 天降采样为日级 / 日级 180 天 / 小时桶 180 天 / 单请求映射 30 天）；批量刷新与请求生命周期解耦、加并发防重与逐账号失败明细。
  - **改动文件/模块**：`backend/migrations/253_so_workbuddy_credits.sql`（及补齐旧表列的 `254_so_workbuddy_credit_measured_column.sql`）、`backend/internal/repository/workbuddy_credit_repo.go`、`backend/internal/service/workbuddy_credit_analytics.go`（含 `*_test.go`）、`backend/internal/service/workbuddy_{usage,oauth_service,ops_service}.go`、`backend/internal/service/openai_gateway_{service,usage}.go`、`backend/internal/handler/admin/{workbuddy_credit_handler,usage_handler}.go`、`backend/internal/handler/dto/types.go`、`backend/internal/server/routes/admin.go`、DI（`handler`/`service`/`repository` wire 与 `cmd/server/wire_gen.go`）、前端 `src/components/admin/credits/*`、`src/views/admin/{CreditCenterView,UsageStatsView,UsageView}.vue`、`src/components/admin/usage/UsageTable.vue`、`src/components/layout/AppSidebar.vue`、`src/router/index.ts`、`src/api/admin/{credits,index}.ts`、`src/types/index.ts`、`src/i18n/locales/zh/{admin/credits,admin/index,common}.ts`。
  - **合并影响**：观测表/服务/处理器/前端积分中心为纯二开新增；`openai_gateway_usage.go`、`workbuddy_usage.go`、`workbuddy_ops_service.go` 仅新增观测钩子与任务间隔调整，上游同步时保留；`253_so_workbuddy_credits.sql` 为新增迁移，`UPSTREAM-BASE` 与 `VERSION` 不变。

- **12-16 WorkBuddy 过期账号原地重新授权**：
  - **功能描述**：账号过期/登录会话失效（`wb_refresh_revoked` / `wb_session_dead` 等 error 状态）时，可在账号操作菜单「重新授权」直接走 WorkBuddy 设备授权（或粘贴 JSON 凭据）原地更新该账号凭据，无需删除重建；更新后自动清除错误、恢复调度并清零 `wb_session_strikes`，同时保留 `model_mapping` / 版本覆盖 / `header_overrides` 等运营字段。若新授权登录的是另一个 WorkBuddy 账号（uid 不一致），后端拒绝并返回 `WORKBUDDY_OAUTH_ACCOUNT_MISMATCH`；人工禁用（`disabled`）账号只更新凭据不自动恢复。
  - **改动文件/模块**：后端 `backend/internal/handler/admin/workbuddy_oauth_handler.go`（新增 `POST /admin/workbuddy/accounts/:id/reauthorize`）、`backend/internal/service/workbuddy_oauth_service.go`（`WorkbuddySessionStrikesResetExtra`）、`backend/internal/server/routes/admin.go`；前端 `frontend/src/api/admin/platformOps.ts`（`workbuddyReauthorizeAccount`）、`frontend/src/components/admin/account/WorkBuddyReAuthModal.vue`（新增）、`frontend/src/components/admin/account/AccountActionMenu.vue`（WorkBuddy OAuth 账号显示「重新授权」入口）、`frontend/src/views/admin/AccountsView.vue`、`frontend/src/i18n/locales/zh/admin/accounts.ts`。
  - **测试**：新增 `backend/internal/handler/admin/workbuddy_oauth_handler_test.go`、`frontend/src/components/admin/account/__tests__/WorkBuddyReAuthModal.spec.ts`、`frontend/src/components/admin/account/__tests__/AccountActionMenu.workbuddyReauth.spec.ts`；后端相关单测与前端 `vue-tsc` / vitest 相关套件通过。
  - **合并影响**：`workbuddy_oauth_handler.go` 与前端弹窗/API 为纯二开新增；`AccountActionMenu.vue` 在原有隐藏三平台重授权逻辑旁只对 WorkBuddy OAuth 增加入口；`routes/admin.go` 仅新增一行路由；无迁移、`UPSTREAM-BASE` 与 `VERSION` 不变。

### 同步 v0.2.30（2026-12-19）

- **区间与规模**：`1579f708e87983dfb33cd12550cf3cac48c45cb3` → `27119a9dbf9f4e4599e3908fba59a938aa7ad092`，130 个提交 / 247 个文件（52 新增，无删除）；上游 `main` 含 v0.2.30 发版后的修复，最近 tag 与 VERSION 一致。初次分类：100 未改覆盖、49 新增、66 自动三路合并、20 手动冲突裁决、11 跳过、1 VERSION 延后更新。
- **同步功能**：Codex `video_read` 内存 MP4 暂存、OAuth/API Key 视频桥接、账号级开关与并发/逐轮计费；粘性绑定失败回滚、成功后刷新 TTL 与绑定账号命中时不强制缓存计费；异步图片任务结果 TTL、终态幂等；SearchApi Web Search；OAuth 吊销即时禁用调度、账号映射与请求头缓存并发安全；大 JSON/WS 性能、DeepSeek temperature、CC 流读间隔超时、上游模型目录及限流修复；用量清理范围预览、设置保存时避免回放旧安全开关、PWA 与 Key 用量动画修复。
- **新增永久裁剪**：按用户指示移除 `frontend/src/components/common/VersionBadge.vue` 中官方「立即更新」按钮、更新失败重试及 `performUpdate` 调用路径和仅用于在线更新的 zh 文案；保留版本提示、刷新、更新日志、原有回退/重启行为及后端 API。新增 `VersionBadge.spec.ts` 回归覆盖，前端裁剪范围同步记录。
- **冲突裁决**：`gemini_v1beta_handler.go` 保留显式缓存裁剪并接入粘性回滚；已裁剪的 `gemini_models_endpoints.go` 中无映射账号择源修复移入本地 `SelectAccountForAIStudioEndpoints`，不恢复缓存/分页链路；`gemini_messages_compat_service.go` 保留本地函数布局并引入亚秒重试；`openai_gateway_handler.go` 保留 composite 候选平台和 attempt 策略、CC 平台错误回传，加入视频能力与传输约束；`account_repo.go` 复用二开凭据/状态 CAS 保留 Trae/WorkBuddy 重授权；`account_test_service.go` 保留自定义测试 prompt，吸收官方 API Key 标准探测。两条 CC 流读取保留 Qoder 心跳、WorkBuddy 显式流错误/终态与粘帧拆分，接入上游 idle pump；模型清单保持客户端 900k 上下文上限，显式 effort（含 max）继续透传；保留 models.dev 异步缓存、积分观测、二开账号 UI 与用量筛选折叠。Wire 仅补 `ProvideImageTaskService` 的配置入参，保留已有手工装配。README 三语言取上游赞助商更新，仅涉及文档。
- **跳过项**：支付标题（router、zh misc 中支付文案、相关新 spec）/英文包三文件；渠道 UI、zh channels 新渠道开关文案及两个对应 spec（渠道管理已裁剪，后端通道策略仍同步）；原已删 `gemini_models_endpoints.go` 及其旧分页测试（有效择源修复已移植）。不恢复代理 UI 与 TOTP/Passkey/Step-up 控件或相关测试；SettingsView 只对现存 session binding 保留变更检测，增加相应回归测试。账号列表测试保留 OAuth 吊销状态立即更新用例，跳过代理对话框相关用例。
- **测试适配**：`openai_gateway_cc_pipeline_idle_timeout_test.go` 传入二开扫描参数；`openai_models_list_test.go` 保留 900k 上限；`openai_reasoning_effort_policy_test.go` 按显式 max 透传修正新增上游断言；`UsageCleanupDialog.spec.ts` 适配二开无标签的紧凑筛选及折叠行为，清理模式隐藏不支持的 compaction 条件。新增 Gemini 无映射账号选择、版本徽标和设置保存回归覆盖。
- **依赖与构建链**：Go、pnpm 依赖/lockfile、ent schema 和迁移无上游变更；本机 go1.27.4 自动工具链受 GOSUMDB=off 限制，直接执行已有 go1.27.5 工具链；pnpm 不在 PATH，采用现有 `node_modules/.bin` 验证。前端 dist 已重建，无容器部署。
- **验证**：前端 vue-tsc --noEmit / vue-tsc -b、全量 vitest（312 文件 / 2622 用例）和 vite build 均通过；后端 go build / go vet 通过，unit 全量首轮 9 个顶层失败，其中新上游 `TestForwardedReasoningEffortFromConfigurationUpdates/legacy_max` 断言与二开规则冲突，已适配并定向通过；其余 8 项与记录基线一致（Gemini thinking 两子例、Antigravity passthroughs、effort normalization、Qoder 两项、scheduler metadata、prompt-audit coverage、Ollama 时间敏感项）。新增/相关 video_read、CC idle、模型清单、Gemini 选择定向测试通过；修正测试断言后未再耗时重跑全量后端套件。支付及 en 路径零变更复核通过。

### 2026-12-19 修复后端存量测试失败（v0.2.30 二开热修）

- **实际缺陷**：`backend/internal/repository/scheduler_cache.go` 调度元数据投影补齐 `base_url`。Seedance 候选能力校验同时要求 `openai_capabilities` 与非空自定义上游地址；此前 Redis 快照裁掉地址，会导致已配置 Seedance 能力的有效账号在选号时被错误排除。`scheduler_metadata_capabilities_unit_test.go` 同时覆盖有效配置通过与缺少地址拒绝，不放宽准入条件。
- **存量断言适配**：`antigravity_gemini_thinking_variant_test.go`、`upstream_models_antigravity_test.go` 按现行非空映射白名单/空映射直通规则验证，不重新注入默认模型；`openai_compat_model_test.go` 断言后缀 xhigh 不被转换为 max，并覆盖显式 max 透传；`qoder/realms_test.go` 按 CN 回退配置值及公共配置副本验证，不比较指针身份；`qoder/sse_test.go` 验证截断工具回声 fail-closed、无伪成功终态、已发送正文保留，消除旧测试数组越界 panic；`prompt_audit_route_coverage_test.go` 将实际已审核的 `/audio/speech` 与 WorkBuddy/Qoder `/search/messages` 补入审核清单，ASR `/audio/transcriptions` 按无文本生成 prompt 明确分类；`ratelimit_service_ollama_429_test.go` 从已记录的限流代次推导不同的短冷却截止时间，消除 Windows 连续 `time.Now()` 相同导致的误判，保留 CAS 及 stale callback 拒绝断言。
- **全量复测增补**：此前 Qoder panic 掩盖的 `TestAggregateStreamMalformedEchoSwallowed` 在全量运行中暴露；按现行空工具轮次 fail-closed 策略验证纯畸形回声返回 `empty_tool_turn` 且无成功结果，有正常前缀时只保留正文、不伪造调用。未修改 Qoder 运行时安全策略。
- **验证**：原 8 项定向测试全部通过；`go test -tags=unit -count=1 ./...` 首轮 64 个含测试包通过、50 个无测试包，唯一失败为上述额外 Qoder 断言；增补后独立重跑 `go test -tags=unit -count=1 ./internal/pkg/qoder` 通过，故 65 个含测试包均已验证通过（增补仅改该包测试，未再全量重复运行）。Ollama 时钟敏感用例重复 100 次通过；`go build ./...`、`go vet ./...`、`git diff --check` 通过。此前历史 composite / Anthropic 失败本轮未复现。当前不存在允许忽略的已知单测失败；同步技能及 CLAUDE 测试基线已更新。
- **合并影响**：仅补齐调度快照字段及维护测试、安全审核清单，无迁移、无依赖变更。`UPSTREAM-BASE` 与 `backend/cmd/server/VERSION` 保持 v0.2.30 本次上游同步基准不变。

### 同步 v0.2.31–v0.2.32（2026-12-22）

- **区间与规模**：`27119a9db`（v0.2.30）→ `998890b2d`（v0.2.32），99 提交 / 362 文件（+23,037 / −2,087）。逐文件选择性同步：196 直接采用、83 三路自动合并、54 新文件、21 手工裁决或重新生成、7 跳过、1 版本文件；没有合并上游分支。以同步前工作区的 v0.2.30 为基准，保留已有未提交变更。
- **功能**：接入 Linux Supervisor 蓝绿热重载、旧 worker 排空和 Boot ID 健康检查；VersionBadge 只在现有回退流程中轮询配置的网关。同步 Gemini Interactions、Nano Banana 3 SVG/分层及 8K 图片计费（`253_group_image_price_8k.sql`，保留既有 `253_so_*` / `254_so_*`），以及 Claude Opus/Sonnet 5.6、Bedrock 和国内套餐模型/定价更新。
- **修复**：同步 Claude Safeguard / OpenAI 安全拒绝的审计与计费隔离、composite 选号错误与渠道模型清单规则、OpenAI SSE 错误和 Codex 请求字段兼容、MiniMax 大陆 M Plan 额度探测、Antigravity Free 日用量入口、用量分页下限与资料/余额刷新竞态。
- **后端冲突裁决**：`wire.go` / `wire_gen.go` 保留三平台 OAuth/运营任务、每日积分 setter 和 `AccountTestService.Stop()`，补齐模型清单窄接口 Wire provider；保留人工接线，不用生成结果覆盖。`gateway.go` 和审计覆盖测试仅新增 Interactions，不复活显式缓存。OpenAI handler/CC 流保留二开平台错误、使用量回传和逐帧处理，接入上游确定性错误与安全事件。CC 字节与行两个 watchdog 均按上游读间隔超时处理，避免相同计时先后影响收流或断言。`usage_handler.go` 保留 WorkBuddy 积分补充并输出 `total_is_lower_bound`；账号探测保留未完成响应的已有行为，兼容终态文本并拒绝空成功；保留 Kimi 自定义账号判断、粗时钟下的模型目录和 Ollama CAS 测试隔离。
- **前端冲突裁决与跳过**：保留分页的紧凑样式和跳页控件，补上「至少」标志；保留邮箱登录及无 OAuth/TOTP UI 的 auth store，只合入会话代次与并发响应保护。跳过 3 个 `en` 语言文件、支付 `PlanEditDialog` 测试、已裁剪的 `api/subscriptions.ts`（`MISSING_IN_SO`）及侧栏已删除渠道入口逻辑和对应测试，现有渠道监控继续保留。分页测试收敛为 zh，重载测试走版本回退而不是「立即更新」；Gemini Interactions 测试改用独立夹具，Codex OAuth 探测测试补齐可见文本。
- **依赖与生成**：Go 1.27.5，Ent schema/代码已重新生成；Wire 可生成并复核了输出差异，保留手工接线。`go mod tidy` 未升级依赖版本；pnpm 9.15.9 同步 `package.json` 和 workspace 的 `parse5 >=8.1.1` 覆盖，锁文件通过冻结安装。
- **验证**：Go `build ./...`、`vet ./...` 与单元测试通过（Windows 65 个其它包，`internal/service` 的 10,015 个顶层用例分 32 组全量执行）。前端 `typecheck`、冻结安装后的 `test:run`（314 文件 / 2,645 用例）和 `build` 通过；Linux 容器中的蓝绿重载用例 11/11 通过。`git diff --check` 通过；上游精确 tag、`VERSION` 与 `resolve-version.sh` 均为 0.2.32。
- **合并影响**：未修改支付或英文语言包；未恢复已裁掉的显式缓存、渠道入口或「立即更新」。未执行数据库集成测试、生产迁移或部署。

### 2026-12-26 平台移植源同步（Qoder / WorkBuddy / Trae 大批次）

- **来源区间**（WorkBuddy/Qoder 因既有暂缓大项未结，`PORTER-BASE` 锚点不动，本次增量从 12-16 已评估 HEAD 起算并在本条记录已评估终点；Trae 从基准起算并推进基准）：
  - Qoder `qoder2api-hub`：`56a01047` → `7daeb2f`（v1.10.9~v1.10.10，8 提交；本次增量已评估至 `7daeb2f`，`PORTER-BASE` 保持 `f0b41e46` 不变）。
  - WorkBuddy `workbuddy2api-panel`：`1f1e9fa9` → `2ab3239b`（净效果合并 PR 重复/补桩提交；本次增量已评估至 `2ab3239b`，`PORTER-BASE` 保持 `a19c78fc` 不变）。另从 `trae-workbuddy-switch` 源中的 wb-cn（WorkBuddy 国内版）移植 `f0cb557f`/`81ead15e`。
  - Trae `trae-workbuddy-switch`：`91fe172d` → `c985474c`（`PORTER-BASE` 已推进至 `c985474cb22ab6b26209d433c0ca8583fa9db022`）。
- **已移植项**（用户在多选框全选建议与选项内可选项）：
  - **Qoder**（源 `937aedb`、`8e08baf`，并补齐未裁定跳过的基线 `751b1f0` #48）：
    - Q1/Q2 0.6.12 COSY 协议与域名：`COSYVersion` 默认 `1.2.2-hotfix.2`；新增 `QD_COSY_PROFILE`（默认 `app`，`cli`/`legacy` 走旧头表字段但版本不退回）与 `QD_COSY_CLIENTTYPE` 覆盖（app 默认 `10`）；app 头 `data-policy=disagree`/`product=app`/`scene=app`，SSE 无 `cosy-clientip` 且优先只读 UMID 机器头（仅 UMID `machineCode` 非空才发 `cosy-machinecode`），非 SSE `clientip/machinetoken=machine_id`、`machinetype="5"`；`umid.go` 新增 `CachedMachineIdentity(realm)` 只读缓存（绝不 spawn 子进程）；`Identity`/`CosySession` 带 `Realm`；body `session_type`/`business.product` 按档案覆写；签到桌面版本 `0.4.8` 与账号接口 UA 保持不变。`realms.go` intl `OpenAPI`/`Gateway` 主选改 `api.qoder.sh`、回退 `api3/api2/api1` 与 `OpenAPIFallbacks`（CN 补 `OpenAPIFallbacks`），VPC 清空回退且提前 return 专属域。
    - Q3 10605 `ask/finish` 排队租约释放（`qoder_queue_lease.go`）：内层紧凑 `model_key/request_set_id/user_id/time_consumed` 经 `{"payload":...,"encodeVersion":"1"}` 双层编码（新增导出 `MarshalNoEscape`），无 `x-model-key` 头、走账号代理、4s 超时、`context.WithoutCancel`，best-effort 不改冷却+换号语义；挂 `handleQoderUpstreamError`/`applyQoderUpstreamFailurePolicy`/`handleQoderWrappedStreamError`/测试连接/`qoder_keepalive.go`；`applyQoderChatTransport` 将本次 attempt 元数据挂到 `req.Context()`（`applyQoderChatBody` 兼容可选 `ginCtx` 可变参数）。env `QD_QUEUE_PROTOCOL`（默认开）。**未实现 `queue/status` 轮询**。
    - Q4/Q5 多 system 合并与工具结果 tail 窗：非空 `system`/`developer` 按序 `"\n\n"` 合并（`QD_MERGE_SYSTEM_MESSAGES` 默认开）；工具结果默认 `tail` scope 保护末尾 `QD_TOOL_RESULT_KEEP_TAIL`（默认 3，0=全削非关闭，`QD_TOOL_RESULT_SCOPE=turn/all` 可回退）+ 固定中性省略标记（脚本从源提取中文串生成 `porter_constants_20261226_generated.go` 并 hex 断言）；`QD_TOOL_RESULT_KEEP` 支持覆盖 keep 字符数（`0/off/...` 关闭）。
    - Q6 模型目录 v3 `/qsvr/api/v3/model/list?categories=qcode`（Bearer 非 COSY、`undici` UA、10s 超时、保留 `enable:false`/`price_factor:0`、VPC 跳过）排前与 v2 补缺合并（v3 失败回退 v2）；v2 请求 UA 恢复 `undici`。
  - **WorkBuddy**（panel `b700a89`/`4065421`/`277745e`/`a3bf457`/`3cd9f52`/`b5ca65c`/`f9e1a25`/`075bff3`/`963af34`/`534f126`/`bcf702a` 语义/`b0a90b9`/`5cb9471`/`b0a90b9`；trae 源 wb-cn `f0cb557f`/`81ead15e`；rt 退避源自 trae `606e440f`）：
    - 5.13.x 头族 + wb-cn 合并口径：CN `5.13.2` / GL `5.13.4` / CLI `2.185.0`；chat UA 双段驼峰 `WorkBuddy/<ver> WorkBuddy/<ver> CLI/<cli>`，RPC UA 保持原 CN 驼峰/GL slug；chat（默认档与 `WB_DESKTOP_CHAT_COMPAT=1` 兼容档）均删 `X-Requested-With`/`X-CodeBuddy-Request`/`acp-connection-id`；补 `X-Agent-Core`/`X-Feature-Module: local-task`/`X-Agent-Intent`/`X-Agent-Type`/`X-Agent-Runtime`、`x-stainless-package-version: 7.39.0`、固定 8 成员 `baggage`（与出站头恒一致）、Bearer 个人号 `X-Auth-Method: bearer`/`X-Userinfo`/`X-Id-Source`；`X-Private-Data` 保留二开默认 `true` 与 `WB_PRIVATE_DATA` 覆盖；`X-Device-Token` 提到 common 层全链注入；签到 UA 双域 Chromium/Electron 化，三条资源包查询补 `Accept-Language`；`login.go` `platform=CLI` 保持不变。
    - wb-cn 基址与 ID：CN `chatBaseCN` 与 `DefaultWorkbuddyCNChatBaseURL` 改 `https://www.workbuddy.cn`（保留 `WB_CN_CHAT_BASE` 覆盖），`/v3/config` 独立固定 `rpcBaseCN=copilot.tencent.com` 隔离防 12403；CN `X-Conversation-ID` 会话级 UUIDv4（合法 UUIDv4 规范化沿用，否则 `sha256("cn-conversation|"+key)` 前 16 字节映射，body `metadata.conversation_id` 等 fallback 已接入）；CN 轮次/消息 ID 强制规范为 `NewHexIDV7()`（32 hex UUIDv7），B3 优先 `trace_id`；CN 不自动注入 `prompt_cache_key`（Global 照常）。
    - body 形态：`cache_retention:"long"` / 满足思考请求时 `reasoning_summary:"auto"` / `extra_vars`（`harnessMetadata` 为 JSON 字符串、同会话稳定 `contextWindowId`）均“缺才补”；剔除 `store` 与 `prompt_cache_retention`；`messages[].content` 为 null/缺失/`[]` 统一归 `""`；目录过滤 4 个已知媒体模型 ID（脚本提取名单）防无 tags 混入。
    - 重试与错误处置：`resendWorkbuddyAdvisoryBlocks` 内扩展 11133（等 500ms 同号同 body 重发 ≤1 次）与 11153（`ReplyAfterTools` 插入 `{"role":"assistant","content":""}` 后同号重发 ≤1 次，与 11-128 advisory 独立计数，不做进程级 model 记忆），最终 400 仍请求级透传不轮转不罚号；无业务码裸 500（`IsBareServer500`）只换号不喂账号故障计数/冷却；`Error.WWWAuthenticate`（前 160 字符）诊断字段，刷新失败附该头；`repackToolResultBlocks` 两个 break 条件对齐源 `5cb9471`。
    - 流守卫（`workbuddy_stream_guards.go` + `openAIRawStreamTerminalState.wbGuard`，**仅 WorkBuddy 门控**）：异常 `finish_reason`（`error`/`network_error`/`abort`/`aborted`）或流尾工具调用缺 `name`/非空 `arguments` 非合法 JSON 时不算 `Terminated()`——raw CC、Anthropic/Responses 流式回退与非流式聚合均走既有截断/流失败路径（未写出透明换号，已写出错误帧 + SLA 失败 + 跳过桥接 `Finalize`，不再发伪 `end_turn`/`response.completed`）；其他平台流终态兼容不变，桥接 `apicompat` 零改动。
    - `/v3/config` 去 `X-CodeBuddy-Request`、补 `X-Device-Token`、新增 RPC UA 探测路并保留原 IDE UA 主路（并集只增不减）；模型目录缓存失败时保留上次 `live` 模型副本（`Status` 标 `unavailable` 以兼容前端标签并触发 30s 短 TTL 快重试）而非静态表覆盖。
    - O2 作废 rt 退避：`RefreshToken` 将非 5xx/407 的 `12153` 或 HTTP 401/403 归 `RefreshTokenRejectedError`；自动后台刷新按 `extra["wb_rt_reject_backoff"]={fp:sha256(rt),until}` 6h 退避跳过同枚死 rt（报 `errRefreshSkipped`+`ErrWorkbuddyRTBackoffActive` 不喂失败计数），rt 变化/退避到期/手动刷新（`RefreshAccountToken` force 路径）/重授权放行或清除；成功后清除退避。注意 ops `runKeepalive` 走手动 force 入口会绕过退避但失败会重记。
    - O4：`alreadyCheckinMarkers` 补 `repeat`（保留失败硬词压制）；GL 签到成功后跳过 CN 补签卡 `AutoMakeupMissed`。
  - **Trae**（源 `d1284846`、`e2752b9d`/`2e9a3b28`/`673394d4`、`bd43c00a`）：
    - T1 `llm_utils_chat` 头族（`applyTraeChatHeaders`）：补 `x-ide-token`/`x-cloudide-token`/`x-uid`/`x-plugin-channel: icube-ai`/`x-app-id` 等静态头（`llm_chat_headers_fingerprint_generated.go` 脚本提取）、UA `Trae/<ver>`（env `BUDDY_SWITCH_TRAE_IDE_VERSION` 可覆盖）、去 Referer、71 字符 `trace_id`/`x-custom-trace-id` 前 16 等 trace 族；在 `ApplyHeaderOverrides` 之前故运营覆写仍最高。
    - T2 `AccessRejected`：HTTP 403 或流内 `4011`/`access_rejected`（顺序在 SessionDead 之后、AuthRejected/普通 4xx 之前）0 冷却、不罚号、不永久禁用，对外 `CCPlatformError{Status:403, Type:"permission_error", RequestScoped:true}` 不换号；普通 403 仍 `AuthRejected` 60s 冷却。
    - T3 agent v3 回退（`pkg/trae/agent_v3_*.go` + `service/trae_agent_v3_service.go`）：AES-256-GCM 加封（正确 32 字节 hex 根密钥、key 前 8 字节 XOR salt、AAD=`at`、body 为 base64 文本、带源已知向量测试），MCP `run_mcp` 工具包装与上下文拼装，`v3→SOLO SSE` 翻译（含参数分片合并/`run_mcp` 解包/EOF 截断发 502 error 事件 fail-closed）后经 `io.Pipe` 交原 `wrapTraeChatResponse` 消费。仅 CN 变体（`trae_cn`/`solo_cn`）：1h 偏好窗口内先试 v3（失败/不适用清偏好回落 `llm_utils_chat`），窗口外 403 `access_rejected` 回退 v3 一次（成功记 1h 偏好；不适用保留原 403；v3 传输失败保留原 403，HTTP 失败用 v3 状态码并合并文案）；图片/`git_ai`/`multimodal` 不适用。env `BUDDY_SWITCH_TRAE_AGENT_V3` 默认开可关。
    - T4 Max Mode（`pkg/trae/payload.go`）：`max_mode_wire` 默认开（`BUDDY_SWITCH_TRAE_MAX_MODE_WIRE` 可关）：`model_name` 按 `ModelConfig` 切 `__max`、顶层 `user_message_context.model_info`（`prompt_max_tokens=max(window-reply,0)`）、缺省写回 `max_tokens=64000`（入站非整数按源语义写 64000、显式 0/负数保留原值），顶层原 `prompt_max_tokens` 不动。
    - O1 effort 注入（`applyTraeChatBody` → `injectTraeReasoningEffortLevel`）：`reasoning_effort` 经 `MapReasoningEffortLevel`（以账号 `GetUpstreamModelMetadata` 的 `SupportedReasoningLevels`/`DefaultReasoningLevel` 为声明源，无声明不猜）合并进顶层 `model_info.reasoning_effort_level`（不覆盖脏 `model_info`），env `BUDDY_SWITCH_TRAE_REASONING_EFFORT` 默认开可关。
  - **跨平台 O3 定时任务分钟打散**（源自 trae `bd43c00a` #308 语义重写）：`platform_ops.go` 新增 `latestAccountDailySlot`/`latestJitteredDailySlot`（`sha256(taskID|accountID|日期|hour)` 映射到 `[0, spread]` 分钟，默认 spread=30，env `PLATFORM_OPS_JITTER_MINUTES` 调整、`0` 关闭；无稳定账号 ID 回退整点），接入 `workbuddyOpsService.taskDue`、`qoderOpsTaskDue` 与 `traeOpsTaskDue`（新增可选 `accountIDOpt`）；`NextRun` 失败退避优先与手动触发均不受影响，`docs/platform-ops-tasks.md` 已同步说明。
- **本轮未移植/用户未选/评估不建议（勿重复建议）**：
  - **用户未勾选的可选项（本轮明确不做）**：Qoder `queue/status` 排队状态轮询（Q7）；WorkBuddy CC→Responses 输出 `phase` 字段（B5）、WorkBuddy 积分到期前 3 天 webhook 提醒（B7）。
  - **既有暂缓大项（继续阻塞 WB/Qoder `PORTER-BASE` 推进）**：WorkBuddy 自动续写/救援体系（含本区间新进展 `toolonly_enabled`、SendToUser 豁免等）；Qoder Responses 托管工具（`web_search_call`/`open_page`）与外部搜索后端（SearXNG/Tavily/Brave/Serper）。panel `PORTER-BASE` 其余 `MarkModelGone`、硬路由等未结状态属同一搁置口径。
  - **Qoder 评估不建议**：`credit-weighted-round-robin` 按源 tier/平滑 RR 路由工作台移植（与 Go 打分调度器/Redis sticky/多副本不兼容，额度快照 6h 刷新滞后易打向耗尽号；如需余额余量打分可另立需求）；`#187` 旧面板口令提示、dashboard/i18n、release `VERSION`（严禁同步到二开 `VERSION`）、自更新 DNS 测试桩。
  - **WorkBuddy 评估不建议**：GL 签到开关 `a81092f`（二开已支持）；断流补 `length` 改 error 帧 `06eca65`（二开 12-04 起 EOF fail-closed 换号/`upstream_stream_truncated` 已优于源）；首片无 name 工具调用 `9c6a652`（二开无状态剥空串 + 桥 `pendingToolArgs` 已等价）；并发网关裸 401 合并 `2ab3239`（二开 HTML 401 透传不刷新 + 共享刷新锁 + 不计 session strikes，架构免疫）；`MarkModelGone`（源仅在媒体端点写入，对话不触发）、`/codex/models` 路径（二开已有 Codex 目录端点；如需 `/codex/models` 别名可另行加一行路由）、Responses item ID/call_id 兜底与付费变体去重（已有/无对应）；到期清仓 1~7 日硬路由（与自研 `workbuddy_scheduling_expiry.go` 重叠且破坏 sticky，10-22 口径已裁定）、降级换模型重解析粘性 `b973708`（无请求内降级切换路径）；`cachestat` 自动按模型推粘性 TTL 大子系统；托管 web_search 开关 `13f2f63`（无 searchAugment 链）；**出站 prompt 双向脱敏占位符还原 `a3123b8`（多租户全局 32 位哈希 map 有跨租户还原串密钥风险且满表清空不可还原，明确拒绝）**；缓存重算归因日志 `b0a90b9`、`pool_pct_high` 推算告警 `8b4682e`（依赖源推算子系统）；入站 413 统一（已有全局上限与 ASR `MaxBytesReader`）；WARP wireguard 隧道与代理池地区绑定（代理管理已裁剪/无 proxypool）、面板 UI/跨站写闸/no-store/`panel.path`/JSON 文件落盘互斥 safefile/覆盖导入备注/OpenCode agentcfg 模板/autobot/赞助与文档/重启清单杂项（不适用）。
  - **Trae 源评估不建议/不适用**：`risk_control.json` `Paused` 风控暂停存储与 401/403 分级 `c8bd1e2f`/`d27abcc9`（源独立 Paused 准入子系统特有 bug；二开无此存储且裸 401/403 本就短冷却/透传，**有意不引入源「403 一律终态暂停」**以免破坏 WAF 软冷却）；`automationPausedAt` 暂停自动任务与余额短路 `00b8a54f`/`ac5a49eb`（无此开关且与 `IncludeDisabled` 恢复设计冲突）；回收站重 OAuth `8757bfab`（无回收站，已有原地重授权）；`#336` 新凭据解 Paused 与双语错误码（无 Paused 且 en 永久跳过）；Trae 客户端信封归属隔离 `9a5e0849`、切号 4014/at-rest/ELECTRON_RUN_AS_NODE/进程映像/快照回写 #314（桌面本机切号链路）；codebuddy 网页 cookie 托管与静默重登 #340（大型桌面新特性而非缺陷修复，非本轮范围；若未来需要「rt 整族吊销后免扫码自愈」可单独深读 `web_session.rs` 换票协议再评估）；Trae 签到批量 `skipped` 报告模型（二开逐账号 `ops_state` 已有等价可见性）；空 `tools` 501（改在豆包私有 `external.rs`，二开无豆包通道）、豆包对话/导入修复、商汤小浣熊 200109 头、MiniMax Code 新平台接入（非本次三平台范围）；会话复制去重/PhpStorm 插件切换/账号卡片风控徽标/macOS 色值等 UI、日志按天落盘与 `net_dump` 诊断转储、JSON 配置热加载 `(mtime,len)` 与内容哈希、CI issue 自动化、2027 版本号方案、release/rustfmt 杂项（不适用）。
- **字节级提取产物**：`pkg/qoder/porter_constants_20261226_generated.go`、`pkg/workbuddy/fingerprints_generated.go`、`pkg/trae/agent_v3_const.go`（含 78 个 render_context 变量构造器）与 `agent_v3_vectors_test.go`/`agent_v3_flatten_vector_test.go`、`pkg/trae/llm_chat_headers_fingerprint_generated.go` 均由 Python 脚本从源文件字节/AST 提取生成并经断言核对，禁止手抄改动；提取脚本在系统临时目录未入库。
- **测试与验证**：新增/更新 `pkg/{qoder,workbuddy,trae}` 与 `service` 三平台测试（`qoder_queue_lease`、`agent_v3_*`、`platform_ops_jitter_test.go`、`openai_gateway_workbuddy_test.go` 守卫/重试/裸500 用例等），更新 W1/W2 头族基址旧断言与 `TestFrontendBuiltinPlatformCatalogInSync` 快照（用 `UPDATE_PLATFORM_CATALOG=1` 生成 `frontend/src/constants/platformCatalog.builtin.json`，仅 WorkBuddy `chat_completions` 改为 `https://www.workbuddy.cn` 一行差异）。验证使用 Go 1.27.5 工具链（`-mod=readonly`，过程中误引入 `gofumpt` 的 `go.mod`/`go.sum` 变动已完全还原，零新增依赖）：`gofmt` 干净、`go build ./...` 与 `go vet -tags=unit ./...` 通过；全量 `go test -tags=unit -timeout=20m ./...` **66 个含测试包全部通过、零失败**（首轮仅 `TestFrontendBuiltinPlatformCatalogInSync` 因 JSON 快照未更新失败，重生成后第二轮全绿）。前端 vitest `platforms.spec.ts` / `credentialsBuilder.platformCatalog.spec.ts` / `platformFilterCatalogUsage.spec.ts` 共 17 用例通过（未重建嵌入 dist、未部署 NAS）。`-race` 因本机 CGO 未启用未跑。
- **上游合并影响**：`UPSTREAM-BASE` 与 `backend/cmd/server/VERSION` 不变；`go.mod`/`go.sum` 与 HEAD 一致；无数据库迁移、无支付/en 语言包改动。纯二开面：`pkg/{qoder,workbuddy,trae}`、三平台 `openai_gateway_{workbuddy,qoder,trae}.go`、三平台 `*_ops_service.go`、`platform_ops.go`、新增 `service/{qoder_queue_lease,trae_agent_v3_service,workbuddy_stream_guards}.go` 及全部新生成常量文件。上游共享文件有局部改动，后续上游同步需保留：
  - `openai_gateway_cc_pipeline.go`：仅 `traeRawBody` 留存、`sendTraeUpstreamWithAgentV3` 分支与 `ccUpstreamStreamIdleFor(account, wbModel, wbEffort)` 两行 idle 调用，其余上游逻辑未动；
  - `openai_gateway_chat_completions_raw.go` 与 `openai_raw_stream_truncation.go`：保留 `wbGuard` 与 WorkBuddy 门控 `observeDataLine(..., workbuddyStream)`（其他平台走 `false` 原行为）；
  - `cc_upstream_idle.go`：纯新增 `ccUpstreamStreamIdleFor`/`ccUpstreamModelEffort` 等函数，原 `ccUpstreamStreamIdle` 未变；
  - `apicompat/*`：本轮零改动；
  - `frontend/src/constants/platformCatalog.builtin.json`：保留 WorkBuddy `chat_completions` 为 `https://www.workbuddy.cn`。


### WorkBuddy 认证生命周期定向移植（2026-12-28）

- **用户指定参考源**：将 `https://github.com/niyouqianma/workbuddy2api-hub` 克隆至 `D:\workbuddy2api-hub`，参考 `b6318da45575244ba9118318f0272c69c357ea82`（v2.9.3，2026-12-28）的 `backend/wb_accounts.py`。只做认证授权范围移植，不改参考仓库，不替换既有 panel 权威基准；`PORTER-BASE`、`UPSTREAM-BASE`、`backend/cmd/server/VERSION` 保持不变。
- **设备授权连续性**：`pkg/workbuddy/login.go` state 请求增加设备报告三头与 JSON 空体，生成 UUID 并贯穿保存到 `Credentials.DeviceID` / `credentials.device_id`；授权 UA 由当前客户端版本生成，不再固定历史 CLI UA；state 查询值 URL 编码。报告路径、设备名称和 UA 模板均从参考源字节提取，不手抄指纹。
- **会话上报与心跳**：新增 `pkg/workbuddy/session.go` 与 `service/workbuddy_session_service.go`；`workbuddy_ops_service.go` 注册第 10 项 `session` 任务，复用现有平台任务管理/手动执行界面，默认每分钟评估。首次上报后心跳，支持服务端顶层/嵌套间隔；本地至少 60 秒，最大采用 3600 秒，404/501 退避 30 分钟、网络/5xx 退避 1→2→4→5 分钟，并尊重更长的 `Retry-After`。探测总预算 30 秒、单请求超时 15 秒，沿用账号代理，不引入新刷新路径或新依赖。
- **失效诊断与恢复**：`extra.wb_session` 仅保存单向指纹、生命周期时间、状态码和失败次数；错误文本脱敏，不落 token/上游正文。普通心跳 401 记 `unauthorized` 并允许现有协调器刷新恢复（不清 RT 拒绝退避）；仅 HTTP 401 加明确吊销证据记 `revoked` 并停止当前凭据心跳，不直接禁用账号。新凭据指纹变化重新上报；重授权重置旧观察；在途旧结果重读后丢弃，晚到旧状态也因指纹不匹配失效；人工禁用、error、shadow、非 OAuth 账号不探测。
- **修复“假过期”风险**：`pkg/workbuddy/client.go` 不再将无 `invalid_token` 挑战的 HTML 401 中间层拦截页、普通 403 权限拒绝直接判成 RT 终态作废；业务 12153、明确 Bearer `invalid_token` 与非 HTML 认证 401 继续维持已有凭据拒绝保护。更新 `porter_sync_2026_12_26_test.go` 的旧 403 断言并补服务层回归，保证临时拦截不设置账号错误、不写 RT 作废台账。
- **自动保活与过期时间**：`runKeepalive` 不再调用管理员强刷入口，改为按接近过期窗口协调刷新，不强制每天轮换、不清除 RT 拒绝退避。解析/登录/刷新结合 JWT `exp` 与有效 TTL 取更早到期提示（JWT 只作时间提示，真正鉴权仍由上游完成）；响应秒数在 Duration 转换前检查范围，避免 int64 溢出，兼容刷新响应二层 data 包装，缺省字段保留旧值。保留既有本地锁/Redis owner lease/锁内重读/CAS/独立落库预算，不触碰共享刷新协调器和数据库结构。
- **测试与文档**：新增 `pkg/workbuddy/session_test.go` 与 `service/workbuddy_session_service_test.go`，覆盖协议头族/设备 ID 连续性、间隔范围、JWT/TTL、刷新中间层误判、报告/心跳顺序、401 恢复与拒绝退避、网络指数退避/Retry-After、明确吊销、在途重授权、禁用账号过滤；更新 ops 注册表测试与登录 UA 断言。运营说明更新 `docs/platform-ops-tasks.md`，来源/差距分析追加 `docs/workbuddy-hub-sync-2026-10-29.md`，`THIRD-PARTY-NOTICES.md` 保留 hub MIT 声明。
- **验证**：Go 1.27.5 下全量 `go test -tags=unit -timeout=20m ./...` **66 个含测试包全部通过、零失败**；最终增量另跑 WorkBuddy pkg 整包与 session/keepalive/中间层错误服务用例通过；`go build ./...`、`go vet -tags=unit ./...`、`gofmt`、`git diff --check` 通过。前端未改源码，已运行运营任务面板/WorkBuddy 重授权相关 3 个 spec，16 用例通过；未重建嵌入 dist。未部署、未修改真实账号凭据、未发真实模型请求；真实授权掉线频率仍需部署后观察，不能断言此前一定是风控，也不能使已被上游吊销的凭据复活。
- **上游合并影响**：纯二开 WorkBuddy pkg/service 与文档/声明文件；`oauth_refresh_api.go`、数据库、Go 依赖、其他平台、支付及 en 语言包零变动。无 commit/push。


### Trae CN agent v3 工具列表 4011/U002 定向修复（2026-12-29）

- **来源与范围**：用户确认仅移植 `NextAgentX/qoder-trae-workbuddy-switch` 的 PR #379，来源提交 `6bc5d75b5f438f198ce3688a9e41188854742509`（`fix(trae): agent v3 available_tool_list 固定 16 项，修复 CN 403 access_rejected`）。从 GitHub 获取固定提交的 `crates/buddy-switch-gateway/src/trae/agent_v3.rs` 至系统临时目录作只读参考；没有修改源仓库，没有同步其余平台/桌面功能。`PORTER-BASE` 保持 Trae `c985474cb22ab6b26209d433c0ca8583fa9db022` 不变：本次为单项定向移植，不表示其余增量已经全部评估或处理；`UPSTREAM-BASE`、`backend/cmd/server/VERSION` 均不变。
- **请求体修复**：`pkg/trae/agent_v3_body.go` 的 `available_tool_list` 不再固定为空数组；从经过既有 `tools`/`tool_choice` 过滤后的真实工具名生成 `client_<name>`，去空白/去重并保留顺序，不足 16 项按索引补占位名，超过 16 项不截断。无工具及 `tool_choice=none` 同样补齐清单；占位名不进入 `mcp_tool_list` / `mcp_tool_name`、声明工具集合或提示词。槽位数与占位前缀通过脚本从固定来源字节提取到 `agent_v3_const.go`，并核对前缀字节一致。
- **响应过滤**：`pkg/trae/agent_v3_sse.go` 在既有工具解包和名称归一后丢弃占位前缀调用，涵盖直接调用及 `run_mcp` 包装调用；保留真实工具调用、文本、SSE 终态及错误处理。不改 v3 优先窗口/回退条件、凭据、版本头、封装协议、账号处罚策略或共享网关漏斗。
- **回归覆盖**：新增 `pkg/trae/agent_v3_available_tools_test.go`，覆盖 0/1/9/10/15/16/17/32 项、空白/重复、JSON 出站结构、无工具/禁用工具/指定工具/大工具列表、直接与包装占位调用过滤、1/7/4096 字节分片、仅占位及占位与真实调用混合的 SOLO 聚合。扩充 `service/openai_gateway_trae_agent_v3_test.go`，核验优先路径无工具与普通 403 回退有工具时的实际加封请求清单，并确认回退响应只保留真实工具。
- **验证**：使用本机已缓存的 Go 1.27.5 工具链（系统默认 Go 1.27.4，未改项目配置/依赖）。Trae pkg 整包与 service 的 Trae 定向测试通过；最终 `go test -json -tags=unit -timeout=10m -failfast ./...` **66 个含测试包通过、零失败**，`go build ./...`、`go vet -tags=unit ./...`、`gofmt` 与 `git diff --check` 通过。另用临时 Go overlay 恢复“空工具列表/不过滤占位调用”的旧行为，确认新增请求体与流测试均按预期失败，未回写工作区。首轮全量曾出现一次 service 包失败；保存 JSON 结果后 service 整包重测及最终全量复测均通过，未为此修改其他代码，也未宣称已经定位该次失败原因。前端无改动，未重建 dist。
- **限制与许可**：没有调用真实 Trae 账号、修改真实凭据或部署；这只修复空工具清单对应的已知触发路径，不能保证解决所有 U002，上游 #387 仍报告修复后存在其他会话相关复现。沿用 `THIRD-PARTY-NOTICES.md` 中 Trae 衍生代码的 PolyForm Noncommercial 1.0.0 声明。
- **上游合并影响**：仅二开 Trae pkg 源码、对应 pkg/service 测试和本变更记录；共享网关、其他平台、数据库、依赖、前端、支付与 en 语言包均未修改。未 commit/push。
