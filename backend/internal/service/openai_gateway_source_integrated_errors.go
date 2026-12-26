package service

// openai_gateway_source_integrated_errors.go 二开新增：源码集成平台
//（workbuddy / qoder）的上游错误分派入口。
//
// 三条 raw CC 路径（/v1/chat/completions、/v1/responses 回退、/v1/messages 回退）
// 的 >=400 错误处理必须统一先问平台专属分类，再回落通用 failover 链：
// 通用链按 OpenAI 语义解读 401/403（鉴权失败 / HTML 豁免 + 计数升级），会把
// qoder 10605 排队（403 信封）误判为鉴权失败触发强制刷新、把 workbuddy WAF 403
// 交 handleOpenAI403 计数升级至永久禁号。此前只有 /v1/chat/completions 主漏斗
// 接入了平台分类，两条 CC 回退路径（Claude Code 的 /v1/messages 落点）遗漏——
// 本文件把分派收敛为单点，三条路径共用。
//
// Trae 接管可明确识别的 4027 工具 Schema 拒绝与 4011 access_rejected 端点级拒绝；
// 其余 HTTP 错误沿用通用链（见 handleTraeUpstreamHTTPError）。

import (
	"context"
	"errors"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/qoder"
	"github.com/gin-gonic/gin"
)

// handleSourceIntegratedUpstreamError 分派源码集成平台的 >=400 上游响应到
// 平台专属处理。handled=false 时继续通用链；handled=true 且 err=nil 时
// 保留既有错误透传。非 nil 错误交 handler：区分可换号错误与选定的请求级拒绝。
func (s *OpenAIGatewayService) handleSourceIntegratedUpstreamError(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	resp *http.Response,
	respBody []byte,
	upstreamMsg string,
	upstreamModel string,
) (bool, error) {
	if account == nil {
		return false, nil
	}
	switch account.Platform {
	case PlatformWorkbuddy:
		handled, failover := s.handleWorkbuddyUpstreamError(ctx, c, account, resp, respBody, upstreamMsg, upstreamModel)
		if failover != nil {
			return handled, failover
		}
		return handled, nil
	case PlatformQoder:
		if rejected := qoder.DetectModelRejection(resp.StatusCode, respBody); rejected != nil {
			return true, markCCPlatformError(c, ccQoderModelRejection(rejected))
		}
		handled, failover := s.handleQoderUpstreamError(ctx, c, account, resp, respBody, upstreamMsg, upstreamModel)
		if failover != nil {
			return handled, failover
		}
		return handled, nil
	case PlatformTrae:
		if rejected := traeToolSchemaRejectionFromHTTP(respBody); rejected != nil {
			return true, markCCPlatformError(c, rejected)
		}
		if handled, err := s.handleTraeUpstreamHTTPError(ctx, c, account, resp, respBody, upstreamMsg); handled {
			return true, err
		}
	}
	return false, nil
}

// CCPlatformError is a source-integrated platform failure whose sanitized response
// must be written by the inbound handler, not by the upstream SSE converter.
type CCPlatformError struct {
	Status        int
	Type          string
	Code          string
	Message       string
	RequestScoped bool
	usage         *OpenAIUsage
}

func (e *CCPlatformError) Error() string { return e.Message }

func ccQoderModelRejection(rejected *qoder.ModelRejectionError) *CCPlatformError {
	return &CCPlatformError{Status: rejected.Status, Type: "invalid_request_error", Code: "upstream_model_rejected",
		Message: "The upstream rejected the requested model. Verify the model ID and try again with a supported model.", RequestScoped: true}
}

func qoderSelectedStreamError(err error) error {
	var rejected *qoder.ModelRejectionError
	switch {
	case errors.As(err, &rejected):
		return ccQoderModelRejection(rejected)
	case errors.Is(err, qoder.ErrEmptyUpstreamStream):
		return &CCPlatformError{Status: http.StatusBadGateway, Type: "upstream_error", Code: "upstream_empty_stream",
			Message: "The upstream returned an empty response stream."}
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	}
	return nil
}

func markCCPlatformError(c *gin.Context, err error) error {
	var selected *CCPlatformError
	if errors.As(err, &selected) && selected.RequestScoped {
		MarkOpsRequestScopedError(c, selected.Type)
	}
	return err
}
