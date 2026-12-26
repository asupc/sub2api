package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/trae"
)

// TraeOpsService 是 trae 平台的运营任务调度器（克隆 CNProviderBalanceCheckService
// 的 Start/Stop/runOnce + ticker 骨架），任务注册表：
//   - checkin         每日 09 点签到（账号时区）；
//   - credits_monitor 每日 10 点积分到期监控：临期 14 天内写
//     extra["trae_quota"]["expiring_soon"]=true 并告警；
//   - usage_refresh   每 6 小时刷新积分快照到 extra["trae_quota"]。
//
// credits_monitor / usage_refresh 与手动查询共用 storeTraeQuotaSnapshot：快照落库后
// 顺带做 trae_no_credit 恢复判定（积分恢复即解冻），三条路径语义只有一份。
// 三个任务全部 IncludeDisabled：积分耗尽罚停后账号不再是 active，若跳过它就再也
// 没有恢复入口（签到 / 积分刷新正是解冻通道，与 qoder/workbuddy 同款口径）。
//
// 手动触发与状态记录复用 platform_ops.go 的共享基建（账号锁 / ops_state / 退避）；
// 构造时经 RegisterPlatformOpsRunner 自注册，通用 /admin/platform-ops 端点按
// 平台分派到本服务。
type TraeOpsService struct {
	accountRepo  AccountRepository
	oauthService *TraeOAuthService
	// settings 平台级任务调度配置存取（nil = 未配置，全部沿用默认）。
	settings platformOpsSettingStore
	interval time.Duration
	tasks    []PlatformOpsTask

	stopCh   chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

// traeOpsScanInterval 是调度扫描周期（任务自身的触发节奏由 Hours / Interval 决定）。
const traeOpsScanInterval = 10 * time.Minute

// NewTraeOpsService 构造 trae 运营任务服务。interval <= 0 时 Start() 直接返回
// （不启动），便于测试与按需关闭。
func NewTraeOpsService(accountRepo AccountRepository, oauthService *TraeOAuthService, settings SettingRepository, interval time.Duration) *TraeOpsService {
	s := &TraeOpsService{
		accountRepo:  accountRepo,
		oauthService: oauthService,
		settings:     settings,
		interval:     interval,
		stopCh:       make(chan struct{}),
	}
	s.tasks = []PlatformOpsTask{
		{ID: "checkin", Platform: PlatformTrae, Name: "每日签到", Hours: []int{9}, IncludeDisabled: true, RunOne: s.runCheckin},
		{ID: "credits_monitor", Platform: PlatformTrae, Name: "积分到期监控", Hours: []int{10}, IncludeDisabled: true, RunOne: s.runCreditsMonitor},
		{ID: "usage_refresh", Platform: PlatformTrae, Name: "积分额度刷新", Interval: 6 * time.Hour, IncludeDisabled: true, RunOne: s.runUsageRefresh},
	}
	RegisterPlatformOpsRunner(s)
	return s
}

// Platform 实现 PlatformOpsRunner。
func (s *TraeOpsService) Platform() string { return PlatformTrae }

// Tasks 实现 PlatformOpsRunner。
func (s *TraeOpsService) Tasks() []PlatformOpsTask { return s.tasks }

// RunAccountTask 对已加载的账号执行指定任务（含账号锁与 ops_state 记录）。
func (s *TraeOpsService) RunAccountTask(ctx context.Context, account *Account, taskID string) error {
	for _, task := range s.tasks {
		if task.ID == taskID {
			return RunPlatformOpsTask(ctx, s.accountRepo, task, account)
		}
	}
	return fmt.Errorf("unknown trae ops task %q", taskID)
}

// Start 启动周期调度；依赖缺失或 interval <= 0 时不启动。
func (s *TraeOpsService) Start() {
	if s == nil || s.accountRepo == nil || s.interval <= 0 {
		return
	}
	log.Printf("[TraeOps] started (scan_interval=%s)", s.interval)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(s.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				s.runOnce()
			case <-s.stopCh:
				return
			}
		}
	}()
}

// Stop 停止调度（可安全多次调用）。
func (s *TraeOpsService) Stop() {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() {
		close(s.stopCh)
	})
	s.wg.Wait()
}

