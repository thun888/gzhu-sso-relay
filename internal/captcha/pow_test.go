package captcha

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

func testSolve(salt, target string) string {
	for n := 0; ; n++ {
		s := strconv.Itoa(n)
		h := sha256.Sum256([]byte(salt + s))
		if strings.HasPrefix(hex.EncodeToString(h[:]), target) {
			return s
		}
	}
}

// TestPowRoundTrip 按前端实际路径验证：JSON 解码 -> 兑换 -> 验证 -> 一次性消费。
func TestPowRoundTrip(t *testing.T) {
	pow := NewPow(PowOptions{Count: 2, Difficulty: 2, Size: 8, TTL: 5 * time.Minute})

	view, err := pow.Issue("1.2.3.4")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if len(view.Challenge) != 2 {
		t.Fatalf("期望 2 道挑战，得到 %d", len(view.Challenge))
	}

	// widget 提交的是与题目同序的平铺 nonce，这里以 JSON 数字模拟
	solutions := make([]any, len(view.Challenge))
	for i, ch := range view.Challenge {
		solutions[i] = testSolve(ch[0], ch[1])
	}
	var req struct {
		Token     string `json:"token"`
		Solutions []any  `json:"solutions"`
	}
	body, _ := json.Marshal(map[string]any{"token": view.Token, "solutions": solutions})
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}

	resp, err := pow.Redeem(req.Token, req.Solutions)
	if err != nil {
		t.Fatalf("Redeem: %v", err)
	}
	if !resp.Success || resp.Token == "" || !strings.Contains(resp.Token, ":") {
		t.Fatalf("异常兑换结果: %+v", resp)
	}

	if err := pow.Verify(resp.Token); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if err := pow.Verify(resp.Token); !errors.Is(err, ErrPowRejected) {
		t.Fatalf("二次 Verify 应拒绝一次性 token，得到 %v", err)
	}

	resp, err = pow.Redeem(view.Token, req.Solutions)
	if err != nil || resp.Success {
		t.Fatalf("挑战兑换后应失效，得到 %+v / %v", resp, err)
	}

	// 平铺数量不符应拒绝
	resp, err = pow.Redeem(mustIssue(t, pow).Token, []any{0})
	if err != nil || resp.Success {
		t.Fatalf("数量不符应拒绝，得到 %+v / %v", resp, err)
	}
}

func mustIssue(t *testing.T, pow *Pow) *ChallengeView {
	t.Helper()
	view, err := pow.Issue("1.2.3.5")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	return view
}

func TestPowThrottlePerIP(t *testing.T) {
	pow := NewPow(PowOptions{Count: 1, Difficulty: 1, Size: 8, TTL: 5 * time.Minute})
	ip := "9.9.9.9"
	for i := 0; i < maxOutstandingPerIP; i++ {
		if _, err := pow.Issue(ip); err != nil {
			t.Fatalf("第 %d 次 Issue: %v", i+1, err)
		}
	}
	if _, err := pow.Issue(ip); !errors.Is(err, ErrPowThrottled) {
		t.Fatalf("超出上限应限流，得到 %v", err)
	}
	if _, err := pow.Issue("8.8.8.8"); err != nil {
		t.Fatalf("其他 IP 不应受限: %v", err)
	}
}
