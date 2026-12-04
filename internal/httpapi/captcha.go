package httpapi

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/thun888/gzhu-sso-relay/internal/auth"
	"github.com/thun888/gzhu-sso-relay/internal/captcha"
)

// ChallengeLevel 是登录请求需要通过的验证级别。
type ChallengeLevel int

const (
	ChallengeNone    ChallengeLevel = iota
	ChallengePow                    // 默认门槛：无交互的工作量证明
	ChallengeGeetest                // 升级态：极验行为验证
)

// String 是下发给前端的验证类型标识。
func (l ChallengeLevel) String() string {
	switch l {
	case ChallengePow:
		return "pow"
	case ChallengeGeetest:
		return "geetest"
	}
	return ""
}

// Attempt 描述一次待验证的登录尝试。
// Device 表示设备级凭据（通行密钥），这类入口不受 always 基线约束。
type Attempt struct {
	IP       string
	Username string
	Device   bool
}

// CaptchaPolicy 把两级验证与按 IP / 账号的失败标记串在一起。
// pow 与 geetest 均为空表示未启用；always 为 true 时基线是极验。
type CaptchaPolicy struct {
	pow     *captcha.Pow
	geetest *captcha.Geetest
	guard   *auth.CaptchaGuard
	always  bool
}

func NewCaptchaPolicy(pow *captcha.Pow, geetest *captcha.Geetest, guard *auth.CaptchaGuard, always bool) *CaptchaPolicy {
	return &CaptchaPolicy{pow: pow, geetest: geetest, guard: guard, always: always}
}

func (p *CaptchaPolicy) Enabled() bool {
	return p != nil && (p.pow != nil || p.geetest != nil)
}

// PowEnabled 表示基线是 PoW，每次登录都要携带验证 token。
func (p *CaptchaPolicy) PowEnabled() bool {
	return p.Enabled() && p.pow != nil && !p.always
}

// GeetestID 供登录页加载极验组件使用。
func (p *CaptchaPolicy) GeetestID() string {
	if p == nil || p.geetest == nil {
		return ""
	}
	return p.geetest.ID
}

// Level 返回该尝试当前需要的验证级别。
func (p *CaptchaPolicy) Level(ctx context.Context, a Attempt) ChallengeLevel {
	if !p.Enabled() {
		return ChallengeNone
	}
	if p.always && !a.Device {
		return ChallengeGeetest
	}
	if escalated, err := p.guard.Escalated(ctx, a.IP, a.Username); err != nil {
		log.Printf("验证码标记读取失败 ip=%s: %v", a.IP, err)
	} else if escalated {
		return ChallengeGeetest
	}
	return p.baseline()
}

func (p *CaptchaPolicy) baseline() ChallengeLevel {
	if p.PowEnabled() {
		return ChallengePow
	}
	return ChallengeNone
}

// Check 按当前级别校验请求携带的验证凭据；无需验证时直接放行。
// 高级别校验通过时不要求低级别的凭据。
func (p *CaptchaPolicy) Check(ctx context.Context, a Attempt, powToken string, answer captcha.Answer) error {
	switch p.Level(ctx, a) {
	case ChallengePow:
		if powToken == "" {
			return captcha.ErrPowMissing
		}
		return p.pow.Verify(powToken)
	case ChallengeGeetest:
		return p.geetest.Verify(ctx, answer)
	}
	return nil
}

// RecordFailure 记录一次凭据失败，达到阈值后升级到极验。
// always 下密码与扫码本就每次过极验，只有通行密钥需要计数。
func (p *CaptchaPolicy) RecordFailure(ctx context.Context, a Attempt) {
	if !p.Enabled() || (p.always && !a.Device) {
		return
	}
	if err := p.guard.RecordFailure(ctx, a.IP, a.Username); err != nil {
		log.Printf("验证码标记写入失败 ip=%s: %v", a.IP, err)
	}
}

// Clear 登录成功时清除失败计数与升级标记。
func (p *CaptchaPolicy) Clear(ctx context.Context, a Attempt) {
	if !p.Enabled() {
		return
	}
	if err := p.guard.Clear(ctx, a.IP, a.Username); err != nil {
		log.Printf("验证码标记清除失败 ip=%s: %v", a.IP, err)
	}
}

// Issue 为该 IP 签发一批 PoW 挑战。
func (p *CaptchaPolicy) Issue(ctx context.Context, ip string) (*captcha.ChallengeView, error) {
	return p.pow.Issue(ip)
}

// Redeem 校验 PoW 求解并换取一次性验证 token。
func (p *CaptchaPolicy) Redeem(token string, solutions []any) (*captcha.RedeemResponse, error) {
	return p.pow.Redeem(token, solutions)
}

// rejectChallenge 结束请求，并告诉前端下一次尝试需要哪一级验证。
func rejectChallenge(c *gin.Context, err error) {
	log.Printf("验证未通过 path=%s ip=%s: %v", c.FullPath(), c.ClientIP(), err)
	status, message, level := challengeError(err)
	c.JSON(status, gin.H{"error": message, "challenge_required": level.String()})
}

// challengeError 把验证失败映射为状态码、提示与对应的验证级别。
func challengeError(err error) (int, string, ChallengeLevel) {
	switch {
	case errors.Is(err, captcha.ErrPowMissing), errors.Is(err, captcha.ErrPowRejected):
		return http.StatusBadRequest, "请先完成验证", ChallengePow
	case errors.Is(err, captcha.ErrUnavailable):
		return http.StatusBadGateway, "验证服务不可用，请稍后再试", ChallengeGeetest
	default:
		return http.StatusBadRequest, "请先完成验证", ChallengeGeetest
	}
}