// runOnce 扫描全部 trae 账号并执行到期任务。
func (s *TraeOpsService) runOnce() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	accounts, err := s.accountRepo.ListByPlatform(ctx, PlatformTrae)
	if err != nil {
		log.Printf("[TraeOps] list trae accounts failed: %v", err)
		return
	}
	now := time.Now()
	opsConfigs := LoadPlatformOpsTaskConfigs(ctx, s.settings, PlatformTrae)
	for i := range accounts {
		account := &accounts[i]
		loc := platformOpsTimezone(account)
		for _, task := range s.tasks {
			// 默认只跑激活账号；trae 的三个任务均 IncludeDisabled（见任务注册表
			// 注释：它们是 trae_no_credit 罚停的唯一恢复入口）。
			if !task.IncludeDisabled && !account.IsActive() {
				continue
			}
			// 平台级任务配置：禁用仅停自动调度（手动执行不受影响）；时刻/间隔覆盖默认。
			if !PlatformOpsTaskAutoEnabled(opsConfigs, task.ID) {
				continue
			}
			task = ApplyPlatformOpsTaskConfig(task, opsConfigs)
			if !traeOpsTaskDue(task, LoadOpsState(account, task.ID), now, loc, account.ID) {
				continue
			}
			if runErr := RunPlatformOpsTask(ctx, s.accountRepo, task, account); runErr != nil {
				log.Printf("[TraeOps] account %d task %s failed: %v", account.ID, task.ID, runErr)
			}
		}
	}
}

// traeOpsTaskDue 判定任务是否到期：
//   - Hours 任务：当天触发点已到且上次成功早于该触发点；
//   - Interval 任务：距上次执行满一个周期；
//   - 退避顺延（entry.NextRun）优先于以上两条。
func traeOpsTaskDue(task PlatformOpsTask, entry OpsStateEntry, now time.Time, loc *time.Location, accountIDOpt ...int64) bool {
	if !entry.NextRun.IsZero() && now.Before(entry.NextRun) {
		return false
	}
	if len(task.Hours) > 0 {
		local := now.In(loc)
		accountKey := ""
		if len(accountIDOpt) > 0 && accountIDOpt[0] > 0 {
			accountKey = strconv.FormatInt(accountIDOpt[0], 10)
		}
		spreadMin := opsDailyJitterSpreadMinutes()
		var lastScheduled time.Time
		for _, hour := range task.Hours {
			t := time.Date(local.Year(), local.Month(), local.Day(), hour, 0, 0, 0, loc)
			if spreadMin > 0 && accountKey != "" {
				t = jitteredSlotOnDate(accountKey, task.ID, local, hour, spreadMin, loc)
			}
			if !t.After(now) && t.After(lastScheduled) {
				lastScheduled = t
			}
		}
		if lastScheduled.IsZero() {
			return false
		}
		return entry.LastOK.Before(lastScheduled)
	}
	if task.Interval > 0 {
		if entry.LastRun.IsZero() {
			return true
		}
		return now.Sub(entry.LastRun) >= task.Interval
	}
	return false
}

// traeCheckinTerminalKey 当日签到终态在 account.extra 中的键。
const traeCheckinTerminalKey = "trae_checkin_terminal"

// traeCheckinTerminal 记录当日签到终态（done / ineligible），同日后续运行直接短路。
type traeCheckinTerminal struct {
	Date         string `json:"date"`
	State        string `json:"state"`
	Code         int64  `json:"code"`
	Message      string `json:"message"`
	DeviceSource string `json:"device_source,omitempty"`
	Credits      int64  `json:"credits,omitempty"`
	Reason       string `json:"reason,omitempty"`
	RecordedAt   string `json:"recorded_at,omitempty"`
}

// loadTraeCheckinTerminal 从 account.extra 读取签到终态（缺失/非法返回 nil）。
func loadTraeCheckinTerminal(account *Account) *traeCheckinTerminal {
	if account == nil || account.Extra == nil {
		return nil
	}
	value, ok := account.Extra[traeCheckinTerminalKey]
	if !ok || value == nil {
		return nil
	}
	if terminal, ok := value.(*traeCheckinTerminal); ok {
		return terminal
	}
	blob, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var terminal traeCheckinTerminal
	if err := json.Unmarshal(blob, &terminal); err != nil {
		return nil
	}
	if terminal.Date == "" || terminal.State == "" {
		return nil
	}
	return &terminal
}

