package repository

// workbuddy_credit_repo.go 二开新增：WorkBuddy 积分中心观测表的 database/sql 存储实现。
// 表定义见 migrations/253_so_workbuddy_credits.sql。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// workbuddyCreditDB 兼容 *sql.DB 与 *sql.Tx（观测锁与保留清理在事务内复用同一套 SQL）。
type workbuddyCreditDB interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type workbuddyCreditRepository struct {
	db workbuddyCreditDB
}

// workbuddyCreditObservationLockNS 账号级观测事务锁命名空间。
const workbuddyCreditObservationLockNS int64 = 0x5742434F

// workbuddyCreditRetentionLockKey 保留清理全局锁键。
const workbuddyCreditRetentionLockKey int64 = 0x57425254

// NewWorkbuddyCreditRepository 构造 WorkBuddy 积分观测仓库。
func NewWorkbuddyCreditRepository(db *sql.DB) service.WorkbuddyCreditRepository {
	return &workbuddyCreditRepository{db: db}
}

func (r *workbuddyCreditRepository) InsertBalanceSnapshot(ctx context.Context, row service.WorkbuddyBalanceSnapshotRow) error {
	if r == nil || r.db == nil || row.AccountID <= 0 {
		return nil
	}
	gran := row.Granularity
	if gran == "" {
		gran = "raw"
	}
	ts := row.SampledAt
	if ts.IsZero() {
		ts = time.Now()
	}
	_, err := r.db.ExecContext(ctx, `
INSERT INTO workbuddy_balance_snapshots (account_id, realm, remain, total, expiring, sampled_at, granularity)
VALUES ($1, $2, $3, $4, $5, $6, $7)
`, row.AccountID, row.Realm, row.Remain, row.Total, row.Expiring, ts, gran)
	if err != nil {
		return fmt.Errorf("insert workbuddy balance snapshot: %w", err)
	}
	return nil
}

func (r *workbuddyCreditRepository) LatestBalanceSnapshotByAccount(ctx context.Context, accountID int64) (*service.WorkbuddyBalanceSnapshotRow, error) {
	if r == nil || r.db == nil || accountID <= 0 {
		return nil, nil
	}
	var out service.WorkbuddyBalanceSnapshotRow
	err := r.db.QueryRowContext(ctx, `
SELECT id, account_id, realm, remain, total, expiring, sampled_at, granularity
FROM workbuddy_balance_snapshots
WHERE account_id = $1
ORDER BY sampled_at DESC
LIMIT 1
`, accountID).Scan(&out.ID, &out.AccountID, &out.Realm, &out.Remain, &out.Total, &out.Expiring, &out.SampledAt, &out.Granularity)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query latest workbuddy balance snapshot: %w", err)
	}
	return &out, nil
}

