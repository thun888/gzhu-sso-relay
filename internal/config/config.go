package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/thun888/gzhu-sso-relay/internal/binding"
)

type Config struct {
	Server    Server   `yaml:"server"`
	Avatar    Avatar   `yaml:"avatar"`
	SecretKey string   `yaml:"secret_key"`
	Database  Database `yaml:"database"`
	Redis     Redis    `yaml:"redis"`
	Upstream  Upstream `yaml:"upstream"`
	SMTP      SMTP     `yaml:"smtp"`
	Captcha   Captcha  `yaml:"captcha"`
	Bindings  Bindings `yaml:"bindings"`
}

// Avatar 控制用户头像。enabled 为 false 时接口不返回 avatar 字段，
// base_url 是 gravatar 兼容镜像的前缀，留空使用官方地址。
type Avatar struct {
	Enabled bool   `yaml:"enabled"`
	BaseURL string `yaml:"base_url"`
}

// SMTP 登录通知邮件的发送通道，host 留空时关闭登录通知。
type SMTP struct {
	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	FromName string `yaml:"from_name"`
	From     string `yaml:"from"`
}

// Captcha 两级验证：PoW 为默认门槛，失败累计后升级到极验；
// always 为 true 时基线直接是极验，密码与扫码不再记录失败。
type Captcha struct {
	Enabled    bool     `yaml:"enabled"`
	Always     bool     `yaml:"always"`
	CaptchaID  string   `yaml:"captcha_id"`
	CaptchaKey string   `yaml:"captcha_key"`
	FailWindow Duration `yaml:"fail_window"`
	Pow        Pow      `yaml:"pow"`
	Escalate   Escalate `yaml:"escalate"`
}

// Pow 是客户端求解 SHA-256 工作量证明，无交互，限制机器批量尝试。
type Pow struct {
	Enabled      bool     `yaml:"enabled"`
	Count        int      `yaml:"count"`
	Difficulty   int      `yaml:"difficulty"`
	Size         int      `yaml:"size"`
	ChallengeTTL Duration `yaml:"challenge_ttl"`
}

// Escalate 控制失败多少次后升级到极验。
type Escalate struct {
	IPFails      int      `yaml:"ip_fails"`
	AccountFails int      `yaml:"account_fails"`
	Window       Duration `yaml:"window"`
}

// Bindings 声明可绑定的第三方账号来源，每个来源走标准 OAuth2 授权码流程。
type Bindings struct {
	Providers []binding.Provider `yaml:"providers"`
}

type Server struct {
	Addr           string       `yaml:"addr"`
	BaseURL        string       `yaml:"base_url"`
	LoginURL       string       `yaml:"login_url"`
	ConsentURL     string       `yaml:"consent_url"`
	AccountURL     string       `yaml:"account_url"`
	SiteTitle      string       `yaml:"site_title"`
	EmailDomains   EmailDomains `yaml:"email_domains"`
	SigningKeyPath string       `yaml:"signing_key_path"`
	LogoDir        string       `yaml:"logo_dir"`
	TrustedProxies []string     `yaml:"trusted_proxies"`
	LoginPanel     LoginPanel   `yaml:"login_panel"`
	LoginFooter    LoginFooter  `yaml:"login_footer"`
}

// LoginPanel 控制登录页右半区的预留文案，enabled 为 false 时登录卡片收成单栏。
type LoginPanel struct {
	Enabled bool   `yaml:"enabled"`
	Title   string `yaml:"title"`
	Body    string `yaml:"body"`
}

// LoginFooter 控制登录页卡片下方的页脚文案，enabled 为 false 或文案为空时不显示。
type LoginFooter struct {
	Enabled bool   `yaml:"enabled"`
	Text    string `yaml:"text"`
}

// EmailDomains 按 sub 前缀匹配邮箱后缀，取最长匹配。键为空字符串时匹配所有 sub，可作兜底。
type EmailDomains map[string]string

// Suffix 返回 sub 对应的邮箱后缀。
func (d EmailDomains) Suffix(sub string) (string, bool) {
	matched, found := "", false
	for prefix := range d {
		if !strings.HasPrefix(sub, prefix) {
			continue
		}
		if !found || len(prefix) > len(matched) {
			matched, found = prefix, true
		}
	}
	if !found {
		return "", false
	}
	return d[matched], true
}

type Database struct {
	DSN string `yaml:"dsn"`
}

type Redis struct {
	Addr     string `yaml:"addr"`
	Password string `yaml:"password"`
	DB       int    `yaml:"db"`
}

type Upstream struct {
	CASBaseURL    string   `yaml:"cas_base_url"`
	PortalBaseURL string   `yaml:"portal_base_url"`
	Timeout       Duration `yaml:"timeout"`
	// RefreshRate 是每次登录成功后异步回访上游的概率，0 表示从不刷新。
	RefreshRate float64 `yaml:"refresh_rate"`
	// QRLogin 控制登录页的微信扫码入口，上游没有开通扫码登录时关掉。
	QRLogin bool `yaml:"qr_login"`
	// QRService 是二维码里携带的 service 参数，留空时与上游登录页一致，登录后停在统一认证首页。
	QRService string `yaml:"qr_service"`
}

func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("配置: 读取 %s: %w", path, err)
	}

	cfg := defaults()
	if err := yaml.Unmarshal(raw, cfg); err != nil {
		return nil, fmt.Errorf("配置: 解析 %s: %w", path, err)
	}
	cfg.normalize()

	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("配置: %s: %w", path, err)
	}
	return cfg, nil
}