// saveTraeCheckinTerminal 落盘当日签到终态（best-effort：失败只记日志，不影响签到结果）。
func saveTraeCheckinTerminal(ctx context.Context, repo AccountRepository, account *Account, terminal traeCheckinTerminal) {
	if account == nil {
		return
	}
	if account.Extra == nil {
		account.Extra = make(map[string]any)
	}
	account.Extra[traeCheckinTerminalKey] = terminal
	if repo == nil {
		return
	}
	blob, err := json.Marshal(terminal)
	if err != nil {
		return
	}
	var raw map[string]any
	if err := json.Unmarshal(blob, &raw); err != nil {
		return
	}
	if err := repo.UpdateExtra(ctx, account.ID, map[string]any{traeCheckinTerminalKey: raw}); err != nil {
		log.Printf("[TraeOps] account %d 保存签到终态失败: %v", account.ID, err)
	}
}

// clearTraeCheckinTerminal 清除账号当日签到终态（手动解除错误 / 重置时调用）。
func clearTraeCheckinTerminal(ctx context.Context, repo AccountRepository, account *Account) {
	if account == nil {
		return
	}
	if account.Extra != nil {
		delete(account.Extra, traeCheckinTerminalKey)
	}
	if repo == nil {
		return
	}
	if err := repo.UpdateExtra(ctx, account.ID, map[string]any{traeCheckinTerminalKey: nil}); err != nil {
		log.Printf("[TraeOps] account %d 清除签到终态失败: %v", account.ID, err)
	}
}

// traeCheckinToday 返回账号运营时区的本地日期字符串。
func traeCheckinToday(account *Account) string {
	return time.Now().In(platformOpsTimezone(account)).Format("2006-01-02")
}

// traeAccountSharedDevice 判断账号存储的设备号是否被同变体其它 Trae 账号共用
// （icube-dc 是机器级设备号，多账号共享同一 x-device-id 会被上游按设备限签）。
// 列表查询失败时按「不共享」处理，避免误伤正常签到。
func (s *TraeOpsService) traeAccountSharedDevice(ctx context.Context, account *Account, creds *trae.Credentials) bool {
	if account == nil || creds == nil || s.accountRepo == nil {
		return false
	}
	stored := strings.TrimSpace(account.GetCredential("device_id"))
	if stored == "" {
		return false
	}
	variant := creds.Variant
	accounts, err := s.accountRepo.ListByPlatform(ctx, PlatformTrae)
	if err != nil {
		log.Printf("[TraeOps] account %d 查询同平台账号失败（跳过共享设备判定）: %v", account.ID, err)
		return false
	}
	for i := range accounts {
		other := &accounts[i]
		if other.ID == account.ID {
			continue
		}
		if strings.TrimSpace(other.GetCredential("variant")) != variant {
			continue
		}
		if strings.TrimSpace(other.GetCredential("device_id")) == stored {
			return true
		}
	}
	return false
}