func (r *workbuddyCreditRepository) ListBalanceSnapshots(ctx context.Context, since time.Time, realm string, accountID int64) ([]service.WorkbuddyBalanceSnapshotRow, error) {
	if r == nil || r.db == nil {
		return nil, nil
	}
	var conds []string
	var args []any
	idx := 1

	conds = append(conds, fmt.Sprintf("sampled_at >= $%d", idx))
	args = append(args, since)
	idx++

	if realm != "" {
		conds = append(conds, fmt.Sprintf("realm = $%d", idx))
		args = append(args, realm)
		idx++
	}
	if accountID > 0 {
		conds = append(conds, fmt.Sprintf("account_id = $%d", idx))
		args = append(args, accountID)
		idx++
	}

	query := `
SELECT id, account_id, realm, remain, total, expiring, sampled_at, granularity
FROM workbuddy_balance_snapshots
WHERE ` + strings.Join(conds, " AND ") + `
ORDER BY sampled_at ASC
`
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list workbuddy balance snapshots: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]service.WorkbuddyBalanceSnapshotRow, 0)
	for rows.Next() {
		var item service.WorkbuddyBalanceSnapshotRow
		if err := rows.Scan(&item.ID, &item.AccountID, &item.Realm, &item.Remain, &item.Total, &item.Expiring, &item.SampledAt, &item.Granularity); err != nil {
			return nil, fmt.Errorf("scan workbuddy balance snapshot: %w", err)
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *workbuddyCreditRepository) InsertCreditLedger(ctx context.Context, row service.WorkbuddyCreditLedgerRow) error {
	if r == nil || r.db == nil || row.AccountID <= 0 {
		return nil
	}
	ts := row.CreatedAt
	if ts.IsZero() {
		ts = time.Now()
	}
	_, err := r.db.ExecContext(ctx, `
INSERT INTO workbuddy_credit_ledger (account_id, realm, before_credits, after_credits, delta, source, note, measured_credits, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
`, row.AccountID, row.Realm, row.BeforeCredits, row.AfterCredits, row.Delta, row.Source, row.Note, row.MeasuredCredits, ts)
	if err != nil {
		return fmt.Errorf("insert workbuddy credit ledger: %w", err)
	}
	return nil
}

// LatestCreditLedgerByAccount 查询账号最近一条积分变动流水（作为下一次观测的余额基线）。
func (r *workbuddyCreditRepository) LatestCreditLedgerByAccount(ctx context.Context, accountID int64) (*service.WorkbuddyCreditLedgerRow, error) {
	if r == nil || r.db == nil || accountID <= 0 {
		return nil, nil
	}
	var out service.WorkbuddyCreditLedgerRow
	err := r.db.QueryRowContext(ctx, `
SELECT l.id, l.account_id, COALESCE(a.name, ''), l.realm,
       l.before_credits, l.after_credits, l.delta, l.source, l.note, l.measured_credits, l.created_at
FROM workbuddy_credit_ledger l
LEFT JOIN accounts a ON a.id = l.account_id
WHERE l.account_id = $1
ORDER BY l.created_at DESC, l.id DESC
LIMIT 1
`, accountID).Scan(
		&out.ID, &out.AccountID, &out.AccountName, &out.Realm,
		&out.BeforeCredits, &out.AfterCredits, &out.Delta, &out.Source, &out.Note,
		&out.MeasuredCredits, &out.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query latest workbuddy credit ledger: %w", err)
	}
	return &out, nil
}

// SumRequestCredits 汇总账号在 (from, to] 区间内按请求上报的实测积分消耗。
func (r *workbuddyCreditRepository) SumRequestCredits(ctx context.Context, accountID int64, from, to time.Time) (float64, error) {
	if r == nil || r.db == nil || accountID <= 0 {
		return 0, nil
	}
	var total float64
	err := r.db.QueryRowContext(ctx, `
SELECT COALESCE(SUM(credits), 0)
FROM workbuddy_request_credits
WHERE account_id = $1 AND created_at > $2 AND created_at <= $3
`, accountID, from, to).Scan(&total)
	if err != nil {
		return 0, fmt.Errorf("sum workbuddy request credits: %w", err)
	}
	return total, nil
}

func (r *workbuddyCreditRepository) ListCreditLedger(ctx context.Context, q service.WorkbuddyLedgerQuery) ([]service.WorkbuddyCreditLedgerRow, int64, service.WorkbuddyLedgerSummary, error) {
	if r == nil || r.db == nil {
		return nil, 0, service.WorkbuddyLedgerSummary{}, nil
	}
	var conds []string
	var args []any
	idx := 1

	if q.AccountID > 0 {
		conds = append(conds, fmt.Sprintf("l.account_id = $%d", idx))
		args = append(args, q.AccountID)
		idx++
	}
	if q.Realm != "" {
		conds = append(conds, fmt.Sprintf("l.realm = $%d", idx))
		args = append(args, q.Realm)
		idx++
	}
	switch q.Direction {
	case "in":
		conds = append(conds, "l.delta > 0")
	case "out":
		conds = append(conds, "l.delta < 0")
	}
	if q.Source != "" {
		conds = append(conds, fmt.Sprintf("l.source = $%d", idx))
		args = append(args, q.Source)
		idx++
	}
	if q.StartTime != nil {
		conds = append(conds, fmt.Sprintf("l.created_at >= $%d", idx))
		args = append(args, *q.StartTime)
		idx++
	}
	if q.EndTime != nil {
		conds = append(conds, fmt.Sprintf("l.created_at < $%d", idx))
		args = append(args, *q.EndTime)
		idx++
	}

	whereClause := ""
	if len(conds) > 0 {
		whereClause = "WHERE " + strings.Join(conds, " AND ")
	}

	var total int64
	var summary service.WorkbuddyLedgerSummary
	countQuery := `
SELECT COUNT(*),
       COALESCE(SUM(CASE WHEN l.delta > 0 THEN l.delta ELSE 0 END), 0),
       COALESCE(SUM(CASE WHEN l.delta < 0 THEN -l.delta ELSE 0 END), 0),
       COALESCE(SUM(l.delta), 0)
FROM workbuddy_credit_ledger l
` + whereClause
	if err := r.db.QueryRowContext(ctx, countQuery, args...).Scan(&total, &summary.TotalIn, &summary.TotalOut, &summary.Net); err != nil {
		return nil, 0, service.WorkbuddyLedgerSummary{}, fmt.Errorf("count workbuddy credit ledger: %w", err)
	}

	offset := (q.Page - 1) * q.PageSize
	listArgs := append(append([]any{}, args...), q.PageSize, offset)
	listQuery := fmt.Sprintf(`
SELECT l.id, l.account_id, COALESCE(a.name, ''), l.realm,
       l.before_credits, l.after_credits, l.delta, l.source, l.note, l.measured_credits, l.created_at
FROM workbuddy_credit_ledger l
LEFT JOIN accounts a ON a.id = l.account_id
%s
ORDER BY l.created_at DESC, l.id DESC
LIMIT $%d OFFSET $%d
`, whereClause, idx, idx+1)

	rows, err := r.db.QueryContext(ctx, listQuery, listArgs...)
	if err != nil {
		return nil, 0, service.WorkbuddyLedgerSummary{}, fmt.Errorf("list workbuddy credit ledger: %w", err)
	}
	defer func() { _ = rows.Close() }()

	items := make([]service.WorkbuddyCreditLedgerRow, 0)
	for rows.Next() {
		var item service.WorkbuddyCreditLedgerRow
		if err := rows.Scan(
			&item.ID, &item.AccountID, &item.AccountName, &item.Realm,
			&item.BeforeCredits, &item.AfterCredits, &item.Delta,
			&item.Source, &item.Note, &item.MeasuredCredits, &item.CreatedAt,
		); err != nil {
			return nil, 0, service.WorkbuddyLedgerSummary{}, fmt.Errorf("scan workbuddy credit ledger: %w", err)
		}
		items = append(items, item)
	}
	return items, total, summary, rows.Err()
}

// UpsertUsageBatch 在同一事务内批量落库小时聚合桶与单请求积分映射。
func (r *workbuddyCreditRepository) UpsertUsageBatch(ctx context.Context, buckets []service.WorkbuddyCreditUsageBucketRow, credits []service.WorkbuddyRequestCreditRow) error {
	if r == nil || r.db == nil {
		return nil
	}
	if db, ok := r.db.(*sql.DB); ok {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin workbuddy usage batch tx: %w", err)
		}
		defer func() { _ = tx.Rollback() }()
		if err := upsertUsageBatch(ctx, tx, buckets, credits); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit workbuddy usage batch tx: %w", err)
		}
		return nil
	}
	return upsertUsageBatch(ctx, r.db, buckets, credits)
}