func defaults() *Config {
	return &Config{
		Server: Server{
			Addr:           ":8080",
			BaseURL:        "http://localhost:8080",
			LoginURL:       "/login",
			ConsentURL:     "/consent",
			AccountURL:     "/",
			SiteTitle:      "广州大学",
			SigningKeyPath: "./data/signing_key.pem",
			LogoDir:        "./data/logos",
			TrustedProxies: []string{"127.0.0.1", "::1"},
			LoginPanel: LoginPanel{
				Enabled: true,
				Title:   "统一身份认证门户",
				Body:    "此处为预留说明区域，可在 config.yaml 的 server.login_panel 中修改文案，或将 enabled 设为 false 隐藏本区域。",
			},
			LoginFooter: LoginFooter{
				Enabled: true,
				Text:    "© 广州大学",
			},
		},
		Redis: Redis{Addr: "localhost:6379"},
		Captcha: Captcha{
			FailWindow: Duration(24 * time.Hour),
			Pow: Pow{
				Enabled:      true,
				Count:        10,
				Difficulty:   4,
				Size:         32,
				ChallengeTTL: Duration(5 * time.Minute),
			},
			Escalate: Escalate{
				IPFails:      3,
				AccountFails: 5,
				Window:       Duration(15 * time.Minute),
			},
		},
		Upstream: Upstream{
			CASBaseURL:    "https://newcas.gzhu.edu.cn",
			PortalBaseURL: "https://newmy.gzhu.edu.cn",
			Timeout:       Duration(30 * time.Second),
			RefreshRate:   0.1,
			QRLogin:       true,
		},
		SMTP: SMTP{Port: 587},
	}
}

func (c *Config) normalize() {
	c.Server.BaseURL = strings.TrimSuffix(c.Server.BaseURL, "/")
	if c.Server.LoginURL == "" {
		c.Server.LoginURL = "/login"
	}
	if c.Server.LogoDir == "" {
		c.Server.LogoDir = "./data/logos"
	}
}

func (c *Config) validate() error {
	var missing []string
	if c.Database.DSN == "" {
		missing = append(missing, "database.dsn")
	}
	if c.SecretKey == "" {
		missing = append(missing, "secret_key")
	}
	if c.Server.BaseURL == "" {
		missing = append(missing, "server.base_url")
	}
	if len(c.Server.EmailDomains) == 0 {
		missing = append(missing, "server.email_domains")
	}
	if c.Captcha.Enabled {
		if c.Captcha.CaptchaID == "" {
			missing = append(missing, "captcha.captcha_id")
		}
		if c.Captcha.CaptchaKey == "" {
			missing = append(missing, "captcha.captcha_key")
		}
	}
	if len(missing) > 0 {
		return errors.New("缺少必需项: " + strings.Join(missing, ", "))
	}

	for prefix, suffix := range c.Server.EmailDomains {
		if suffix == "" {
			return fmt.Errorf("server.email_domains[%q] 的后缀不能为空", prefix)
		}
	}

	if c.SMTP.Host != "" && c.SMTP.From == "" {
		return errors.New("smtp.from 不能为空")
	}
	if c.Upstream.Timeout <= 0 {
		return errors.New("upstream.timeout 必须为正数")
	}
	if c.Upstream.RefreshRate < 0 || c.Upstream.RefreshRate > 1 {
		return errors.New("upstream.refresh_rate 必须在 0 到 1 之间")
	}
	if c.Avatar.BaseURL != "" {
		parsed, err := url.Parse(c.Avatar.BaseURL)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return errors.New("avatar.base_url 需要是 http 或 https 地址")
		}
	}
	if c.Captcha.FailWindow <= 0 {
		return errors.New("captcha.fail_window 必须为正数")
	}
	return c.Captcha.validate()
}

// validate 校验两级验证的参数。always 下只用极验，PoW 与失败计数都不生效。
func (c Captcha) validate() error {
	if !c.Enabled || c.Always {
		return nil
	}
	if c.Pow.Enabled {
		if err := c.Pow.validate(); err != nil {
			return err
		}
	}
	return c.Escalate.validate()
}

func (p Pow) validate() error {
	switch {
	case p.Count < 1 || p.Count > 50:
		return errors.New("captcha.pow.count 需在 1 到 50 之间")
	case p.Difficulty < 1 || p.Difficulty > 8:
		return errors.New("captcha.pow.difficulty 需在 1 到 8 之间")
	case p.Size < 8:
		return errors.New("captcha.pow.size 不能小于 8")
	case p.ChallengeTTL <= 0:
		return errors.New("captcha.pow.challenge_ttl 必须为正数")
	}
	return nil
}

func (e Escalate) validate() error {
	switch {
	case e.IPFails < 1:
		return errors.New("captcha.escalate.ip_fails 必须为正数")
	case e.AccountFails < 1:
		return errors.New("captcha.escalate.account_fails 必须为正数")
	case e.Window <= 0:
		return errors.New("captcha.escalate.window 必须为正数")
	}
	return nil
}

// Duration 让配置文件可以直接写 30s、1m 这类时长。
type Duration time.Duration

func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var raw string
	if err := value.Decode(&raw); err != nil {
		return fmt.Errorf("时长需要是字符串: %w", err)
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return fmt.Errorf("时长 %q 不合法，示例 30s: %w", raw, err)
	}
	*d = Duration(parsed)
	return nil
}

func (d Duration) Std() time.Duration {
	return time.Duration(d)
}
