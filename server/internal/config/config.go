// Package config 读取并校验全部运行参数。
//
// 原则：所有敏感值（AppSecret、SMTP 密码、DEV_KEY）只从环境变量来，
// 仓库里永远只有 .env.example 模板；启动时缺失关键项直接退出，绝不带着
// “空密钥也能跑”的配置上线。
package config

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// Env 是部署形态。dev 才允许假登录。
type Env string

const (
	EnvDev  Env = "dev"
	EnvProd Env = "prod"
)

// Config 是进程内唯一一份配置。
type Config struct {
	Env      Env
	Addr     string
	DBPath   string
	PublicURL string

	// 微信
	WXAppID  string
	WXSecret string

	// 开发模式假登录：默认关闭；开启时必须有 >=32 字节的 DEV_KEY，
	// 且请求必须带匹配的 X-Dev-Key。
	DevLogin bool
	DevKey   string

	// 会话
	SessionTTL    time.Duration
	MaxClockSkew  time.Duration

	// 反向代理：只有来自这些网段的请求才信任 X-Forwarded-For。
	TrustedProxies []*net.IPNet

	// 限流（每秒补充数 / 桶容量）
	IPRate     float64
	IPBurst    float64
	UserRate   float64
	UserBurst  float64
	AuthRate   float64
	AuthBurst  float64

	// 请求体上限
	MaxBodyBytes   int64
	MaxImportBytes int64

	// 邮件告警（可选；关闭时只写日志）
	SMTP SMTPConfig
}

// SMTPConfig 只保存发送告警邮件所需的最小信息。
type SMTPConfig struct {
	Enabled  bool
	Host     string
	Port     int
	Username string
	Password string
	From     string
	To       []string
	// 同一类高危事件的最小告警间隔，避免被刷爆邮箱。
	Cooldown time.Duration
}

// Load 从环境变量构造配置并做完整性校验。
func Load() (*Config, error) {
	c := &Config{
		Env:       Env(getenv("APP_ENV", string(EnvProd))),
		Addr:      getenv("LISTEN_ADDR", "127.0.0.1:8080"),
		DBPath:    getenv("DB_PATH", "./data/taphabit.db"),
		PublicURL: getenv("PUBLIC_URL", ""),

		WXAppID:  os.Getenv("WX_APPID"),
		WXSecret: os.Getenv("WX_SECRET"),

		DevLogin: getbool("DEV_LOGIN", false),
		DevKey:   os.Getenv("DEV_KEY"),

		SessionTTL:   getdur("SESSION_TTL", 720*time.Hour),
		MaxClockSkew: getdur("MAX_CLOCK_SKEW", 5*time.Minute),

		IPRate:    getfloat("IP_RATE", 30),
		IPBurst:   getfloat("IP_BURST", 60),
		UserRate:  getfloat("USER_RATE", 15),
		UserBurst: getfloat("USER_BURST", 40),
		AuthRate:  getfloat("AUTH_RATE", 0.2),
		AuthBurst: getfloat("AUTH_BURST", 10),

		MaxBodyBytes:   int64(getint("MAX_BODY_BYTES", 1<<20)),
		MaxImportBytes: int64(getint("MAX_IMPORT_BYTES", 8<<20)),
	}

	if c.Env != EnvDev && c.Env != EnvProd {
		return nil, fmt.Errorf("APP_ENV 必须是 dev 或 prod，当前为 %q", c.Env)
	}

	// 生产必须能校验微信登录码；否则所有真实用户都进不来。
	if c.Env == EnvProd {
		if c.WXAppID == "" || c.WXSecret == "" {
			return nil, fmt.Errorf("生产环境必须配置 WX_APPID / WX_SECRET")
		}
	}

	if c.DevLogin {
		if len(c.DevKey) < 32 {
			return nil, fmt.Errorf("DEV_LOGIN=1 时 DEV_KEY 至少 32 字节")
		}
		if c.Env == EnvProd {
			// 允许，但必须显式确认：假登录是最大的绕过面。
			if !getbool("DEV_LOGIN_ALLOW_PROD", false) {
				return nil, fmt.Errorf("生产环境开启 DEV_LOGIN 需同时设置 DEV_LOGIN_ALLOW_PROD=1")
			}
		}
	}

	if c.SessionTTL < time.Hour || c.SessionTTL > 90*24*time.Hour {
		return nil, fmt.Errorf("SESSION_TTL 必须在 1h ~ 90d 之间")
	}
	if c.MaxClockSkew < 30*time.Second || c.MaxClockSkew > 15*time.Minute {
		return nil, fmt.Errorf("MAX_CLOCK_SKEW 必须在 30s ~ 15m 之间")
	}
	if c.MaxBodyBytes < 64<<10 || c.MaxBodyBytes > 8<<20 {
		return nil, fmt.Errorf("MAX_BODY_BYTES 必须在 64KB ~ 8MB 之间")
	}

	for _, raw := range splitList(os.Getenv("TRUSTED_PROXIES")) {
		_, n, err := net.ParseCIDR(raw)
		if err != nil {
			return nil, fmt.Errorf("TRUSTED_PROXIES 含非法网段 %q", raw)
		}
		c.TrustedProxies = append(c.TrustedProxies, n)
	}

	smtp := SMTPConfig{
		Enabled:  getbool("SMTP_ENABLED", false),
		Host:     os.Getenv("SMTP_HOST"),
		Port:     getint("SMTP_PORT", 587),
		Username: os.Getenv("SMTP_USER"),
		Password: os.Getenv("SMTP_PASS"),
		From:     os.Getenv("SMTP_FROM"),
		To:       splitList(os.Getenv("SMTP_TO")),
		Cooldown: getdur("ALERT_COOLDOWN", 10*time.Minute),
	}
	if smtp.Enabled {
		if smtp.Host == "" || smtp.From == "" || len(smtp.To) == 0 {
			return nil, fmt.Errorf("SMTP_ENABLED=1 时必须配置 SMTP_HOST / SMTP_FROM / SMTP_TO")
		}
	}
	c.SMTP = smtp

	return c, nil
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func getbool(k string, def bool) bool {
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

func getint(k string, def int) int {
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func getfloat(k string, def float64) float64 {
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return def
	}
	return f
}

func getdur(k string, def time.Duration) time.Duration {
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return def
	}
	return d
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
