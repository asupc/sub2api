-- 二开新增：WorkBuddy 积分中心观测表（余额水位采样 / 积分变动流水 / 小时级积分消耗聚合 / 单请求积分映射）。
-- 仅服务 workbuddy 平台，与存量 usage_logs 64 列批量写入解耦，可重入建表。

CREATE TABLE IF NOT EXISTS workbuddy_balance_snapshots (
    id          BIGSERIAL PRIMARY KEY,
    account_id  BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    realm       VARCHAR(16) NOT NULL DEFAULT 'cn',
    remain      BIGINT NOT NULL,
    total       BIGINT NOT NULL DEFAULT 0,
    expiring    BIGINT NOT NULL DEFAULT 0,
    sampled_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    granularity VARCHAR(8) NOT NULL DEFAULT 'raw'
);

CREATE INDEX IF NOT EXISTS idx_wb_balance_snapshots_acct_ts
    ON workbuddy_balance_snapshots (account_id, sampled_at DESC);
CREATE INDEX IF NOT EXISTS idx_wb_balance_snapshots_realm_ts
    ON workbuddy_balance_snapshots (realm, sampled_at DESC);

CREATE TABLE IF NOT EXISTS workbuddy_credit_ledger (
    id             BIGSERIAL PRIMARY KEY,
    account_id     BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    realm          VARCHAR(16) NOT NULL DEFAULT 'cn',
    before_credits BIGINT NOT NULL,
    after_credits  BIGINT NOT NULL,
    delta          BIGINT NOT NULL,
    source         VARCHAR(32) NOT NULL DEFAULT 'balance_sync',
    note           TEXT NOT NULL DEFAULT '',
    -- 该观测窗口内按请求上报累计的实测积分消耗，用于拆分「净变动」中的 API 消耗部分
    measured_credits DECIMAL(20, 10) NOT NULL DEFAULT 0,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_wb_credit_ledger_acct_ts
    ON workbuddy_credit_ledger (account_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_wb_credit_ledger_ts
    ON workbuddy_credit_ledger (created_at DESC);

CREATE TABLE IF NOT EXISTS workbuddy_credit_usage_hourly (
    bucket_hour       TIMESTAMPTZ NOT NULL,
    account_id        BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    realm             VARCHAR(16) NOT NULL DEFAULT 'cn',
    model             VARCHAR(128) NOT NULL,
    requests          BIGINT NOT NULL DEFAULT 0,
    prompt_tokens     BIGINT NOT NULL DEFAULT 0,
    completion_tokens BIGINT NOT NULL DEFAULT 0,
    cache_read_tokens BIGINT NOT NULL DEFAULT 0,
    total_tokens      BIGINT NOT NULL DEFAULT 0,
    credits           DECIMAL(20, 10) NOT NULL DEFAULT 0,
    credit_samples    BIGINT NOT NULL DEFAULT 0,
    credit_tokens     BIGINT NOT NULL DEFAULT 0,
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (bucket_hour, account_id, realm, model)
);

CREATE INDEX IF NOT EXISTS idx_wb_credit_usage_hourly_ts
    ON workbuddy_credit_usage_hourly (bucket_hour DESC);

CREATE TABLE IF NOT EXISTS workbuddy_request_credits (
    request_id VARCHAR(128) PRIMARY KEY,
    account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    credits    DECIMAL(20, 10) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_wb_request_credits_ts
    ON workbuddy_request_credits (created_at DESC);
CREATE INDEX IF NOT EXISTS idx_wb_request_credits_acct_ts
    ON workbuddy_request_credits (account_id, created_at);
