package auth

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// 每个维度一对键：窗口内的失败计数，与达到阈值后写入的升级标记。
// 账号维度的键名与 IP 维度一一对应，只是多一层 acct 前缀。
const (
	flagIPPrefix       = "relay:captcha:"
	flagAccountPrefix  = flagIPPrefix + "acct:"
	countIPPrefix      = "relay:capfail:"
	countAccountPrefix = countIPPrefix + "acct:"
)

// GuardOptions 决定失败计数的窗口、升级标记的有效期与两个维度的阈值。
type GuardOptions struct {
	CountTTL         time.Duration
	FlagTTL          time.Duration
	IPThreshold      int
	AccountThreshold int
}

// CaptchaGuard 用窗口内的失败次数决定某 IP / 账号是否需要升级到极验。
// 计数随每次失败续期，一次登录成功即清除。
type CaptchaGuard struct {
	rdb              *redis.Client
	countTTL         time.Duration
	flagTTL          time.Duration
	ipThreshold      int
	accountThreshold int
}

// dimension 是一个计数维度需要的键与阈值。
type dimension struct {
	countKey  string
	flagKey   string
	threshold int
}

func NewCaptchaGuard(rdb *redis.Client, opts GuardOptions) *CaptchaGuard {
	return &CaptchaGuard{
		rdb:              rdb,
		countTTL:         opts.CountTTL,
		flagTTL:          opts.FlagTTL,
		ipThreshold:      opts.IPThreshold,
		accountThreshold: opts.AccountThreshold,
	}
}

// dimensions 返回本次要参与计数的维度；username 为空时只有 IP 维度。
func (g *CaptchaGuard) dimensions(ip, username string) []dimension {
	dims := []dimension{{
		countKey:  countIPPrefix + ip,
		flagKey:   flagIPPrefix + ip,
		threshold: g.ipThreshold,
	}}
	if username == "" {
		return dims
	}
	return append(dims, dimension{
		countKey:  countAccountPrefix + username,
		flagKey:   flagAccountPrefix + username,
		threshold: g.accountThreshold,
	})
}

// Escalated 表示该 IP 或该账号已有升级标记，需要先过极验。
func (g *CaptchaGuard) Escalated(ctx context.Context, ip, username string) (bool, error) {
	dims := g.dimensions(ip, username)
	keys := make([]string, len(dims))
	for i, d := range dims {
		keys[i] = d.flagKey
	}
	n, err := g.rdb.Exists(ctx, keys...).Result()
	if err != nil {
		return false, fmt.Errorf("auth: 读取验证码标记: %w", err)
	}
	return n > 0, nil
}

// RecordFailure 记录一次失败；计数达到阈值后把对应维度升级到极验。
func (g *CaptchaGuard) RecordFailure(ctx context.Context, ip, username string) error {
	dims := g.dimensions(ip, username)
	pipe := g.rdb.Pipeline()
	counts := make([]*redis.IntCmd, len(dims))
	for i, d := range dims {
		counts[i] = pipe.Incr(ctx, d.countKey)
		pipe.Expire(ctx, d.countKey, g.countTTL)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("auth: 写入失败计数: %w", err)
	}

	for i, d := range dims {
		if counts[i].Val() < int64(d.threshold) {
			continue
		}
		if err := g.rdb.Set(ctx, d.flagKey, time.Now().Unix(), g.flagTTL).Err(); err != nil {
			return fmt.Errorf("auth: 写入验证码标记: %w", err)
		}
	}
	return nil
}

// Clear 登录成功时清除失败计数与升级标记。
func (g *CaptchaGuard) Clear(ctx context.Context, ip, username string) error {
	dims := g.dimensions(ip, username)
	keys := make([]string, 0, len(dims)*2)
	for _, d := range dims {
		keys = append(keys, d.countKey, d.flagKey)
	}
	if err := g.rdb.Del(ctx, keys...).Err(); err != nil {
		return fmt.Errorf("auth: 清除验证码标记: %w", err)
	}
	return nil
}