// runCheckin 每日签到（源 checkin.rs 三态语义）：
//  1. 同日已落终态（done / ineligible）直接短路，不再请求上游；
//  2. 预检 checked_in=true → done 终态（已签）；
//  3. claim（体 {"req_source":1}）：
//     - 9095 → done；9074 → ineligible（当日不再重试）；
//     - code=0 必须再读回 status，仅 checked_in=true 才算成功（done）；
//     checked_in=false → ineligible；读回失败/缺失 → 失败但不落终态（可重试）；
//     - 其它业务码沿用原有等效成功/失败分类。
func (s *TraeOpsService) runCheckin(ctx context.Context, account *Account) (string, error) {
	creds, client, err := s.traeClient(account)
	if err != nil {
		return "", err
	}
	variant := creds.VariantOf()
	today := traeCheckinToday(account)
	if terminal := loadTraeCheckinTerminal(account); terminal != nil && terminal.Date == today {
		if terminal.State == trae.CheckinTerminalDone {
			if msg := strings.TrimSpace(terminal.Message); msg != "" {
				return msg, nil
			}
			return "今日已签到", nil
		}
		return "", fmt.Errorf("今日签到不可用（%s）：%s", terminal.State, terminal.Message)
	}

	shared := s.traeAccountSharedDevice(ctx, account, creds)
	if shared {
		log.Printf("[TraeOps] account %d 的设备号被同变体其它账号共用，签到回落逐账号派生设备", account.ID)
	}
	device, deviceSource := trae.ResolveCheckinDevice(creds.UID, creds.DeviceID, shared)
	recordedAt := time.Now().Format(time.RFC3339)

	var probeCredits int64
	if status, statErr := trae.CheckinStatus(ctx, client, variant, creds.JWT, device); statErr == nil && status.OK() {
		probeCredits = status.Credits
		if status.CheckedIn {
			message := strings.TrimSpace(status.Message)
			if message == "" {
				message = "今日已签到"
			}
			saveTraeCheckinTerminal(ctx, s.accountRepo, account, traeCheckinTerminal{
				Date:         today,
				State:        trae.CheckinTerminalDone,
				Code:         status.Code,
				Message:      message,
				DeviceSource: deviceSource,
				Credits:      status.Credits,
				Reason:       "precheck_checked_in",
				RecordedAt:   recordedAt,
			})
			return message, nil
		}
	}

	claim, err := trae.CheckinClaim(ctx, client, variant, creds.JWT, device)
	if err != nil {
		return "", err
	}
	switch {
	case claim.HasCode && claim.Code == trae.CheckinCodeAlready:
		credits := claim.EffectiveCredits(probeCredits)
		message := strings.TrimSpace(claim.Message)
		if message == "" {
			message = "今日已签到（9095）"
		}
		saveTraeCheckinTerminal(ctx, s.accountRepo, account, traeCheckinTerminal{
			Date:         today,
			State:        trae.CheckinTerminalDone,
			Code:         trae.CheckinCodeAlready,
			Message:      message,
			DeviceSource: deviceSource,
			Credits:      credits,
			Reason:       "9095",
			RecordedAt:   recordedAt,
		})
		return message, nil
	case claim.HasCode && claim.Code == trae.CheckinCodeDeviceRejected:
		upstream := strings.TrimSpace(claim.Message)
		if upstream == "" {
			upstream = "无上游文案"
		}
		message := fmt.Sprintf("设备被上游拒绝（9074）：%s。当日不再重试；请确认使用客户端同一账号的 15 位设备后，次日再试。", upstream)
		saveTraeCheckinTerminal(ctx, s.accountRepo, account, traeCheckinTerminal{
			Date:         today,
			State:        trae.CheckinTerminalIneligible,
			Code:         trae.CheckinCodeDeviceRejected,
			Message:      message,
			DeviceSource: deviceSource,
			Credits:      claim.EffectiveCredits(0),
			Reason:       "9074",
			RecordedAt:   recordedAt,
		})
		return "", fmt.Errorf("%s", message)
	case claim.OK():
		// B06：code=0 只代表 claim 被受理，必须再读回 status 且 checked_in==true 才算成功。
		var postCheckedIn *bool
		if readback, rbErr := trae.CheckinStatus(ctx, client, variant, creds.JWT, device); rbErr == nil && readback.OK() && readback.HasCheckedIn {
			value := readback.CheckedIn
			postCheckedIn = &value
		}
		credits := claim.EffectiveCredits(probeCredits)
		if postCheckedIn != nil && *postCheckedIn {
			message := strings.TrimSpace(claim.Message)
			if message == "" {
				message = "签到成功"
			}
			saveTraeCheckinTerminal(ctx, s.accountRepo, account, traeCheckinTerminal{
				Date:         today,
				State:        trae.CheckinTerminalDone,
				Code:         0,
				Message:      message,
				DeviceSource: deviceSource,
				Credits:      credits,
				Reason:       "claimed",
				RecordedAt:   recordedAt,
			})
			return message, nil
		}
		upstream := strings.TrimSpace(claim.Message)
		if upstream == "" {
			upstream = "（空）"
		}
		if postCheckedIn != nil && !*postCheckedIn {
			message := fmt.Sprintf("claim 返回 code=0 但签到状态未翻转（checked_in=false），按未成功处理；上游 message: %s", upstream)
			saveTraeCheckinTerminal(ctx, s.accountRepo, account, traeCheckinTerminal{
				Date:         today,
				State:        trae.CheckinTerminalIneligible,
				Code:         0,
				Message:      message,
				DeviceSource: deviceSource,
				Credits:      credits,
				Reason:       "status_not_flipped",
				RecordedAt:   recordedAt,
			})
			return "", fmt.Errorf("%s", message)
		}
		return "", fmt.Errorf("claim 返回 code=0 但签到状态读回失败/缺失，无法确认成功，按未成功处理（不重复 claim）；上游 message: %s", upstream)
	}

	if traeCheckinBusinessSuccess(claim) {
		if msg := strings.TrimSpace(claim.Message); msg != "" {
			return msg, nil
		}
		return "签到成功", nil
	}
	return "", fmt.Errorf("签到失败: HTTP %d code=%d has_code=%v: %s", claim.HTTPStatus, claim.Code, claim.HasCode, claim.Message)
}