func upsertUsageBatch(ctx context.Context, db workbuddyCreditDB, buckets []service.WorkbuddyCreditUsageBucketRow, credits []service.WorkbuddyRequestCreditRow) error {
	for _, row := range buckets {
		if row.AccountID <= 0 {
			continue
		}
		model := row.Model
		if model == "" {
			model = "(unknown)"
		}
		realm := row.Realm
		if realm == "" {
			realm = "cn"
		}
		_, err := db.ExecContext(ctx, `
INSERT INTO workbuddy_credit_usage_hourly (
    bucket_hour, account_id, realm, model,
    requests, prompt_tokens, completion_tokens, cache_read_tokens, total_tokens,
    credits, credit_samples, credit_tokens, updated_at
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, NOW())
ON CONFLICT (bucket_hour, account_id, realm, model) DO UPDATE SET
    requests          = workbuddy_credit_usage_hourly.requests + EXCLUDED.requests,
    prompt_tokens     = workbuddy_credit_usage_hourly.prompt_tokens + EXCLUDED.prompt_tokens,
    completion_tokens = workbuddy_credit_usage_hourly.completion_tokens + EXCLUDED.completion_tokens,
    cache_read_tokens = workbuddy_credit_usage_hourly.cache_read_tokens + EXCLUDED.cache_read_tokens,
    total_tokens      = workbuddy_credit_usage_hourly.total_tokens + EXCLUDED.total_tokens,
    credits           = workbuddy_credit_usage_hourly.credits + EXCLUDED.credits,
    credit_samples    = workbuddy_credit_usage_hourly.credit_samples + EXCLUDED.credit_samples,
    credit_tokens     = workbuddy_credit_usage_hourly.credit_tokens + EXCLUDED.credit_tokens,
    updated_at        = NOW()
`, row.BucketHour, row.AccountID, realm, model,
			row.Requests, row.PromptTokens, row.CompletionTokens, row.CacheReadTokens, row.TotalTokens,
			row.Credits, row.CreditSamples, row.CreditTokens)
		if err != nil {
			return fmt.Errorf("upsert workbuddy hourly usage: %w", err)
		}
	}

	const creditChunkSize = 200
	for start := 0; start < len(credits); start += creditChunkSize {
		end := start + creditChunkSize
		if end > len(credits) {
			end = len(credits)
		}
		values := make([]string, 0, end-start)
		args := make([]any, 0, (end-start)*3)
		idx := 1
		for _, c := range credits[start:end] {
			reqID := strings.TrimSpace(c.RequestID)
			if reqID == "" || c.AccountID <= 0 || c.Credits <= 0 {
				continue
			}
			values = append(values, fmt.Sprintf("($%d, $%d, $%d, NOW())", idx, idx+1, idx+2))
			args = append(args, reqID, c.AccountID, c.Credits)
			idx += 3
		}
		if len(values) == 0 {
			continue
		}
		query := `
INSERT INTO workbuddy_request_credits (request_id, account_id, credits, created_at)
VALUES ` + strings.Join(values, ", ") + `
ON CONFLICT (request_id) DO UPDATE SET credits = EXCLUDED.credits
`
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("upsert workbuddy request credits: %w", err)
		}
	}
	return nil
}

