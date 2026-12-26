package trae

import (
	"os"
	"strings"
)

// effort.go 移植自 trae-workbuddy-switch crates/buddy-switch-gateway/src/trae/effort.rs
// 的推理档位映射纯函数（issue #127 / #154 C02 / #310）。
// 二开侧由 service 层提供模型声明的档位列表（SupportedReasoningLevels）与默认档
// （DefaultReasoningLevel）调用，pkg 层不读客户端本地数据库。

// ReasoningEffortInjectionEnabled 报告思考档位注入是否开启（默认开启；
// BUDDY_SWITCH_TRAE_REASONING_EFFORT 为 0/off/false/no（忽略大小写）时关闭）。
func ReasoningEffortInjectionEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(v3EnvReasoningEffort))) {
	case "0", "off", "false", "no":
		return false
	default:
		return true
	}
}

// traeRank 档位名 → 强度序（0 最弱）；未收录的档位返回 false（不猜）。
func traeRank(name string) (int, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "off":
		return 0, true
	case "minimal":
		return 1, true
	case "light", "low":
		return 2, true
	case "medium":
		return 3, true
	case "high":
		return 4, true
	case "extra_high", "xhigh":
		return 5, true
	case "max":
		return 6, true
	default:
		return 0, false
	}
}

// MapReasoningEffortLevel 把请求档位映射到模型自身声明的档位列表（源 map_effort_for_entry）。
//
// 规则：
//  1. 与 declared 中某项大小写不敏感精确命中 ⇒ 返回声明里的原写法；
//  2. 请求为 medium 且 defaultEffort 非空、且（大小写不敏感）出现在 declared 内 ⇒ 返回该默认档的声明写法；
//  3. 其余走强度序：取「不高于请求档的最高声明档」，若所有已识别声明档都更高则取最低档；
//     请求档位不在词表 / 为空、declared 为空、或 declared 中没有可识别的档位 ⇒ ("", false)。
func MapReasoningEffortLevel(requestEffort string, declared []string, defaultEffort string) (string, bool) {
	trimmed := strings.TrimSpace(requestEffort)
	if trimmed == "" || len(declared) == 0 {
		return "", false
	}
	for _, effort := range declared {
		if strings.EqualFold(effort, trimmed) {
			return effort, true
		}
	}
	if strings.EqualFold(trimmed, "medium") {
		defTrimmed := strings.TrimSpace(defaultEffort)
		if defTrimmed != "" {
			for _, effort := range declared {
				if strings.EqualFold(effort, defTrimmed) {
					return effort, true
				}
			}
		}
	}

	requestRank, ok := traeRank(trimmed)
	if !ok {
		return "", false
	}
	bestBelow := -1
	bestBelowIdx := -1
	lowest := -1
	lowestIdx := -1
	for i, effort := range declared {
		rank, ranked := traeRank(effort)
		if !ranked {
			continue
		}
		if rank <= requestRank && (bestBelowIdx < 0 || rank > bestBelow) {
			bestBelow = rank
			bestBelowIdx = i
		}
		if lowestIdx < 0 || rank < lowest {
			lowest = rank
			lowestIdx = i
		}
	}
	if bestBelowIdx >= 0 {
		return declared[bestBelowIdx], true
	}
	if lowestIdx >= 0 {
		return declared[lowestIdx], true
	}
	return "", false
}