// traeCheckinBusinessSuccess 判定签到 claim 的业务性「等效成功」（重复签到 /
// 套餐限额等不会因重试改变的结局，不计为故障）。
func traeCheckinBusinessSuccess(claim *trae.ClaimResult) bool {
	if claim == nil || claim.HTTPStatus != 200 {
		return false
	}
	if claim.Code == 1005 {
		return true
	}
	message := strings.ToLower(claim.Message)
	return strings.Contains(message, "already") || strings.Contains(claim.Message, "已签") || strings.Contains(message, "repeat")
}

// runUsageRefresh 刷新积分快照到 extra["trae_quota"]。
func (s *TraeOpsService) runUsageRefresh(ctx context.Context, account *Account) (string, error) {
	_, err := storeTraeQuotaSnapshot(ctx, s.accountRepo, account)
	return "", err
}

// runCreditsMonitor 积分到期监控：刷新快照并对临期（14 天内到期）的账号打
// expiring_soon 标记 + 告警日志。顺带完成 trae_no_credit 的恢复判定——走
// storeTraeQuotaSnapshot 而不是自己再查一遍上游，避免两条路径的恢复语义漂移。
func (s *TraeOpsService) runCreditsMonitor(ctx context.Context, account *Account) (string, error) {
	entitlements, err := storeTraeQuotaSnapshot(ctx, s.accountRepo, account)
	if err != nil {
		return "", err
	}
	expiring := traeEntitlementsExpiring(entitlements)
	if err := writeTraeQuotaExtra(ctx, s.accountRepo, account, entitlements, map[string]any{
		"expiring_soon": expiring,
	}); err != nil {
		return "", err
	}
	if expiring {
		log.Printf("[TraeOps] account %d 积分临期告警：%d 天内到期（expiring_soon=true）", account.ID, traeExpiringSoonDays)
		return fmt.Sprintf("积分临期：%d 天内到期", traeExpiringSoonDays), nil
	}
	return "", nil
}

// traeEntitlementsExpiring 是否存在临期且未过期的积分包（窗口见
// pkg/trae 的 expiringSoonWindow，当前 14 天）。
func traeEntitlementsExpiring(entitlements *trae.Entitlements) bool {
	if entitlements == nil {
		return false
	}
	for _, pack := range entitlements.Packages {
		if pack.ExpiringSoon && !pack.Expired {
			return true
		}
	}
	return false
}

// traeExpiringSoonDays 「临期」窗口的天数（仅用于文案；判据在 pkg/trae）。
// 与 WorkBuddy 统一为 7 天（trae-workbuddy-switch 25f5982）。
const traeExpiringSoonDays = 7

// traeClient 解析账号凭据并构造带账号代理的 HTTP 客户端。
func (s *TraeOpsService) traeClient(account *Account) (*trae.Credentials, *http.Client, error) {
	creds, err := traeAccountCredentials(account)
	if err != nil {
		return nil, nil, err
	}
	client, err := traeHTTPClient(traeAccountProxyURL(account))
	if err != nil {
		return nil, nil, err
	}
	return creds, client, nil
}
