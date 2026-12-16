// shape.go 大请求体图片整形（移植自 workbuddy2api-panel internal/server/shape.go，
// 67c18f5 / af93d13）。默认关闭（WB2A_SHAPE_MAX_BYTES <= 0 时零分配返回原 body）。
//
// 客户端每轮重发整段对话与全部 base64 图片：图片 token 小、不触发上下文压缩，但
// 字节数只涨不跌，最终撞上游请求体上限。只动 messages[].content[] 的 image_url 节点：
//  1. 同内容（按 URL sha1）只留最新一份；
//  2. 只保留最新 N 张（默认 64）；
//  3. 仍超字节预算从最旧图换成文字占位；
//  4. 丢光仍超预算 → OverBudget，由调用方返回 413。
package workbuddy

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"os"
	"strconv"
	"strings"
)

// ShapeOptions 整形参数；零值关闭。
type ShapeOptions struct {
	MaxBytes  int64
	MaxImages int
}

const defaultShapeMaxImages = 64

const (
	shapeImagePlaceholder        = `{"type":"text","text":"[image omitted by gateway: request body over byte budget]"}`
	shapeEmptyContentPlaceholder = `{"type":"text","text":"[image omitted by gateway]"}`
)

// Enabled 报告整形开关是否打开。
func (o ShapeOptions) Enabled() bool { return o.MaxBytes > 0 }

// ShapeOptionsFromEnv 从 WB2A_SHAPE_MAX_BYTES / WB2A_SHAPE_MAX_IMAGES 读取参数。
func ShapeOptionsFromEnv() ShapeOptions {
	var o ShapeOptions
	if v := strings.TrimSpace(os.Getenv("WB2A_SHAPE_MAX_BYTES")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			o.MaxBytes = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("WB2A_SHAPE_MAX_IMAGES")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			o.MaxImages = n
		}
	}
	if o.MaxImages <= 0 {
		o.MaxImages = defaultShapeMaxImages
	}
	return o
}

// ShapeResult 一次整形的统计。
type ShapeResult struct {
	ImagesBefore int
	ImagesAfter  int
	Deduped      int
	Dropped      int
	Evicted      int
	OverBudget   bool
	BytesBefore  int
	BytesAfter   int
}

// Changed 报告本次整形是否改动 body。
func (r ShapeResult) Changed() bool { return r.Deduped+r.Dropped+r.Evicted > 0 }

func imageURLKey(part json.RawMessage) (string, bool) {
	var p struct {
		Type     string `json:"type"`
		ImageURL struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if json.Unmarshal(part, &p) != nil {
		return "", false
	}
	if p.Type != "image_url" || p.ImageURL.URL == "" {
		return "", false
	}
	sum := sha1.Sum([]byte(p.ImageURL.URL))
	return hex.EncodeToString(sum[:]), true
}

// ShapeChatBody 按 opts 整形 chat 请求体；非 JSON / 无 messages 原样返回。
func ShapeChatBody(body []byte, opts ShapeOptions) ([]byte, ShapeResult) {
	res := ShapeResult{BytesBefore: len(body), BytesAfter: len(body)}
	if !opts.Enabled() {
		return body, res
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil {
		return body, res
	}
	rawMsgs, ok := top["messages"]
	if !ok {
		return body, res
	}
	var msgs []json.RawMessage
	if json.Unmarshal(rawMsgs, &msgs) != nil || len(msgs) == 0 {
		return body, res
	}

	msgObjs := make([]map[string]json.RawMessage, len(msgs))
	parts := make([][]json.RawMessage, len(msgs))
	for i, m := range msgs {
		var obj map[string]json.RawMessage
		if json.Unmarshal(m, &obj) != nil {
			continue
		}
		c, ok := obj["content"]
		if !ok {
			continue
		}
		var ps []json.RawMessage
		if json.Unmarshal(c, &ps) != nil {
			continue
		}
		msgObjs[i], parts[i] = obj, ps
	}

	type imageRef struct{ msg, part int }
	var refs []imageRef
	keys := map[imageRef]string{}
	for i := range msgs {
		for j, p := range parts[i] {
			if key, ok := imageURLKey(p); ok {
				ref := imageRef{i, j}
				refs = append(refs, ref)
				keys[ref] = key
			}
		}
	}
	res.ImagesBefore = len(refs)
	if len(refs) == 0 {
		res.OverBudget = len(body) > int(opts.MaxBytes)
		return body, res
	}

	keep := make([][]bool, len(msgs))
	for i := range parts {
		keep[i] = make([]bool, len(parts[i]))
		for j := range keep[i] {
			keep[i][j] = true
		}
	}

	seen := map[string]bool{}
	for k := len(refs) - 1; k >= 0; k-- {
		key := keys[refs[k]]
		if seen[key] {
			keep[refs[k].msg][refs[k].part] = false
			res.Deduped++
			continue
		}
		seen[key] = true
	}

	limit := opts.MaxImages
	if limit <= 0 {
		limit = defaultShapeMaxImages
	}
	kept := 0
	for _, ref := range refs {
		if keep[ref.msg][ref.part] {
			kept++
		}
	}
	for _, ref := range refs {
		if kept <= limit {
			break
		}
		if !keep[ref.msg][ref.part] {
			continue
		}
		keep[ref.msg][ref.part] = false
		kept--
		res.Dropped++
	}

	render := func() []byte {
		out := make([]json.RawMessage, 0, len(msgs))
		for i, m := range msgs {
			if msgObjs[i] == nil {
				out = append(out, m)
				continue
			}
			np := make([]json.RawMessage, 0, len(parts[i]))
			for j, p := range parts[i] {
				if keep[i][j] {
					np = append(np, p)
				}
			}
			if len(np) == 0 {
				np = append(np, json.RawMessage(shapeEmptyContentPlaceholder))
			}
			cb, err := json.Marshal(np)
			if err != nil {
				out = append(out, m)
				continue
			}
			msgObjs[i]["content"] = cb
			mb, err := json.Marshal(msgObjs[i])
			if err != nil {
				out = append(out, m)
				continue
			}
			out = append(out, mb)
		}
		mb, err := json.Marshal(out)
		if err != nil {
			return body
		}
		top["messages"] = mb
		nb, err := json.Marshal(top)
		if err != nil {
			return body
		}
		return nb
	}

	out := render()
	if opts.MaxBytes > 0 {
		evicted := map[imageRef]bool{}
		for len(out) > int(opts.MaxBytes) {
			replaced := false
			for _, ref := range refs {
				if !keep[ref.msg][ref.part] || evicted[ref] {
					continue
				}
				parts[ref.msg][ref.part] = json.RawMessage(shapeImagePlaceholder)
				evicted[ref] = true
				res.Evicted++
				replaced = true
				break
			}
			if !replaced {
				break
			}
			out = render()
		}
	}

	res.ImagesAfter = res.ImagesBefore - res.Deduped - res.Dropped - res.Evicted
	res.OverBudget = opts.MaxBytes > 0 && len(out) > int(opts.MaxBytes)
	res.BytesAfter = len(out)
	if !res.Changed() && !res.OverBudget {
		return body, res
	}
	return out, res
}
