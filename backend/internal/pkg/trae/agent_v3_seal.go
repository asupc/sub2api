package trae

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// agent_v3_seal.go 移植自 trae-workbuddy-switch src/trae/agent_v3.rs 的 seal / unseal：
// 线格式 key = BASE_KEY 前 8 字节与 salt 逐字节 XOR；AES-256-GCM，AAD = ASCII(at 秒字符串)；
// body = base64 标准编码(nonce(12) ‖ ciphertext ‖ tag(16))，直接作为 HTTP 请求体文本发送，
// Content-Type 仍为 application/json。

var v3BaseKey = mustDecodeV3BaseKey()

func mustDecodeV3BaseKey() []byte {
	raw, err := hex.DecodeString(v3BaseKeyHex)
	if err != nil || len(raw) != 32 {
		panic("trae: invalid agent v3 base key hex")
	}
	return raw
}

func v3DerivedKey(salt []byte) ([]byte, error) {
	if len(salt) != 8 {
		return nil, fmt.Errorf("trae: agent v3 salt 必须 8 字节，实际 %d", len(salt))
	}
	key := make([]byte, 32)
	copy(key, v3BaseKey)
	for i := 0; i < 8; i++ {
		key[i] ^= salt[i]
	}
	return key, nil
}

// SealAgentV3Payload 用指定 salt（8 字节）/ nonce（12 字节）加封 v3 请求体。
// 返回 base64 文本 body 与 16 位小写 hex saltHex（供 X-Request-Pin 头）。
func SealAgentV3Payload(plain []byte, atSec int64, salt, nonce []byte) (body string, saltHex string, err error) {
	if len(nonce) != 12 {
		return "", "", fmt.Errorf("trae: agent v3 nonce 必须 12 字节，实际 %d", len(nonce))
	}
	key, err := v3DerivedKey(salt)
	if err != nil {
		return "", "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", "", err
	}
	atText := strconv.FormatInt(atSec, 10)
	sealed := gcm.Seal(nil, nonce, plain, []byte(atText))
	blob := make([]byte, 0, len(nonce)+len(sealed))
	blob = append(blob, nonce...)
	blob = append(blob, sealed...)
	return base64.StdEncoding.EncodeToString(blob), hex.EncodeToString(salt), nil
}

// SealAgentV3 随机生成 salt / nonce 加封指定秒级时间戳的请求体。
func SealAgentV3(plain []byte, atSec int64) (body string, saltHex string, err error) {
	salt := make([]byte, 8)
	nonce := make([]byte, 12)
	if _, err := rand.Read(salt); err != nil {
		return "", "", err
	}
	if _, err := rand.Read(nonce); err != nil {
		return "", "", err
	}
	return SealAgentV3Payload(plain, atSec, salt, nonce)
}

// SealAgentV3Now 以当前秒级时间戳与随机 salt/nonce 加封请求体，并返回实际使用的 atSec。
func SealAgentV3Now(plain []byte) (body string, saltHex string, atSec int64, err error) {
	atSec = time.Now().Unix()
	body, saltHex, err = SealAgentV3(plain, atSec)
	return body, saltHex, atSec, err
}

// UnsealAgentV3Payload 是 SealAgentV3Payload 的逆运算（排查与测试用）。
func UnsealAgentV3Payload(body, saltHex, at string) ([]byte, error) {
	blob, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		return nil, err
	}
	if len(blob) < 12+16 {
		return nil, errors.New("trae: agent v3 sealed body 过短")
	}
	salt, err := hex.DecodeString(saltHex)
	if err != nil || len(salt) != 8 {
		return nil, errors.New("trae: agent v3 pin 非法")
	}
	key, err := v3DerivedKey(salt)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, blob[:12], blob[12:], []byte(at))
}
