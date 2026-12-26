package workbuddy

import (
	"bytes"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	mathrand "math/rand/v2"
	"net/http"
	"strings"
	"time"
)

// newRandomHex16 生成纯随机 32 位小写 hex（new_hex_id 语义，无版本位约束）。
func newRandomHex16() string {
	b := make([]byte, 16)
	if _, err := cryptorand.Read(b); err == nil {
		return hex.EncodeToString(b)
	}
	return fmt.Sprintf("%016x%016x", mathrand.Uint64()|1, mathrand.Uint64())
}

// NewHexIDV7 生成无连字符 UUIDv7（32 位小写 hex）：
// 前 48 bit 为毫秒时间戳大端，byte[6] 高 4 位为版本 7，byte[8] 高 2 位为 RFC 4122
// variant（10），其余 74 bit 来自 crypto/rand。对齐 trae session_headers.new_hex_id_v7。
func NewHexIDV7() string {
	b := make([]byte, 16)
	if _, err := cryptorand.Read(b); err != nil {
		for i := 0; i < 16; i += 8 {
			v := mathrand.Uint64()
			for j := 0; j < 8; j++ {
				b[i+j] = byte(v >> (8 * j))
			}
		}
	}
	ms := uint64(time.Now().UnixMilli())
	b[0] = byte(ms >> 40)
	b[1] = byte(ms >> 32)
	b[2] = byte(ms >> 24)
	b[3] = byte(ms >> 16)
	b[4] = byte(ms >> 8)
	b[5] = byte(ms)
	b[6] = (b[6] & 0x0f) | 0x70
	b[8] = (b[8] & 0x3f) | 0x80
	return hex.EncodeToString(b)
}

// isHexUUIDv7 报告 s 是否为 32 位无连字符 hex 且 version=7、variant 合法的 UUIDv7。
func isHexUUIDv7(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != 32 || s[12] != '7' || !strings.ContainsRune("89ab", rune(s[16])) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// newUUIDv4Bytes 生成带 RFC 4122 v4/variant 位的 16 字节随机块。
func newUUIDv4Bytes() [16]byte {
	var b [16]byte
	if _, err := cryptorand.Read(b[:]); err != nil {
		v1, v2 := mathrand.Uint64(), mathrand.Uint64()
		for i := 0; i < 8; i++ {
			b[i] = byte(v1 >> (8 * i))
			b[8+i] = byte(v2 >> (8 * i))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return b
}

func hyphenateUUIDBytes(b [16]byte) string {
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// newUUIDv4Hyphenated 生成标准 36 字符小写带连字符 UUIDv4。
func newUUIDv4Hyphenated() string {
	return hyphenateUUIDBytes(newUUIDv4Bytes())
}

// parseCanonicalUUIDv4 解析 36 位带连字符或 32 位纯 hex 的 UUID，若版本号为 4 则返回
// 规范化小写带连字符形式。对齐 trae cn_conversation_id 的 uuid::Uuid::parse_str +
// get_version_num()==4 分支。
func parseCanonicalUUIDv4(s string) (string, bool) {
	s = strings.TrimSpace(s)
	var raw []byte
	var err error
	switch len(s) {
	case 36:
		if s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
			return "", false
		}
		raw, err = hex.DecodeString(s[0:8] + s[9:13] + s[14:18] + s[19:23] + s[24:36])
	case 32:
		raw, err = hex.DecodeString(s)
	default:
		return "", false
	}
	if err != nil || len(raw) != 16 {
		return "", false
	}
	var b [16]byte
	copy(b[:], raw)
	if b[6]>>4 != 4 {
		return "", false
	}
	return hyphenateUUIDBytes(b), true
}

// cnConversationUUIDv4 将 CN 会话标识归一化为 UUIDv4（对齐 trae 81ead15e
// cn_conversation_id / conversation_id_for_region，不采用 f0cb557f 已被推翻的每轮随机口径）：
//   - 入站本身是合法 UUIDv4 → 规范化（小写带连字符）直接沿用；
//   - 其余非空会话 key → SHA-256("cn-conversation|" + key) 前 16 字节 + version=4/variant 位；
//   - 无会话 key（空串）→ 随机 UUIDv4（调用方处理，这里也兜底随机）。
func cnConversationUUIDv4(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return newUUIDv4Hyphenated()
	}
	if u, ok := parseCanonicalUUIDv4(key); ok {
		return u
	}
	sum := sha256.Sum256([]byte(fpCNConvSalt + key))
	var b [16]byte
	copy(b[:], sum[:16])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return hyphenateUUIDBytes(b)
}

// ConversationKeyFromBody 从出站/入站 chat body 提取显式会话标识：
// metadata.conversation_id → metadata.conversationId → conversation_id → conversationId。
// 供网关侧在无显式会话头时提取会话源（普通 OpenAI 客户端跨轮稳定复用）。
func ConversationKeyFromBody(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return ""
	}
	return conversationKeyFromObj(obj)
}

func conversationKeyFromObj(obj map[string]any) string {
	if obj == nil {
		return ""
	}
	if meta, ok := obj["metadata"].(map[string]any); ok {
		for _, k := range []string{"conversation_id", "conversationId"} {
			if v, ok := meta[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	for _, k := range []string{"conversation_id", "conversationId"} {
		if v, ok := obj[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// chatRequestBodySnapshot 非破坏读取 req.Body 的快照（优先 GetBody，否则读尽后原样恢复
// req.Body，供 ChatHeaders 在注入会话头前做 body 会话字段回退解析）。
func chatRequestBodySnapshot(req *http.Request) []byte {
	if req == nil {
		return nil
	}
	if req.GetBody != nil {
		rc, err := req.GetBody()
		if err == nil && rc != nil {
			defer rc.Close()
			b, _ := io.ReadAll(rc)
			return b
		}
	}
	if req.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil && len(raw) == 0 {
		return nil
	}
	req.Body = io.NopCloser(bytes.NewReader(raw))
	return raw
}
