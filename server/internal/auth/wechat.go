// Package auth 负责微信登录码兑换与会话令牌。
package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

var (
	ErrNotConfigured = errors.New("wechat credentials not configured")
	ErrRejected      = errors.New("wechat rejected the code")
)

type WeChat struct {
	AppID  string
	Secret string
	Client *http.Client
}

func NewWeChat(appID, secret string) *WeChat {
	if appID == "" || secret == "" {
		return nil
	}
	return &WeChat{
		AppID:  appID,
		Secret: secret,
		Client: &http.Client{Timeout: 5 * time.Second},
	}
}

type code2SessionResp struct {
	OpenID     string `json:"openid"`
	SessionKey string `json:"session_key"`
	UnionID    string `json:"unionid"`
	ErrCode    int    `json:"errcode"`
	ErrMsg     string `json:"errmsg"`
}

// Code2Session 只在服务端调用。session_key 拿到后立即丢弃，绝不落库。
func (w *WeChat) Code2Session(ctx context.Context, code string) (openid, unionid string, err error) {
	if w == nil {
		return "", "", ErrNotConfigured
	}
	q := url.Values{}
	q.Set("appid", w.AppID)
	q.Set("secret", w.Secret)
	q.Set("js_code", code)
	q.Set("grant_type", "authorization_code")

	endpoint := "https://api.weixin.qq.com/sns/jscode2session?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", "", err
	}
	resp, err := w.Client.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("调用微信接口失败: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("微信接口返回 %d", resp.StatusCode)
	}
	var r code2SessionResp
	if err := json.Unmarshal(body, &r); err != nil {
		return "", "", fmt.Errorf("微信接口响应无法解析")
	}
	if r.ErrCode != 0 || r.OpenID == "" {
		// 不回传微信的原始 errmsg，避免把内部细节漏给客户端。
		return "", "", fmt.Errorf("%w (errcode=%d)", ErrRejected, r.ErrCode)
	}
	return r.OpenID, r.UnionID, nil
}
