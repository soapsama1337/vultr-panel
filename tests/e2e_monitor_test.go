package tests

import (
	"testing"
	"time"
)

// 被墙自愈 + 账号组替换的离线验证（移植自 e2e-monitor.js，14 项）：
// 可用额度计算、欠费判定、探测失败触发自愈、自愈配置迁移、每日重建计数、
// 账号组创建、欠费触发替换、故障账号隔离、实例落到健康账号、隔离后不重复替换、事件日志。
//
// 运行：go test ./tests/ -run TestE2EMonitor -v
func TestE2EMonitor(t *testing.T) {
	t.Log("=== 被墙自愈 / 账号组替换 离线测试 ===")
	h := newHarness(t)
	h.login()

	// ---- 两个账号：A 正常，B 欠费 ----
	A := h.call("POST", "/api/account/tokens", map[string]string{"label": "账号A", "apiKey": "MOCK-A-TOKEN"})
	B := h.call("POST", "/api/account/tokens", map[string]string{"label": "账号B", "apiKey": "POOR-B-TOKEN"})

	health := h.callArray("GET", "/api/account/health", nil)
	ha, hb := findHealth(health, A["id"].(string)), findHealth(health, B["id"].(string))
	if ha == nil || numFieldOf(ha, "available") != 300 {
		t.Errorf("账号A 可用额度 = 300（balance 为负是信用额度）失败: %v", ha)
	}
	if hb == nil || numFieldOf(hb, "available") != -100 {
		t.Errorf("账号B 可用额度 = -100（欠费）失败: %v", hb)
	}

	// ---- 在欠费账号 B 上开一台机 ----
	cr := h.call("POST", "/api/account/instances", map[string]any{
		"keyId": B["id"], "region": "nrt", "plan": "vc2-1c-2gb", "os_id": float64(1743),
		"label": "poor-instance", "user_data": "#!/bin/bash\necho heal", "saveScript": true,
	})
	instID := ""
	deadline := nowPlus(40 * time.Second)
	for time.Now().Before(deadline) {
		task := h.call("GET", "/api/tasks/"+cr["taskId"].(string), nil)
		if task["state"] == "done" {
			instID, _ = task["instanceId"].(string)
			break
		}
		if task["state"] == "failed" {
			t.Fatalf("欠费账号上创建实例失败: %v", task)
		}
		time.Sleep(500 * time.Millisecond)
	}
	if instID == "" {
		t.Fatal("欠费账号上创建实例失败：无实例 ID")
	}

	// ---- 被墙自愈：mock 的 203.0.113.x 不可达，阈值设为 1 立即触发 ----
	h.call("PUT", "/api/instances/"+instID+"/self-heal", map[string]any{
		"enabled": true, "port": float64(22), "intervalSec": float64(30),
		"failThreshold": float64(1), "maxRebuildPerDay": float64(2),
		// 全局探测接口在 harness 里指向 mock 的 /probe：203.0.113.x 一律判定被墙（沙箱里 TCP 直连结果不可靠）
	})
	heal := h.call("POST", "/api/instances/"+instID+"/self-heal/check", nil)
	if result, _ := heal["result"].(map[string]any); result["status"] != "rebuilding" {
		t.Errorf("探测失败触发自动重建换 IP 失败: %v", heal)
	}
	if cfg, _ := heal["config"].(map[string]any); cfg["lastStatus"] != "重建换 IP 中" {
		t.Errorf("自愈状态记录为「重建换 IP 中」失败: %v", heal)
	}

	// ---- 等自愈配置随重建迁移到新实例 ----
	moved := map[string]any(nil)
	deadline = nowPlus(40 * time.Second)
	for time.Now().Before(deadline) {
		if arr := h.callArray("GET", "/api/self-heal", nil); len(arr) > 0 {
			if cfg, ok := arr[0].(map[string]any); ok {
				if id, _ := cfg["instanceId"].(string); id != "" && id != instID {
					moved = cfg
					break
				}
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	if moved == nil {
		t.Fatal("自愈配置随重建迁移到新实例失败：未迁移")
	}
	if rebuilds, _ := moved["rebuildsToday"].(float64); rebuilds != 1 {
		t.Errorf("重建次数已计数失败: %v", moved)
	}

	// ---- 账号组替换：B 欠费 → 在 A 上重建 ----
	grp := h.call("POST", "/api/account-groups", map[string]any{
		"name": "生产组", "keyIds": []string{A["id"].(string), B["id"].(string)},
		"balanceThreshold": float64(5), "enabled": true,
		"target": map[string]any{
			"region": "nrt", "plan": "vc2-1c-2gb", "os_id": float64(1743),
			"label": "replaced-instance",
		},
	})
	if _, ok := grp["id"].(string); !ok {
		t.Fatalf("创建账号组失败: %v", grp)
	}

	gc := h.call("POST", "/api/account-groups/"+grp["id"].(string)+"/check", nil)
	if result, _ := gc["result"].(map[string]any); result["status"] != "replaced" {
		t.Errorf("欠费账号触发自动替换失败: %v", gc)
	}
	group, _ := gc["group"].(map[string]any)
	if quarantined, ok := group["quarantined"].(map[string]any); !ok || quarantined[B["id"].(string)] == nil {
		t.Errorf("欠费账号被隔离（不重复触发）失败: %v", group)
	}

	// 账号组检测有 60s 间隔：距上次检测满 60s 再验证「隔离后不重复替换」
	checkStart := time.Now()

	// ---- 实例落到健康账号 A，B 上清空 ----
	h.call("POST", "/api/instances/refresh", map[string]any{})
	list := h.call("GET", "/api/instances", nil)
	onA, onB := 0, 0
	var labelA string
	for _, item := range asArray(list["instances"]) {
		cfg, _ := item.(map[string]any)
		if keyID, _ := cfg["keyId"].(string); keyID == A["id"].(string) {
			onA++
			if label, _ := cfg["label"].(string); label == "replaced-instance" {
				labelA = label
			}
		} else if keyID == B["id"].(string) {
			onB++
		}
	}
	if onA != 1 || labelA != "replaced-instance" {
		t.Errorf("新实例落在健康账号 A 上失败: %v", list)
	}
	if onB != 0 {
		t.Errorf("欠费账号 B 上已无实例失败: B 剩 %d 台", onB)
	}

	// ---- 隔离后再次检测不应重复替换 ----
	if remaining := 61*time.Second - time.Since(checkStart); remaining > 0 {
		time.Sleep(remaining)
	}
	again := h.call("POST", "/api/account-groups/"+grp["id"].(string)+"/check", nil)
	if result, _ := again["result"].(map[string]any); result["status"] != "ok" {
		t.Errorf("隔离后不重复替换失败: %v", again)
	}

	// ---- 事件日志已记录自愈与替换 ----
	events := h.callArray("GET", "/api/events?limit=50", nil)
	arr := events
	if len(arr) < 3 {
		t.Errorf("事件日志已记录自愈与替换失败：仅 %d 条", len(arr))
	}
	hasAccountGroup, hasSelfHeal := false, false
	for _, e := range arr {
		if ev, ok := e.(map[string]any); ok {
			switch str(ev["type"]) {
			case "account-group":
				hasAccountGroup = true
			case "self-heal":
				hasSelfHeal = true
			}
		}
	}
	if !hasAccountGroup || !hasSelfHeal {
		t.Errorf("事件日志已记录自愈与替换失败: account-group=%v self-heal=%v", hasAccountGroup, hasSelfHeal)
	}
}

func findHealth(health []any, keyID string) map[string]any {
	for _, h := range health {
		if cfg, ok := h.(map[string]any); ok && str(cfg["keyId"]) == keyID {
			return cfg
		}
	}
	return nil
}

func numFieldOf(m map[string]any, key string) float64 {
	if v, ok := m[key].(float64); ok {
		return v
	}
	return 0
}

func nowPlus(d time.Duration) time.Time { return time.Now().Add(d) }
