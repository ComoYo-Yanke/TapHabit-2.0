package security

import (
	"fmt"
	"log/slog"
	"net/smtp"
	"strings"
	"sync"
	"time"

	"taphabit/internal/config"
)

// 高危事件类别。邮件按类别做冷却，避免被攻击者刷成“邮件轰炸”。
const (
	AlertRateLimited   = "rate_limited"
	AlertAuthFailed    = "auth_failed"
	AlertSignatureBad  = "signature_failed"
	AlertNonceReplay   = "nonce_replay"
	AlertPanic         = "panic"
	AlertImportAbuse   = "import_abuse"
)

type pendingAlert struct {
	count  int
	detail string
	first  time.Time
	last   time.Time
}

// Alerter 汇总高危事件并通过 SMTP 发邮件。
// 未配置 SMTP 时只写结构化日志，功能不受影响。
type Alerter struct {
	cfg   config.SMTPConfig
	log   *slog.Logger
	mu    sync.Mutex
	items map[string]*pendingAlert
	sent  map[string]time.Time
	stop  chan struct{}
	done  chan struct{}
	once  sync.Once
}

func NewAlerter(cfg config.SMTPConfig, log *slog.Logger) *Alerter {
	a := &Alerter{
		cfg:   cfg,
		log:   log,
		items: make(map[string]*pendingAlert),
		sent:  make(map[string]time.Time),
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	go a.loop()
	return a
}

// Alert 记录一次高危事件。非阻塞：SMTP 永远在后台线程里跑。
func (a *Alerter) Alert(category, detail string) {
	if category == "" {
		return
	}
	now := time.Now()
	a.mu.Lock()
	it := a.items[category]
	if it == nil {
		it = &pendingAlert{first: now}
		a.items[category] = it
	}
	it.count++
	it.last = now
	// 只保留最近一条细节的前 512 字节，避免把请求内容抄进邮件。
	if len(detail) > 512 {
		detail = detail[:512]
	}
	it.detail = detail
	a.mu.Unlock()
}

func (a *Alerter) loop() {
	defer close(a.done)
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-a.stop:
			a.flush()
			return
		case <-t.C:
			a.flush()
		}
	}
}

func (a *Alerter) flush() {
	a.mu.Lock()
	snapshot := a.items
	a.items = make(map[string]*pendingAlert)
	now := time.Now()
	type mail struct {
		category string
		count    int
		detail   string
		first    time.Time
		last     time.Time
	}
	var out []mail
	for cat, it := range snapshot {
		lastSent := a.sent[cat]
		if !lastSent.IsZero() && now.Sub(lastSent) < a.cfg.Cooldown {
			// 冷却期内的事件并回待发队列，冷却结束后一起报告。
			if exist := a.items[cat]; exist != nil {
				exist.count += it.count
				exist.detail = it.detail
				exist.last = it.last
			} else {
				a.items[cat] = it
			}
			continue
		}
		a.sent[cat] = now
		out = append(out, mail{cat, it.count, it.detail, it.first, it.last})
	}
	a.mu.Unlock()

	for _, m := range out {
		subject := fmt.Sprintf("[TapHabit 告警] %s ×%d", m.category, m.count)
		body := fmt.Sprintf(
			"类别: %s\n次数: %d\n首次: %s\n最近: %s\n详情: %s\n",
			m.category, m.count,
			m.first.Format(time.RFC3339), m.last.Format(time.RFC3339), m.detail)

		if !a.cfg.Enabled {
			a.log.Warn("high-risk event", "category", m.category, "count", m.count, "detail", m.detail)
			continue
		}
		go a.send(subject, body)
	}
}

func (a *Alerter) send(subject, body string) {
	addr := fmt.Sprintf("%s:%d", a.cfg.Host, a.cfg.Port)
	var auth smtp.Auth
	if a.cfg.Username != "" {
		auth = smtp.PlainAuth("", a.cfg.Username, a.cfg.Password, a.cfg.Host)
	}

	msg := strings.Builder{}
	msg.WriteString("From: " + a.cfg.From + "\r\n")
	msg.WriteString("To: " + strings.Join(a.cfg.To, ", ") + "\r\n")
	msg.WriteString("Subject: " + subject + "\r\n")
	msg.WriteString("MIME-Version: 1.0\r\n")
	msg.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	msg.WriteString("\r\n")
	msg.WriteString(body)

	if err := smtp.SendMail(addr, auth, a.cfg.From, a.cfg.To, []byte(msg.String())); err != nil {
		// 邮件失败不能影响服务；只记日志（不含密码）。
		a.log.Error("send alert mail failed", "err", err, "host", a.cfg.Host)
	}
}

func (a *Alerter) Close() {
	a.once.Do(func() { close(a.stop) })
	select {
	case <-a.done:
	case <-time.After(5 * time.Second):
	}
}
