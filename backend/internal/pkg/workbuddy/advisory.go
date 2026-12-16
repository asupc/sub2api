package workbuddy

import "strings"

// advisory.go 上游「请求被拦截，请重新发送」的建议重发判定。
// 移植自 workbuddy2api-panel internal/upstream/advisory.go（67c18f5 / af93d13）。
// 下列字符串与源文件逐字一致（脚本字节级提取）。

// IsAdvisoryBlock 报告响应体是否为「建议重发」的渠道校验拦截（调用方还需确认 HTTP 400）。
func IsAdvisoryBlock(body string) bool {
	lower := strings.ToLower(body)
	if strings.Contains(lower, "send it again") ||
		strings.Contains(body, "重新发送") || strings.Contains(body, "重新傳送") {
		return true
	}
	if !hasBusinessCode(body, "11-128") && !hasBusinessCode(body, "11128") {
		return false
	}
	return strings.Contains(lower, "request illegal") ||
		strings.Contains(lower, "unapproved channel")
}
