package service

import (
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOpsDailyJitterOffsetDeterministicAndBounded(t *testing.T) {
	task := PlatformOpsTask{ID: "checkin", Hours: []int{9}}
	distinct := map[int]bool{}
	for id := 1; id <= 100; id++ {
		key := strconv.Itoa(id)
		off1 := accountDailyJitterOffsetMin(key, task.ID, 2026, time.December, 26, 9, 30)
		off2 := accountDailyJitterOffsetMin(key, task.ID, 2026, time.December, 26, 9, 30)
		require.Equal(t, off1, off2, "同参数偏移必须确定")
		require.GreaterOrEqual(t, off1, 0)
		require.LessOrEqual(t, off1, 30)
		distinct[off1] = true

		// 次日偏移变化但仍在窗口内。
		nextDay := accountDailyJitterOffsetMin(key, task.ID, 2026, time.December, 27, 9, 30)
		require.GreaterOrEqual(t, nextDay, 0)
		require.LessOrEqual(t, nextDay, 30)
	}
	require.Greater(t, len(distinct), 15, "不同账号应分散到不同分钟，避免整点齐发")
}

func TestLatestJitteredDailySlotBoundsAndFallback(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	task := PlatformOpsTask{ID: "checkin", Hours: []int{9, 21}}

	// 09:05 时刻，只有偏移 <=5 的账号已到今日 09 点槽，否则回退昨夜 21 点槽。
	now := time.Date(2026, 12, 26, 9, 5, 0, 0, loc)
	for id := 1; id <= 50; id++ {
		key := strconv.Itoa(id)
		slot := latestJitteredDailySlot(key, task.ID, now, task.Hours, loc, 30)
		require.False(t, slot.After(now), "返回触发点不应晚于 now")
		if slot.Day() == now.Day() {
			off := accountDailyJitterOffsetMin(key, task.ID, 2026, time.December, 26, 9, 30)
			require.Equal(t, 9, slot.Hour())
			require.Equal(t, off, slot.Minute())
			require.LessOrEqual(t, off, 5)
		} else {
			require.Equal(t, 25, slot.Day(), "今日 09 点槽未到时回退昨日 21 点槽")
			require.Equal(t, 21, slot.Hour())
			off := accountDailyJitterOffsetMin(key, task.ID, 2026, time.December, 25, 21, 30)
			require.Equal(t, off, slot.Minute())
		}
	}

	// 关闭抖动或缺稳定 ID 时完全等于 latestDailySlot 整点行为。
	now11 := time.Date(2026, 12, 26, 11, 0, 0, 0, loc)
	require.Equal(t, latestDailySlot(now11, task.Hours, loc), latestJitteredDailySlot("42", task.ID, now11, task.Hours, loc, 0))
	require.Equal(t, latestDailySlot(now11, task.Hours, loc), latestJitteredDailySlot("", task.ID, now11, task.Hours, loc, 30))
	require.Equal(t, time.Date(2026, 12, 26, 9, 0, 0, 0, loc),
		latestJitteredDailySlot("42", task.ID, now11, task.Hours, loc, 0))

	// Trae due 判定：未到该账号自己的抖动时刻不触发，过了才触发；NextRun 退避优先。
	taskTrae := PlatformOpsTask{ID: "trae_checkin", Hours: []int{9}}
	slotToday := jitteredSlotOnDate("987654", taskTrae.ID, now11, 9, 30, loc)
	require.False(t, traeOpsTaskDue(taskTrae, OpsStateEntry{}, slotToday.Add(-time.Minute), loc, 987654))
	require.True(t, traeOpsTaskDue(taskTrae, OpsStateEntry{}, slotToday.Add(time.Second), loc, 987654))
	require.False(t, traeOpsTaskDue(taskTrae, OpsStateEntry{NextRun: slotToday.Add(20 * time.Minute)}, slotToday.Add(time.Second), loc, 987654))
	// 不传账号 ID 保持整点语义（兼容既有单测）。
	require.True(t, traeOpsTaskDue(taskTrae, OpsStateEntry{}, time.Date(2026, 12, 26, 9, 0, 0, 0, loc), loc))
}
