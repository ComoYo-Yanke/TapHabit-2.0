package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
)

// NewToken 生成 32 字节不透明令牌（base64url，无填充）。
// 客户端拿明文；服务端只存 sha256。
func NewToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func TokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// SignHex 计算请求签名：
//
//	HMAC-SHA256(key = 原始 token,
//	            msg = method \n path?query \n ts \n nonce \n sha256hex(body))
//
// 用 token 本身做密钥，服务端无需再下发第二份密钥；它已经通过哈希索引
// 找到了会话，也就在内存里持有明文 token。
func SignHex(token, method, target, ts, nonce string, body []byte) string {
	bodySum := sha256.Sum256(body)
	msg := method + "\n" + target + "\n" + ts + "\n" + nonce + "\n" + hex.EncodeToString(bodySum[:])
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte(msg))
	return hex.EncodeToString(mac.Sum(nil))
}

// ConstantTimeEqual 以恒定时间比较两个签名。
func ConstantTimeEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
