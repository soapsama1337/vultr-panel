package tests

import (
	"testing"
)

// TestLinodeUninvoicedNotBlocking 回归：balance_uninvoiced 是当月未开票用量，
// 不算欠款——balance=0、uninvoiced=1.42 且无赠金时账号应判定可用（修复前误报
// 欠费，可用额度被扣成 −1.42）；已开票欠款 balance=1.42 且无赠金时才判定欠费。
func TestLinodeUninvoicedNotBlocking(t *testing.T) {
	h := newHarness(t)
	h.login()

	uninv := h.call("POST", "/api/account/tokens", map[string]string{
		"provider": "linode", "label": "uninvoiced", "apiKey": "linode-token-UNINV-NOPROMO",
	})
	debt := h.call("POST", "/api/account/tokens", map[string]string{
		"provider": "linode", "label": "debt", "apiKey": "linode-token-DEBT-NOPROMO",
	})

	hu := h.call("POST", "/api/account/tokens/"+str(uninv["id"])+"/check", nil)
	if v, _ := hu["verdict"].(string); v != "可用" {
		t.Errorf("未开票用量不应拦创建（应可用）: %v", hu)
	}
	if a, _ := hu["available"].(float64); a != 0 {
		t.Errorf("可用额度应为 0（赠金 0 − 已开票欠款 0）: %v", hu)
	}

	hd := h.call("POST", "/api/account/tokens/"+str(debt["id"])+"/check", nil)
	if v, _ := hd["verdict"].(string); v != "欠费" {
		t.Errorf("已开票欠款应判定欠费: %v", hd)
	}
}
