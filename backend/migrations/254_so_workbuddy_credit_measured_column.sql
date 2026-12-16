-- 二开新增：为已由旧版 251_so_workbuddy_credits.sql 建表的库补齐 measured_credits 列。
-- 253_so_workbuddy_credits.sql 使用 CREATE TABLE IF NOT EXISTS，对已存在的表不会补列；
-- 此处用幂等 ALTER 保证旧库升级后 workbuddy_credit_ledger 具备 measured_credits 字段。

ALTER TABLE workbuddy_credit_ledger
    ADD COLUMN IF NOT EXISTS measured_credits DECIMAL(20, 10) NOT NULL DEFAULT 0;
