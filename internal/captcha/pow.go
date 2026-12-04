package captcha

import (
	"errors"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/samwafgo/cap_go_server"
)

var (
	// ErrPowMissing 请求未携带验证 token
	ErrPowMissing = errors.New("captcha: 缺少 PoW 验证")
	// ErrPowRejected 验证 token 无效、过期或已被使用
	ErrPowRejected = errors.New("captcha: PoW 验证未通过")
	// ErrPowThrottled 同 IP 未消费的挑战过多
	ErrPowThrottled = errors.New("captcha: PoW 挑战请求过于频繁")
)

// maxOutstandingPerIP 限制同 IP 可持有的未兑换挑战数，防刷签发端点。
const maxOutstandingPerIP = 4

// PowOptions 是签发挑战的参数。
type PowOptions struct {
	Count      int
	Difficulty int
	Size       int
	TTL        time.Duration
}

// Pow 封装 cap_go_server 的 SHA-256 工作量证明，作为登录的默认门槛。
// 状态保存在进程内存中，多实例部署时各实例互不可见。
type Pow struct {
	engine   *capserver.Cap
	opts     PowOptions
	mu       sync.Mutex
	sessions map[string]*session
}

type session struct {
	ip         string
	challenges []PowChallenge
	expiresAt  time.Time
}

// PowChallenge 是下发给客户端的一道题，[salt, target]。
type PowChallenge [2]string

func NewPow(opts PowOptions) *Pow {
	return &Pow{
		engine:   capserver.New(nil),
		opts:     opts,
		sessions: make(map[string]*session),
	}
}

// ChallengeView 是 /api/pow/challenge 的响应体。
// 字段名取 @cap.js/widget 与 cap_go_server 共有的 legacy 格式，
// 即 challenge（单数）、token、expires（毫秒时间戳）。
type ChallengeView struct {
	Token     string         `json:"token"`
	Challenge []PowChallenge `json:"challenge"`
	Expires   int64          `json:"expires"`
}

// RedeemResponse 是 /api/pow/redeem 的响应体，
// 字段名对齐 widget 读取的 success/error/token/expires。
type RedeemResponse struct {
	Success bool   `json:"success"`
	Error   string `json:"error,omitempty"`
	Token   string `json:"token,omitempty"`
	Expires int64  `json:"expires,omitempty"`
}

// Issue 为该 IP 签发一批挑战，并留存题目供 Redeem 还原成库要求的格式。
func (p *Pow) Issue(ip string) (*ChallengeView, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.prune(time.Now())
	if p.outstanding(ip) >= maxOutstandingPerIP {
		return nil, ErrPowThrottled
	}

	challenge, err := p.engine.CreateChallenge(&capserver.ChallengeConfig{
		ChallengeCount:      p.opts.Count,
		ChallengeSize:       p.opts.Size,
		ChallengeDifficulty: p.opts.Difficulty,
		ExpiresMs:           int(p.opts.TTL / time.Millisecond),
		// 库文档称 Store 默认 true，实际代码取零值，必须显式开启
		Store: true,
	})
	if err != nil {
		return nil, err
	}

	challenges := make([]PowChallenge, len(challenge.Challenge))
	for i, pair := range challenge.Challenge {
		challenges[i] = PowChallenge(pair)
	}
	p.sessions[challenge.Token] = &session{
		ip:         ip,
		challenges: challenges,
		expiresAt:  time.UnixMilli(challenge.Expires),
	}
	return &ChallengeView{Token: challenge.Token, Challenge: challenges, Expires: challenge.Expires}, nil
}

func (p *Pow) prune(now time.Time) {
	for token, s := range p.sessions {
		if s.expiresAt.Before(now) {
			delete(p.sessions, token)
		}
	}
}

func (p *Pow) outstanding(ip string) int {
	n := 0
	for _, s := range p.sessions {
		if s.ip == ip {
			n++
		}
	}
	return n
}

// Redeem 校验求解并换取一次性验证 token。
// widget 发送的是与题目同序的平铺 nonce 数组，这里按签发时留存的
// 题目还原成库要求的 [salt, target, nonce] 三元组。
func (p *Pow) Redeem(token string, solutions []any) (*RedeemResponse, error) {
	p.mu.Lock()
	s, known := p.sessions[token]
	delete(p.sessions, token)
	p.mu.Unlock()

	if !known {
		return &RedeemResponse{Error: "验证挑战不存在或已过期，请重试"}, nil
	}
	if len(solutions) != len(s.challenges) {
		return &RedeemResponse{Error: "求解数量不符，请重试"}, nil
	}

	triples := make([][]any, len(solutions))
	for i, solution := range solutions {
		nonce, ok := parseNonce(solution)
		if !ok {
			return &RedeemResponse{Error: "求解格式错误"}, nil
		}
		triples[i] = []any{s.challenges[i][0], s.challenges[i][1], nonce}
	}

	resp, err := p.engine.RedeemChallenge(&capserver.Solution{Token: token, Solutions: triples})
	if err != nil {
		return nil, err
	}
	if !resp.Success {
		return &RedeemResponse{Error: resp.Message}, nil
	}
	return &RedeemResponse{Success: true, Token: resp.Token, Expires: resp.Expires}, nil
}

// parseNonce 读取 widget 提交的单个 nonce：JSON 数字解码成 float64，字符串原样接受。
func parseNonce(value any) (string, bool) {
	switch v := value.(type) {
	case string:
		return v, true
	case float64:
		if v == math.Trunc(v) {
			return strconv.FormatInt(int64(v), 10), true
		}
	}
	return "", false
}

// Verify 消费一次性验证 token。
func (p *Pow) Verify(token string) error {
	resp, err := p.engine.ValidateToken(token, nil)
	if err != nil {
		return err
	}
	if !resp.Success {
		return ErrPowRejected
	}
	return nil
}
