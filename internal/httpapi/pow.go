package httpapi

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/thun888/gzhu-sso-relay/internal/captcha"
)

// Pow 提供 /api/pow/challenge 与 /api/pow/redeem，
// 端点形态供 @cap.js/widget 以 apiEndpoint "/api/pow/" 直连。
type Pow struct {
	policy *CaptchaPolicy
}

func NewPow(policy *CaptchaPolicy) *Pow {
	return &Pow{policy: policy}
}

// Issue 为当前 IP 签发一批挑战，响应即 widget 期望的 legacy 格式。
func (h *Pow) Issue(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !h.policy.PowEnabled() {
		c.JSON(http.StatusForbidden, gin.H{"error": "验证未启用"})
		return
	}
	view, err := h.policy.Issue(c.Request.Context(), c.ClientIP())
	if err != nil {
		if errors.Is(err, captcha.ErrPowThrottled) {
			c.JSON(http.StatusTooManyRequests, gin.H{"error": "请求过于频繁，请稍后再试"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "验证服务异常，请稍后再试"})
		return
	}
	c.JSON(http.StatusOK, view)
}

type powRedeemRequest struct {
	Token     string `json:"token"`
	Solutions []any  `json:"solutions"`
}

// Redeem 校验 widget 提交的平铺求解。
// widget 只读取响应体的 success 与 error 字段，业务失败也返回 200。
func (h *Pow) Redeem(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !h.policy.PowEnabled() {
		c.JSON(http.StatusForbidden, gin.H{"success": false, "error": "验证未启用"})
		return
	}

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	var req powRedeemRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.Token == "" ||
		len(req.Solutions) == 0 || len(req.Solutions) > 128 {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "请求格式错误"})
		return
	}

	resp, err := h.policy.Redeem(req.Token, req.Solutions)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "验证服务异常，请稍后再试"})
		return
	}
	c.JSON(http.StatusOK, resp)
}