func (r *workbuddyCreditRepository) ListHourlyUsage(ctx context.Context, start, end time.Time, realm string, accountID int64, model string) ([]service.WorkbuddyCreditUsageBucketRow, error) {
	if r == nil || r.db == nil {
		return nil, nil
	}
	var conds []string
	var args []any
	idx := 1

	conds = append(conds, fmt.Sprintf("bucket_hour >= $%d AND bucket_hour < $%d", idx, idx+1))
	args = append(args, start, end)
	idx += 2

	if realm != "" {
		conds = append(conds, fmt.Sprintf("realm = $%d", idx))
		args = append(args, realm)
		idx++
	}
	if accountID > 0 {
		conds = append(conds, fmt.Sprintf("account_id = $%d", idx))
		args = append(args, accountID)
		idx++
	}
	if model != "" {
		conds = append(conds, fmt.Sprintf("model = $%d", idx))
		args = append(args, model)
		idx++
	}

	query := `
SELECT bucket_hour, account_id, realm, model,
       requests, prompt_tokens, completion_tokens, cache_read_tokens, total_tokens,
       credits, credit_samples, credit_tokens
FROM workbuddy_credit_usage_hourly
WHERE ` + strings.Join(conds, " AND ") + `
ORDER BY bucket_hour ASC
`
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list workbuddy hourly usage: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]service.WorkbuddyCreditUsageBucketRow, 0)
	for rows.Next() {
		var item service.WorkbuddyCreditUsageBucketRow
		if err := rows.Scan(
			&item.BucketHour, &item.AccountID, &item.Realm, &item.Model,
			&item.Requests, &item.PromptTokens, &item.CompletionTokens, &item.CacheReadTokens, &item.TotalTokens,
			&item.Credits, &item.CreditSamples, &item.CreditTokens,
		); err != nil {
			return nil, fmt.Errorf("scan workbuddy hourly usage: %w", err)
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *workbuddyCreditRepository) GetRequestCredits(ctx context.Context, requestIDs []string) (map[string]float64, error) {
	result := make(map[string]float64, len(requestIDs))
	if r == nil || r.db == nil || len(requestIDs) == 0 {
		return result, nil
	}
	rows, err := r.db.QueryContext(ctx, `
SELECT request_id, credits
FROM workbuddy_request_credits
WHERE request_id = ANY($1)
`, pq.Array(requestIDs))
	if err != nil {
		return nil, fmt.Errorf("query workbuddy request credits: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var reqID string
		var credits float64
		if err := rows.Scan(&reqID, &credits); err != nil {
			return nil, fmt.Errorf("scan workbuddy request credits: %w", err)
		}
		result[reqID] = credits
	}
	return result, rows.Err()
}

// WithAccountObservationLock 在事务 + 账号级 advisory lock 内执行一次余额观测，
// 回调内的读写复用同一事务连接，多副本并发时按账号串行。
func (r *workbuddyCreditRepository) WithAccountObservationLock(
	ctx context.Context,
	accountID int64,
	fn func(ctx context.Context, txRepo service.WorkbuddyCreditRepository) error,
) error {
	if r == nil || r.db == nil || accountID <= 0 {
		return fn(ctx, r)
	}
	db, ok := r.db.(*sql.DB)
	if !ok {
		// 已处于事务内（理论上不会发生），直接执行避免嵌套事务。
		return fn(ctx, r)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin workbuddy balance observation tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx,
		`SELECT pg_advisory_xact_lock($1::bigint * 4294967296 + $2::bigint)`,
		workbuddyCreditObservationLockNS, accountID,
	); err != nil {
		return fmt.Errorf("acquire workbuddy observation lock: %w", err)
	}
	txRepo := &workbuddyCreditRepository{db: tx}
	if err := fn(ctx, txRepo); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit workbuddy balance observation tx: %w", err)
	}
	return nil
}

// RunCreditRetention 执行观测表降采样（raw → daily）与过期清理。
func (r *workbuddyCreditRepository) RunCreditRetention(
	ctx context.Context,
	now time.Time,
	tz string,
	rawDays, dailyDays, hourlyDays, requestCreditDays int,
) (service.WorkbuddyCreditRetentionResult, error) {
	var out service.WorkbuddyCreditRetentionResult
	if r == nil || r.db == nil {
		return out, nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	if strings.TrimSpace(tz) == "" {
		tz = "UTC"
	}
	if rawDays <= 0 {
		rawDays = 14
	}
	if dailyDays <= 0 {
		dailyDays = 180
	}
	if hourlyDays <= 0 {
		hourlyDays = 180
	}
	if requestCreditDays <= 0 {
		requestCreditDays = 30
	}
	rawCutoff := now.AddDate(0, 0, -rawDays)
	dailyCutoff := now.AddDate(0, 0, -dailyDays)
	hourlyCutoff := now.AddDate(0, 0, -hourlyDays)
	requestCreditCutoff := now.AddDate(0, 0, -requestCreditDays)

	run := func(db workbuddyCreditDB) (service.WorkbuddyCreditRetentionResult, error) {
		var res service.WorkbuddyCreditRetentionResult

		// 1. 把超过 rawDays 的原始快照按「账号 + 本地自然日」降采样为最后一条日级快照。
		rollupRes, err := db.ExecContext(ctx, `
INSERT INTO workbuddy_balance_snapshots (account_id, realm, remain, total, expiring, sampled_at, granularity)
SELECT DISTINCT ON (s.account_id, (s.sampled_at AT TIME ZONE $1::text)::date)
       s.account_id, s.realm, s.remain, s.total, s.expiring, s.sampled_at, 'daily'
FROM workbuddy_balance_snapshots s
WHERE s.granularity = 'raw'
  AND s.sampled_at < $2
  AND s.sampled_at >= $3
  AND NOT EXISTS (
      SELECT 1 FROM workbuddy_balance_snapshots d
      WHERE d.account_id = s.account_id
        AND d.granularity = 'daily'
        AND (d.sampled_at AT TIME ZONE $1::text)::date = (s.sampled_at AT TIME ZONE $1::text)::date
  )
ORDER BY s.account_id, (s.sampled_at AT TIME ZONE $1::text)::date, s.sampled_at DESC, s.id DESC
`, tz, rawCutoff, dailyCutoff)
		if err != nil {
			return res, fmt.Errorf("rollup workbuddy balance snapshots: %w", err)
		}
		res.RolledSnapshots, _ = rollupRes.RowsAffected()

		// 2. 删除过期数据。
		if delRes, err := db.ExecContext(ctx,
			`DELETE FROM workbuddy_balance_snapshots WHERE granularity = 'raw' AND sampled_at < $1`, rawCutoff,
		); err != nil {
			return res, fmt.Errorf("delete raw workbuddy balance snapshots: %w", err)
		} else {
			res.DeletedRawSnapshots, _ = delRes.RowsAffected()
		}
		if delRes, err := db.ExecContext(ctx,
			`DELETE FROM workbuddy_balance_snapshots WHERE granularity = 'daily' AND sampled_at < $1`, dailyCutoff,
		); err != nil {
			return res, fmt.Errorf("delete daily workbuddy balance snapshots: %w", err)
		} else {
			res.DeletedDailySnapshots, _ = delRes.RowsAffected()
		}
		if delRes, err := db.ExecContext(ctx,
			`DELETE FROM workbuddy_credit_usage_hourly WHERE bucket_hour < $1`, hourlyCutoff,
		); err != nil {
			return res, fmt.Errorf("delete workbuddy hourly usage: %w", err)
		} else {
			res.DeletedHourlyRows, _ = delRes.RowsAffected()
		}
		if delRes, err := db.ExecContext(ctx,
			`DELETE FROM workbuddy_request_credits WHERE created_at < $1`, requestCreditCutoff,
		); err != nil {
			return res, fmt.Errorf("delete workbuddy request credits: %w", err)
		} else {
			res.DeletedRequestCredits, _ = delRes.RowsAffected()
		}
		return res, nil
	}

	if db, ok := r.db.(*sql.DB); ok {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return out, fmt.Errorf("begin workbuddy credit retention tx: %w", err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, workbuddyCreditRetentionLockKey); err != nil {
			return out, fmt.Errorf("acquire workbuddy retention lock: %w", err)
		}
		out, err = run(tx)
		if err != nil {
			return out, err
		}
		if err := tx.Commit(); err != nil {
			return out, fmt.Errorf("commit workbuddy credit retention tx: %w", err)
		}
		return out, nil
	}
	return run(r.db)
}
