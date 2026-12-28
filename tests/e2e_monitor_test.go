package tests

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// 被墙自愈 + 账号替换（替代 Token）的离线验证（移植自 e2e-monitor.js）：
// 可用额度计算、欠费判定、探测失败触发自愈、自愈配置迁移、每日重建计数、
// 替代 Token 配置、赠金过期自动触发迁移、原 Token 作废、迁移后实例清空、
// 赠金有效账号不误迁移、作废后不重复迁移、事件日志。
//
// 运行：go test ./tests/ -run TestE2EMonitor -v
func TestE2EMonitor(t *testing.T) {
	t.Log("=== 被墙自愈 / 账号替换 离线测试 ===")
	h := newHarness(t)
	h.login()

	// ---- 两个账号：A 赠金有效（对照组，不迁移），B 赠金已过期（触发迁移）----
	// 触发口径：赠金消耗完或赠金过期即账号不可用
	A := h.call("POST", "/api/account/tokens", map[string]any{
		"label": "账号A", "apiKey": "MOCK-A-TOKEN",
		"promoExpireAt": float64(nowPlus(30 * 24 * time.Hour).UnixMilli()), "promoTotal": float64(100),
	})
	B := h.call("POST", "/api/account/tokens", map[string]any{
		"label": "账号B", "apiKey": "POOR-B-TOKEN",
		"promoExpireAt": float64(nowPlus(-time.Hour).UnixMilli()), "promoTotal": float64(100),
	})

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

	// ---- 赠金到期自动推算：未手登记时，健康检测从 billing history 推算 ----
	C := h.call("POST", "/api/account/tokens", map[string]any{
		"label": "账号C", "apiKey": "MOCK-A-TOKEN", // mock：payment 条目 expire_date = 10 天后
	})
	h.callArray("GET", "/api/account/health", nil) // 触发健康检测（含推算）
	derived := false
	derivedTotal := false
	deadline = nowPlus(10 * time.Second)
	for time.Now().Before(deadline) {
		tokens := h.callArray("GET", "/api/account/tokens", nil)
		for _, item := range tokens {
			if k, ok := item.(map[string]any); ok && k["id"] == C["id"] {
				if k["promoExpireAt"] != nil && k["promoExpireAt"] != float64(0) {
					derived = true
				}
				if k["promoTotal"] == float64(300) {
					derivedTotal = true
				}
			}
		}
		if derived && derivedTotal {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if !derived {
		t.Error("未手登记的账号 C 未能从 billing history 推算出赠金到期时间")
	}
	if !derivedTotal {
		t.Error("未手登记的账号 C 未能从 billing history 推算出赠金总额（应为 $300）")
	}

	// ---- 欠费账号（可用额度为负）即使赠金字段为 0 也应触发自动迁移 ----
	D := h.call("POST", "/api/account/tokens", map[string]any{
		"label": "账号D", "apiKey": "POOR-D-TOKEN", // mask：available=-100，未取过赠金到期
	})
	// 无效替代 Token 应在保存前被校验拒绝
	if code := h.doStatus("PUT", "/api/account/tokens/"+D["id"].(string)+"/replacement", map[string]any{
		"replacementToken": "BAD-TOKEN",
	}); code != 400 {
		t.Errorf("无效替代 Token 应校验失败返回 400，实际 %d", code)
	}
	// 带首尾空白应 trim 后保存；账号已欠费 → 立即触发迁移
	h.call("PUT", "/api/account/tokens/"+D["id"].(string)+"/replacement", map[string]any{
		"replacementToken": "  MOCK-D-REPL  ",
	})
	doneD := false
	deadline = nowPlus(30 * time.Second)
	for time.Now().Before(deadline) {
		events := h.callArray("GET", "/api/events?limit=200", nil)
		for _, e := range events {
			if ev, ok := e.(map[string]any); ok && str(ev["type"]) == "replace" &&
				strings.Contains(str(ev["message"]), "账号D") && strings.Contains(str(ev["message"]), "已作废") {
				doneD = true
			}
		}
		if doneD {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if !doneD {
		t.Fatal("欠费账号 D 未自动迁移到替代 Token（可用额度为负应触发）")
	}

	// ---- 迁移全部失败时不能作废旧 Token（否则旧实例失联仍继续计费）----
	E := h.call("POST", "/api/account/tokens", map[string]any{
		"label": "账号E", "apiKey": "POOR-E-TOKEN", // available=-100 欠费触发
	})
	// 在旧账号上预置一台实例（不经过面板，直接放 mock）
	mockVultrJSON(t, "POST", h.mockBase, "POOR-E-TOKEN", "/instances", map[string]any{
		"region": "nrt", "plan": "vc2-1c-2gb", "os_id": 1743, "label": "e-keep-instance",
	})
	h.call("PUT", "/api/account/tokens/"+E["id"].(string)+"/replacement", map[string]any{
		"replacementToken": "NOCREATE-REPL", // 该 token 列表正常但创建 422
	})
	keepOld := false
	failLogged := false
	deadline = nowPlus(30 * time.Second)
	for time.Now().Before(deadline) {
		events := h.callArray("GET", "/api/events?limit=200", nil)
		for _, e := range events {
			if ev, ok := e.(map[string]any); ok && str(ev["type"]) == "replace" &&
				strings.Contains(str(ev["message"]), "账号E") {
				if strings.Contains(str(ev["message"]), "原 Token 保留") {
					failLogged = true
				}
				if strings.Contains(str(ev["message"]), "已作废") {
					t.Errorf("迁移失败时不应作废原 Token: %v", ev)
				}
			}
		}
		if failLogged {
			keepOld = true
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if !keepOld {
		t.Fatal("替换 Token 创建失败时未保留原 Token（缺少「原 Token 保留」事件）")
	}
	for _, item := range h.callArray("GET", "/api/account/tokens", nil) {
		if k, ok := item.(map[string]any); ok && k["id"] == E["id"] {
			if k["invalidated"] == true {
				t.Errorf("迁移失败后账号 E 不应被标记作废: %v", k)
			}
			if k["hasReplacement"] != true {
				t.Errorf("迁移失败后账号 E 应保留替代 Token 配置以便重试: %v", k)
			}
		}
	}

	// ---- 在替代 Token 账号上预置一台旧实例：迁移前应被删除 ----
	staleResp := mockVultrJSON(t, "POST", h.mockBase, "MOCK-REPL-TOKEN", "/instances", map[string]any{
		"region": "nrt", "plan": "vc2-1c-2gb", "os_id": 1743, "label": "stale-repl-instance",
	})
	staleInst, _ := staleResp["instance"].(map[string]any)
	staleID, _ := staleInst["id"].(string)
	if staleID == "" {
		t.Fatal("预置替代 Token 账号旧实例失败：无实例 ID")
	}

	// ---- 两个账号都配替代 Token：A 赠金有效不迁移，B 赠金过期自动迁移 ----
	h.call("PUT", "/api/account/tokens/"+A["id"].(string)+"/replacement", map[string]any{
		"replacementToken": "MOCK-A-REPL",
	})
	h.call("PUT", "/api/account/tokens/"+B["id"].(string)+"/replacement", map[string]any{
		"replacementToken": "MOCK-REPL-TOKEN",
	})
	repl := h.callArray("GET", "/api/account/tokens", nil)
	for _, item := range repl {
		if k, ok := item.(map[string]any); ok && (k["id"] == A["id"] || k["id"] == B["id"]) {
			if k["hasReplacement"] != true {
				t.Errorf("替代 Token 配置保存失败: %v", k)
			}
		}
	}

	// ---- 等监测循环自动触发 B 的迁移（赠金过期，tick 1.5s）----
	triggered := false
	deadline = nowPlus(30 * time.Second)
	for time.Now().Before(deadline) {
		events := h.callArray("GET", "/api/events?limit=200", nil)
		triggered = false
		for _, e := range events {
			if ev, ok := e.(map[string]any); ok && str(ev["type"]) == "replace" &&
				strings.Contains(str(ev["message"]), "赠金已过期，实例开始迁移") {
				triggered = true
			}
		}
		if triggered {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !triggered {
		t.Fatal("赠金过期未自动触发账号替换")
	}

	// ---- 等迁移完成（事件日志出现「Token 已作废」）----
	done := false
	deadline = nowPlus(60 * time.Second)
	for time.Now().Before(deadline) {
		events := h.callArray("GET", "/api/events?limit=200", nil)
		done = false
		for _, e := range events {
			if ev, ok := e.(map[string]any); ok && str(ev["type"]) == "replace" &&
				strings.Contains(str(ev["message"]), "账号B") && strings.Contains(str(ev["message"]), "已作废") {
				done = true
			}
		}
		if done {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !done {
		t.Fatal("账号替换迁移完成但未记录「Token 已作废」事件")
	}

	// ---- 替代 Token 账号原有实例应已在迁移前被删除；新实例 os_id 应为原镜像 ID 数字 ----
	replList := mockVultrJSON(t, "GET", h.mockBase, "MOCK-REPL-TOKEN", "/instances", nil)
	migratedCount := 0
	if items, ok := replList["instances"].([]any); ok {
		for _, it := range items {
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			if m["id"] == staleID {
				t.Errorf("替代 Token 账号原有实例 %s 未在迁移前删除", staleID)
				continue
			}
			migratedCount++
			if osID, _ := m["os_id"].(float64); osID != 1743 {
				t.Errorf("迁移实例 os_id 应为镜像 ID 1743，实际 %v", m["os_id"])
			}
		}
	} else {
		t.Errorf("读取替代 Token 账号实例列表失败: %v", replList)
	}
	if migratedCount == 0 {
		t.Errorf("替代 Token 账号未找到迁移后的新实例")
	}

	// ---- 赠金过期账号 B 已作废、实例已迁走 ----
	tokens := h.callArray("GET", "/api/account/tokens", nil)
	for _, item := range tokens {
		if k, ok := item.(map[string]any); ok {
			if k["id"] == B["id"].(string) && k["invalidated"] != true {
				t.Errorf("赠金过期账号 B 作废标记失败: %v", k)
			}
			// 对照组：赠金有效的 A 不应被迁移
			if k["id"] == A["id"].(string) && k["invalidated"] == true {
				t.Errorf("赠金有效的账号 A 被误迁移作废: %v", k)
			}
		}
	}

	h.call("POST", "/api/instances/refresh", map[string]any{})
	list := h.call("GET", "/api/instances", nil)
	onB := 0
	for _, item := range asArray(list["instances"]) {
		if cfg, ok := item.(map[string]any); ok {
			if keyID, _ := cfg["keyId"].(string); keyID == B["id"].(string) {
				onB++
			}
		}
	}
	if onB != 0 {
		t.Errorf("赠金过期账号 B 上已无实例失败: B 剩 %d 台", onB)
	}

	// ---- 隔离后再次迁移不应重复触发（已作废直接跳过）----
	again := h.call("POST", "/api/account/tokens/"+B["id"].(string)+"/replace", nil)
	if status, _ := again["status"].(string); status != "no-replacement" {
		t.Errorf("已作废账号不再重复迁移失败: %v", again)
	}

	// ---- 事件日志已记录自愈与替换 ----
	events := h.callArray("GET", "/api/events?limit=200", nil)
	arr := events
	if len(arr) < 3 {
		t.Errorf("事件日志已记录自愈与替换失败：仅 %d 条", len(arr))
	}
	hasReplace, hasSelfHeal := false, false
	for _, e := range arr {
		if ev, ok := e.(map[string]any); ok {
			switch str(ev["type"]) {
			case "replace":
				hasReplace = true
			case "self-heal":
				hasSelfHeal = true
			}
		}
	}
	if !hasReplace || !hasSelfHeal {
		t.Errorf("事件日志已记录替换与自愈失败: replace=%v self-heal=%v", hasReplace, hasSelfHeal)
	}
}

// mockVultrJSON 直接调用 mock Vultr API（用于预置/核对替代 Token 账号上的实例）。
func mockVultrJSON(t *testing.T, method, base, token, path string, body any) map[string]any {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, base+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		t.Fatalf("mock %s %s 返回 %d: %s", method, path, resp.StatusCode, string(raw))
	}
	if len(raw) == 0 {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("解析 mock 响应失败: %v (%s)", err, string(raw))
	}
	return out
}

func TestE2EInstanceGuard(t *testing.T) {
	t.Log("=== 实例守护：外部删除自动重建 离线测试 ===")
	h := newHarness(t)
	h.login()

	// ---- 面板创建实例（保存开机脚本）----
	tok := h.call("POST", "/api/account/tokens", map[string]any{"label": "账号A", "apiKey": "MOCK-A-TOKEN"})
	h.call("POST", "/api/instances/refresh", nil)
	create := h.call("POST", "/api/account/instances", map[string]any{
		"keyId": tok["id"], "region": "nrt", "plan": "vc2-1c-2gb", "os_id": float64(1743),
		"label": "守护实例", "hostname": "guard-host", "tags": []string{"keep"},
		"saveScript": true, "requestId": "guard-create-1",
	})
	task := h.waitTask(create["taskId"].(string), "创建守护实例")
	oldID, _ := task["instanceId"].(string)
	if oldID == "" {
		t.Fatal("创建实例失败")
	}

	// 确认缓存里已有该实例（守护的数据源）
	list0 := instList(h.call("GET", "/api/instances", nil))
	if !hasInstance(list0, oldID) {
		t.Fatal("创建后实例列表缺少该实例，守护无数据可重建")
	}

	// 保存开机脚本 + DDNS 配置（重建后应迁移到新实例）
	h.call("PUT", "/api/instances/"+oldID+"/script", map[string]string{"script": "#!/bin/bash\necho guard"})
	h.call("PUT", "/api/cf", map[string]any{"email": "cf@example.com", "key": "cf-key"})
	h.call("PUT", "/api/instances/"+oldID+"/ddns", map[string]any{"enabled": true, "zoneId": "zone-1", "hostname": "guard.example.com"})
	// 旧实例的 SSH 密码（重建后应沿用）
	oldPw, _ := h.call("GET", "/api/instances/"+oldID+"/password", nil)["password"].(string)

	// ---- 模拟外部删除：直接打 mock 的 DELETE（面板缓存不动）----
	delReq, _ := http.NewRequest("DELETE", h.mockBase+"/instances/"+oldID, nil)
	delReq.Header.Set("Authorization", "Bearer MOCK-A-TOKEN")
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil || (delResp.StatusCode != 200 && delResp.StatusCode != 204) {
		t.Fatalf("模拟外部删除失败: err=%v status=%d", err, statusOf(delResp))
	}

	// ---- 守护循环（1.5s 一轮）检测到消失 → 自动重建 ----
	if !h.waitEvent(func(ev map[string]any) bool {
		return ev["type"] == "recreate"
	}, 30*time.Second) {
		t.Fatal("外部删除后未触发自动重建（事件日志无 recreate）")
	}

	// ---- 新实例出现：同 label / 同 tags / 脚本迁移 / DDNS 迁移 ----
	deadline := time.Now().Add(30 * time.Second)
	var newID string
	for time.Now().Before(deadline) {
		list := instList(h.call("GET", "/api/instances", nil))
		if !hasInstance(list, oldID) {
			for _, item := range list {
				if inst, ok := item.(map[string]any); ok && inst["label"] == "守护实例" {
					newID, _ = inst["id"].(string)
					break
				}
			}
			if newID != "" {
				break
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	if newID == "" || newID == oldID {
		t.Fatalf("自动重建失败：新实例未出现（old=%s new=%s）", oldID, newID)
	}

	// 重建沿用旧实例的 SSH 密码
	pwAfter := h.call("GET", "/api/instances/"+newID+"/password", nil)
	if got, _ := pwAfter["password"].(string); got != oldPw {
		t.Errorf("守护重建后 SSH 密码未沿用: old=%s new=%v", oldPw, pwAfter)
	}

	if sc := h.call("GET", "/api/instances/"+newID+"/script", nil); sc["script"] != "#!/bin/bash\necho guard" {
		t.Errorf("重建后开机脚本未迁移: %v", sc)
	}
	ddns := h.call("GET", "/api/instances/"+newID+"/ddns", nil)
	if ddns["zoneId"] != "zone-1" || ddns["hostname"] != "guard.example.com" {
		t.Errorf("重建后 DDNS 配置未迁移: %v", ddns)
	}
}

func instList(v map[string]any) []any {
	if l, ok := v["instances"].([]any); ok {
		return l
	}
	return nil
}

func hasInstance(list []any, id string) bool {
	for _, item := range list {
		if inst, ok := item.(map[string]any); ok && inst["id"] == id {
			return true
		}
	}
	return false
}

func statusOf(r *http.Response) int {
	if r == nil {
		return 0
	}
	return r.StatusCode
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

// TestManualRebuildDoesNotTriggerGuard 回归：手动删机重建期间旧实例消失是
// 面板自己干的，实例守护不得把它当成「外部删除」再重建一台（双份计费）。
func TestManualRebuildDoesNotTriggerGuard(t *testing.T) {
	h := newHarness(t)
	h.login()

	tok := h.call("POST", "/api/account/tokens", map[string]any{"label": "账号R", "apiKey": "MOCK-R-TOKEN"})
	h.call("POST", "/api/instances/refresh", nil)
	create := h.call("POST", "/api/account/instances", map[string]any{
		"keyId": tok["id"], "region": "nrt", "plan": "vc2-1c-2gb", "os_id": float64(1743),
		"label": "手动重建实例", "saveScript": true,
	})
	oldID := str(h.waitTask(str(create["taskId"]), "创建实例")["instanceId"])

	rebuild := h.call("POST", "/api/instances/"+oldID+"/rebuild", nil)
	newID := str(h.waitTask(str(rebuild["taskId"]), "手动重建")["instanceId"])
	if newID == "" || newID == oldID {
		t.Fatalf("手动重建未产生新实例: old=%s new=%s", oldID, newID)
	}

	// 守护循环 1.5s 一轮：再等两轮以上，确认没有额外的自动重建
	if h.waitEvent(func(ev map[string]any) bool {
		return ev["type"] == "recreate"
	}, 4*time.Second) {
		t.Fatal("手动重建触发了外部删除自动重建（守护未识别面板自己的重建）")
	}
	list := instList(h.call("GET", "/api/instances", nil))
	if len(list) != 1 {
		t.Fatalf("手动重建后实例数量应为 1，实际 %d: %v", len(list), list)
	}
	if !hasInstance(list, newID) || hasInstance(list, oldID) {
		t.Fatalf("缓存里应为新实例 %s、不含旧实例 %s", newID, oldID)
	}
}

// TestManualDeleteDoesNotTriggerGuard 回归：面板手动删除实例后守护不得自动重建。
// 守护在「云端已删除、缓存尚未更新」的窗口里会误判为外部删除。
func TestManualDeleteDoesNotTriggerGuard(t *testing.T) {
	h := newHarness(t)
	h.login()

	tok := h.call("POST", "/api/account/tokens", map[string]any{"label": "账号D", "apiKey": "MOCK-D-TOKEN"})
	h.call("POST", "/api/instances/refresh", nil)
	create := h.call("POST", "/api/account/instances", map[string]any{
		"keyId": tok["id"], "region": "nrt", "plan": "vc2-1c-2gb", "os_id": float64(1743),
		"label": "手动删除实例",
	})
	id := str(h.waitTask(str(create["taskId"]), "创建实例")["instanceId"])

	h.call("DELETE", "/api/instances/"+id, nil)

	if h.waitEvent(func(ev map[string]any) bool { return ev["type"] == "recreate" }, 4*time.Second) {
		t.Fatal("手动删除触发了外部删除自动重建")
	}
	if list := instList(h.call("GET", "/api/instances", nil)); len(list) != 0 {
		t.Fatalf("手动删除后实例仍在: %v", list)
	}
}
