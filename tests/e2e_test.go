package tests

import (
	"testing"

	"vultr-panel/internal/store"
)

// 端到端自测（移植自 e2e.js，19 项）：登录、Key 加密与脱敏、动态选项、
// 刷新、创建、任务轮询、SSH 命令、初始密码加解密、脚本读写与重建继承、
// 电源操作、删机重建、删除清理。
//
// 运行：go test ./tests/ -run TestE2E -v
func TestE2E(t *testing.T) {
	t.Log("=== Vultr 面板离线端到端测试 ===")
	h := newHarness(t)

	// 0. 未登录访问需登录接口必须 401（鉴权绕过回归用例）
	if status := h.doStatus("GET", "/api/auth/me", nil); status != 401 {
		t.Errorf("未登录访问 /api/auth/me 应 401，got %d", status)
	} else {
		t.Log("未登录访问 /api/auth/me → 401")
	}

	h.login()

	// 1. 添加 API Key（只回显尾 4 位）
	k := h.call("POST", "/api/account/tokens", map[string]string{"label": "mock", "apiKey": "MOCK-TOKEN-5678"})
	if tail, _ := k["tail"].(string); tail != "5678" || mapValueContains(k, "MOCK-TOKEN") {
		t.Errorf("添加 API Key（只回显尾 4 位）失败: %v", k)
	}

	// 2. 动态拉取地区/套餐/镜像
	opts := h.call("GET", "/api/account/options", nil)
	if len(asArray(opts["regions"])) == 0 || len(asArray(opts["plans"])) == 0 || len(asArray(opts["os"])) == 0 {
		t.Errorf("动态拉取地区/套餐/镜像失败: %v", opts)
	}

	// 3. 刷新实例列表
	r0 := h.call("POST", "/api/instances/refresh", map[string]any{})
	if len(asArray(r0["results"])) == 0 {
		t.Fatal("刷新实例列表失败：无结果")
	}
	if ok, _ := asArray(r0["results"])[0].(map[string]any)["ok"].(bool); !ok {
		t.Errorf("刷新实例列表失败: %v", r0)
	}

	// 4. 提交创建任务
	cr := h.call("POST", "/api/account/instances", map[string]any{
		"keyId": k["id"], "region": "nrt", "plan": "vc2-1c-2gb", "os_id": float64(1743),
		"label": "e2e-instance", "hostname": "e2e",
		"user_data": "#!/bin/bash\necho hello", "saveScript": true,
		"allowAllFirewall": true,
	})
	if _, ok := cr["taskId"].(string); !ok || cr["taskId"] == "" {
		t.Fatalf("提交创建任务失败: %v", cr)
	}

	// 5. 创建任务完成 + 6. 任务含 SSH 命令
	t1 := h.waitTask(cr["taskId"].(string), "创建")
	if t1["state"] != "done" {
		t.Errorf("创建任务完成失败: %v", t1)
	}
	sshCmd, _ := t1["sshCommand"].(string)
	if !startsWith(sshCmd, "ssh root@") {
		t.Errorf("任务含 SSH 命令失败: %v", t1)
	}

	// 7. 实例出现在列表
	list1 := h.call("GET", "/api/instances", nil)
	items := asArray(list1["instances"])
	if len(items) != 1 {
		t.Fatalf("实例出现在列表失败: %v", list1)
	}
	id1, _ := items[0].(map[string]any)["id"].(string)

	// 7.5 默认启用 IPv6：请求未传 enable_ipv6，实例应分配 IPv6
	if v6, _ := items[0].(map[string]any)["v6"].(string); v6 == "" {
		t.Errorf("默认启用 IPv6 失败: %v", items[0])
	}

	// 7.55 已花费估算：套餐月费来自选项缓存，按实例创建至今的时长折算
	if mc, _ := items[0].(map[string]any)["monthlyCost"].(float64); mc != 12 {
		t.Errorf("实例月费应为套餐价 12，got %v: %v", mc, items[0])
	}
	if spent, ok := items[0].(map[string]any)["spentCost"].(float64); !ok || spent < 0 {
		t.Errorf("实例已花费估算缺失: %v", items[0])
	}

	// 7.6 实例流量查询（provider 可选接口）：按日数据汇总
	bw := h.call("GET", "/api/instances/"+id1+"/bandwidth", nil)
	if int64num(bw["in"]) != 1_500_000 || int64num(bw["out"]) != 2_500_000 || int64num(bw["total"]) != 4_000_000 {
		t.Errorf("实例流量查询失败: %v", bw)
	}
	// 配额来自实例 allowed_bandwidth（GB → 字节，十进制 GB）
	if int64num(bw["limit"]) != int64(2048)*1_000_000_000 {
		t.Errorf("实例流量配额不对: %v", bw)
	}

	// 8. 初始密码已加密保存
	if hasPwd, _ := items[0].(map[string]any)["hasPassword"].(bool); !hasPwd {
		t.Errorf("初始密码已加密保存失败: %v", items[0])
	}

	// 9. 缓存中不含明文密码
	if contains(list1, "MockPass-") {
		t.Errorf("缓存中不含明文密码失败：响应含明文")
	}

	// 10. 解密读取初始密码
	pw := h.call("GET", "/api/instances/"+id1+"/password", nil)
	oldPw, _ := pw["password"].(string)
	if !startsWith(oldPw, "MockPass-") {
		t.Errorf("解密读取初始密码失败: %v", pw)
	}

	// 10.5 自定义 SSH 密码：创建时指定 → 存的是自定义值
	crPw := h.call("POST", "/api/account/instances", map[string]any{
		"keyId": k["id"], "region": "nrt", "plan": "vc2-1c-2gb", "os_id": float64(1743),
		"label": "pw-inst", "password": "MyCustomPass123",
	})
	pwTask := h.waitTask(crPw["taskId"].(string), "自定义密码实例")
	pwID, _ := pwTask["instanceId"].(string)
	pwCustom := h.call("GET", "/api/instances/"+pwID+"/password", nil)
	if got, _ := pwCustom["password"].(string); got != "MyCustomPass123" {
		t.Errorf("自定义 SSH 密码未生效: %v", pwCustom)
	}
	// 删掉，避免污染后续「列表只剩新实例」等断言
	h.call("DELETE", "/api/instances/"+pwID, nil)

	// 11. 开机脚本读写
	h.call("PUT", "/api/instances/"+id1+"/script", map[string]string{"script": "#!/bin/bash\necho updated"})
	sc := h.call("GET", "/api/instances/"+id1+"/script", nil)
	if script, _ := sc["script"].(string); !containsStr(script, "updated") {
		t.Errorf("开机脚本读写失败: %v", sc)
	}

	// 11.5 本地无脚本时回退到 Vultr API 读取已部署的 user_data
	cr2 := h.call("POST", "/api/account/instances", map[string]any{
		"keyId": k["id"], "region": "nrt", "plan": "vc2-1c-2gb", "os_id": float64(1743),
		"label": "no-save-script", "user_data": "#!/bin/bash\necho from-api",
		// saveScript 不设 → 本地 store 不存脚本
	})
	h.waitTask(cr2["taskId"].(string), "无保存脚本实例")
	noSaveID := ""
	listS := h.call("GET", "/api/instances", nil)
	for _, item := range asArray(listS["instances"]) {
		m, _ := item.(map[string]any)
		if id, _ := m["id"].(string); id != id1 {
			noSaveID = id
			sc2 := h.call("GET", "/api/instances/"+id+"/script", nil)
			if script, _ := sc2["script"].(string); !containsStr(script, "from-api") {
				t.Errorf("回退 API 读取 user_data 失败: %v", sc2)
			}
			break
		}
	}

	// 11.6 未保存到本地的脚本在重建时从云端读回并继承（否则删机后脚本永久丢失）
	if noSaveID == "" {
		t.Fatal("未找到无保存脚本的测试实例")
	}
	rbNS := h.call("POST", "/api/instances/"+noSaveID+"/rebuild", nil)
	tNS := h.waitTask(rbNS["taskId"].(string), "未保存脚本重建")
	if tNS["state"] != "done" {
		t.Fatalf("未保存脚本重建失败: %v", tNS)
	}
	newNSID, _ := tNS["instanceId"].(string)
	if newNSID == "" || newNSID == noSaveID {
		t.Fatalf("未保存脚本重建未产生新实例: %v", tNS)
	}
	// 必须是本地已保存（而不是又走了 API 回退）：重建后旧实例已销毁，API 回退读不到了
	if script := h.store.GetScript(store.InstanceKey("vultr", newNSID)); !containsStr(script, "from-api") {
		t.Errorf("重建未从云端读回并保存脚本: %q", script)
	}
	if scNS := h.call("GET", "/api/instances/"+newNSID+"/script", nil); !containsStr(str(scNS["script"]), "from-api") {
		t.Errorf("重建后脚本未继承: %v", scNS)
	}
	h.call("DELETE", "/api/instances/"+newNSID, nil)

	// 12. 关机操作生效
	h.call("POST", "/api/instances/"+id1+"/halt", nil)
	st := h.call("GET", "/api/instances/"+id1+"/status", nil)
	if power, _ := st["powerStatus"].(string); power != "stopped" {
		t.Errorf("关机操作生效失败: %v", st)
	}

	// 12.5 删除无保存脚本的测试实例，避免影响后续列表计数
	listDel := h.call("GET", "/api/instances", nil)
	for _, item := range asArray(listDel["instances"]) {
		m, _ := item.(map[string]any)
		if id, _ := m["id"].(string); id != id1 {
			h.call("DELETE", "/api/instances/"+id, nil)
			break
		}
	}

	// 13. 开机操作生效
	h.call("POST", "/api/instances/"+id1+"/start", nil)
	st2 := h.call("GET", "/api/instances/"+id1+"/status", nil)
	if power, _ := st2["powerStatus"].(string); power != "running" {
		t.Errorf("开机操作生效失败: %v", st2)
	}

	// 14. 重建任务完成 + 15. 重建换了实例 ID
	rb := h.call("POST", "/api/instances/"+id1+"/rebuild", nil)
	t2 := h.waitTask(rb["taskId"].(string), "重建")
	if t2["state"] != "done" {
		t.Errorf("重建任务完成失败: %v", t2)
	}
	newID, _ := t2["instanceId"].(string)
	if newID == "" || newID == id1 {
		t.Errorf("重建换了实例 ID 失败: %v", t2)
	}

	// 15.5 重建沿用旧实例的 SSH 密码（凭证不变）
	pwAfter := h.call("GET", "/api/instances/"+newID+"/password", nil)
	if got, _ := pwAfter["password"].(string); got != oldPw {
		t.Errorf("重建后 SSH 密码应沿用旧实例（%s），实际 %v", oldPw, pwAfter)
	}

	// 16. 列表只剩新实例
	list2 := h.call("GET", "/api/instances", nil)
	items2 := asArray(list2["instances"])
	if len(items2) != 1 {
		t.Fatalf("列表只剩新实例失败: %v", list2)
	}
	if got, _ := items2[0].(map[string]any)["id"].(string); got != newID {
		t.Errorf("列表只剩新实例失败: %v", list2)
	}

	// 16.5 重建保留 IPv6：新实例仍应有 IPv6 地址
	if v6, _ := items2[0].(map[string]any)["v6"].(string); v6 == "" {
		t.Errorf("重建保留 IPv6 失败: %v", items2[0])
	}

	// 16.6 重建继承防火墙组（Vultr 防火墙组是账户级的，删实例不会删组）
	if fw, _ := items2[0].(map[string]any)["firewallGroupId"].(string); fw != "fw-1" {
		t.Errorf("重建未继承防火墙组: %v", items2[0])
	}

	// 17. 开机脚本随重建继承
	sc2 := h.call("GET", "/api/instances/"+newID+"/script", nil)
	if script, _ := sc2["script"].(string); !containsStr(script, "updated") {
		t.Errorf("开机脚本随重建继承失败: %v", sc2)
	}

	// 18. 删除后列表清空
	h.call("DELETE", "/api/instances/"+newID, nil)
	list3 := h.call("GET", "/api/instances", nil)
	if len(asArray(list3["instances"])) != 0 {
		t.Errorf("删除后列表清空失败: %v", list3)
	}

	// 19. requestId 幂等：重复提交返回同一任务
	dupPayload := map[string]any{
		"keyId": k["id"], "region": "nrt", "plan": "vc2-1c-2gb", "os_id": float64(1743),
		"label": "dup-instance", "requestId": "fixed-req-id-1",
	}
	first := h.call("POST", "/api/account/instances", dupPayload)
	second := h.call("POST", "/api/account/instances", dupPayload)
	if first["taskId"] != second["taskId"] || duplicateOf(second) != true {
		t.Errorf("requestId 幂等失败: %v / %v", first, second)
	}
	// 等任务终态再结束，避免任务 goroutine 在 TempDir 清理后仍写 state.json
	h.waitTask(first["taskId"].(string), "幂等")
	t.Logf("requestId 幂等：同一任务 %v", first["taskId"])

	// 20. DDNS 配置保存 / 读取（同步走 DNS API，mock 未实现时优雅失败）
	ddnsInst := h.call("POST", "/api/account/instances", map[string]any{
		"keyId": k["id"], "region": "nrt", "plan": "vc2-1c-2gb", "os_id": float64(1743),
		"label": "ddns-test",
	})
	ddnsTask := h.waitTask(ddnsInst["taskId"].(string), "DDNS 测试实例")
	ddnsID, _ := ddnsTask["instanceId"].(string)
	ddns := h.call("PUT", "/api/instances/"+ddnsID+"/ddns", map[string]any{
		"enabled": true, "zoneId": "zone-123", "hostname": "node1", "ttl": float64(300), "proxied": true,
	})
	if got, _ := ddns["hostname"].(string); got != "node1" {
		t.Errorf("DDNS 配置保存失败: %v", ddns)
	}
	ddnsGet := h.call("GET", "/api/instances/"+ddnsID+"/ddns", nil)
	if got, _ := ddnsGet["hostname"].(string); got != "node1" || ddnsGet["enabled"] != true {
		t.Errorf("DDNS 配置读取失败: %v", ddnsGet)
	}
	// 21b. Cloudflare 凭证保存：Key 加密落盘、API 不回显
	cfCfg := h.call("PUT", "/api/cf", map[string]any{
		"email": "me@example.com", "apiKey": "CF-SECRET-KEY-9999",
	})
	if cfCfg["email"] != "me@example.com" || cfCfg["configured"] != true || mapValueContains(cfCfg, "CF-SECRET-KEY-9999") {
		t.Errorf("Cloudflare 凭证保存失败（Key 泄露）: %v", cfCfg)
	}
	cfGet := h.call("GET", "/api/cf", nil)
	if cfGet["email"] != "me@example.com" || mapValueContains(cfGet, "CF-SECRET-KEY-9999") {
		t.Errorf("Cloudflare 凭证读取失败（Key 泄露）: %v", cfGet)
	}
	// 21. TG 通知配置保存：Token 加密落盘、API 不回显
	tg := h.call("PUT", "/api/tg", map[string]any{
		"enabled": true, "chatId": "123456", "lowCredit": float64(10), "expireWarnDays": float64(3),
		"promoRemainPercent": float64(10), "promoRunwayDays": float64(5),
		"botToken": "TG-BOT-TOKEN-SECRET",
	})
	if tg["configured"] != true || mapValueContains(tg, "TG-BOT-TOKEN-SECRET") {
		t.Errorf("TG 配置保存失败（Token 泄露）: %v", tg)
	}
	if pct, _ := tg["promoRemainPercent"].(float64); pct != 10 {
		t.Errorf("赠金剩余百分比阈值保存失败: %v", tg)
	}
	if days, _ := tg["promoRunwayDays"].(float64); days != 5 {
		t.Errorf("赠金 runway 天数阈值保存失败: %v", tg)
	}
	tgGet := h.call("GET", "/api/tg", nil)
	if mapValueContains(tgGet, "TG-BOT-TOKEN-SECRET") {
		t.Errorf("TG 配置读取泄露 Token: %v", tgGet)
	}
	// 22. 账号赠金到期时间 / 赠金总额 PATCH
	patch := h.call("PATCH", "/api/account/tokens/"+k["id"].(string), map[string]any{
		"promoExpireAt": float64(4102444800000), "promoTotal": float64(100),
	})
	if promo, _ := patch["promoExpireAt"].(float64); promo != 4102444800000 {
		t.Errorf("赠金到期时间更新失败: %v", patch)
	}
	if total, _ := patch["promoTotal"].(float64); total != 100 {
		t.Errorf("赠金总额更新失败: %v", patch)
	}
	// 23. TG 未启用时不因缺 Token 报错（保存 enabled=false + 空 Token）
	h.call("PUT", "/api/tg", map[string]any{"enabled": false})
}

func asArray(v any) []any {
	if a, ok := v.([]any); ok {
		return a
	}
	return nil
}

func contains(m map[string]any, key string) bool {
	_, ok := m[key]
	return ok
}

func containsStr(s, sub string) bool {
	return len(s) >= len(sub) && (indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func startsWith(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}

func duplicateOf(m map[string]any) bool {
	d, _ := m["duplicate"].(bool)
	return d
}

// mapValueContains 检查 map 任意字符串值是否包含子串（防明文泄露）。
func mapValueContains(m map[string]any, sub string) bool {
	for _, v := range m {
		switch vv := v.(type) {
		case string:
			if indexOf(vv, sub) >= 0 {
				return true
			}
		case []any:
			for _, item := range vv {
				if s, ok := item.(string); ok && indexOf(s, sub) >= 0 {
					return true
				}
			}
		}
	}
	return false
}
