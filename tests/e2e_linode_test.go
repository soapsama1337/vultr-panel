package tests

import (
	"strings"
	"testing"

	"vultr-panel/internal/store"
)

// TestLinodeProviderEndToEnd 验证融合后的 Linode 面板模块：
// 注册厂商 → 添加 Linode 账号 → 拉选项 → 刷新 → 创建 → 电源操作 →
// 脚本读写 → 删机重建 → 删除。
func TestLinodeProviderEndToEnd(t *testing.T) {
	h := newHarness(t)
	h.login()

	// 1) 厂商注册表同时包含 Vultr 与 Linode
	providers := h.callArray("GET", "/api/providers", nil)
	ids := map[string]bool{}
	for _, p := range providers {
		if m, ok := p.(map[string]any); ok {
			ids[str(m["id"])] = true
			if str(m["id"]) == "linode" {
				caps, _ := m["capabilities"].(map[string]any)
				if caps["power"] != true || caps["create"] != true || caps["script"] != true {
					t.Errorf("Linode 能力位不完整: %v", caps)
				}
			}
		}
	}
	if !ids["vultr"] || !ids["linode"] {
		t.Fatalf("厂商注册表缺少模块: %v", ids)
	}

	// 2) 同时添加 Linode 与 Vultr 账号：两个面板模块并存
	vultrKey := h.call("POST", "/api/account/tokens", map[string]any{
		"provider": "vultr", "label": "Vultr Mock", "apiKey": "vultr-token-1234",
	})
	if vultrKey["provider"] != "vultr" {
		t.Fatalf("Vultr 账号 provider 未保存: %v", vultrKey)
	}
	key := h.call("POST", "/api/account/tokens", map[string]any{
		"provider": "linode", "label": "Linode Mock", "apiKey": "linode-token-1234",
	})
	if key["provider"] != "linode" {
		t.Fatalf("账号 provider 未保存: %v", key)
	}
	keyID := str(key["id"])

	// 3) 选项按厂商独立缓存
	opts := h.call("GET", "/api/account/options?provider=linode", nil)
	if len(opts["regions"].([]any)) == 0 || len(opts["plans"].([]any)) == 0 || len(opts["os"].([]any)) == 0 {
		t.Fatalf("Linode 选项为空: %v", opts)
	}
	vultrOpts := h.call("GET", "/api/account/options?provider=vultr", nil)
	if len(vultrOpts["regions"].([]any)) == 0 {
		t.Fatalf("Vultr 选项不应受影响: %v", vultrOpts)
	}

	// 4) 刷新实例列表（两个账号都刷新）
	res := h.call("POST", "/api/instances/refresh", map[string]any{})
	if results, _ := res["results"].([]any); len(results) != 2 {
		t.Fatalf("刷新结果数量不对: %v", res)
	} else {
		for _, r := range results {
			if r.(map[string]any)["ok"] != true {
				t.Fatalf("刷新失败: %v", r)
			}
		}
	}

	// 5) 创建实例：异步任务 → 等待就绪
	create := h.call("POST", "/api/account/instances", map[string]any{
		"keyId": keyID, "region": "us-east", "plan": "g6-nanode-1",
		"os": "linode/debian12", "label": "ln-test", "password": "TestPass123!",
		"user_data": "echo boot-script", "saveScript": true,
	})
	taskID := str(create["taskId"])
	if taskID == "" {
		t.Fatalf("创建未返回任务 ID: %v", create)
	}
	task := h.waitTask(taskID, "创建 Linode 实例")
	instanceID := str(task["instanceId"])
	if instanceID == "" || str(task["state"]) != "done" {
		t.Fatalf("创建任务未完成: %v", task)
	}
	if !strings.HasPrefix(str(task["sshCommand"]), "ssh root@") {
		t.Errorf("SSH 命令缺失: %v", task["sshCommand"])
	}

	// 6) 实例出现在聚合列表，且带 provider 标识
	list := h.call("GET", "/api/instances", nil)
	instances := list["instances"].([]any)
	if len(instances) != 1 {
		t.Fatalf("实例列表数量不对: %v", instances)
	}
	inst := instances[0].(map[string]any)
	if inst["provider"] != "linode" || str(inst["id"]) != instanceID {
		t.Fatalf("实例缺少 Linode 标识: %v", inst)
	}
	// specs 必须从 Linode 实例对象映射到统一实例，否则前端显示 0 vCPU · 0 MB
	if int64num(inst["vcpuCount"]) != 1 || int64num(inst["ram"]) != 1024 || int64num(inst["disk"]) != 25600 {
		t.Errorf("Linode 规格未映射: %v", inst)
	}
	// 状态必须归一化成统一枚举，前端不再解析厂商状态词
	if inst["state"] != "running" {
		t.Errorf("Linode 实例状态未归一化: %v", inst["state"])
	}

	// 6.5 实例流量查询（Linode 本月 transfer：used 字节 + quota GB）
	bw := h.call("GET", "/api/instances/"+instanceID+"/bandwidth", nil)
	if int64num(bw["out"]) != 234567 || int64num(bw["limit"]) != 2000*1_000_000_000 {
		t.Errorf("Linode 实例流量查询失败: %v", bw)
	}

	// 7) 初始 root 密码已加密保存并可读回
	pw := h.call("GET", "/api/instances/"+instanceID+"/password", nil)
	if pw["password"] != "TestPass123!" {
		t.Errorf("密码未保存: %v", pw)
	}

	// 8) 电源操作
	h.call("POST", "/api/instances/"+instanceID+"/halt", nil)
	h.call("POST", "/api/instances/"+instanceID+"/start", nil)
	h.call("POST", "/api/instances/"+instanceID+"/reboot", nil)

	// 9) 开机脚本读写
	h.call("PUT", "/api/instances/"+instanceID+"/script", map[string]any{"script": "echo hello"})
	got := h.call("GET", "/api/instances/"+instanceID+"/script", nil)
	if !strings.Contains(str(got["script"]), "echo hello") {
		t.Errorf("脚本未保存: %v", got)
	}

	// 10) 删机重建：任务完成后旧实例消失、新实例出现，脚本跟随
	rebuild := h.call("POST", "/api/instances/"+instanceID+"/rebuild", nil)
	rtask := h.waitTask(str(rebuild["taskId"]), "重建 Linode 实例")
	newID := str(rtask["instanceId"])
	if newID == "" || newID == instanceID {
		t.Fatalf("重建未产生新实例: %v", rtask)
	}
	list = h.call("GET", "/api/instances", nil)
	instances = list["instances"].([]any)
	if len(instances) != 1 || str(instances[0].(map[string]any)["id"]) != newID {
		t.Fatalf("重建后缓存不对: %v", instances)
	}
	script := h.call("GET", "/api/instances/"+newID+"/script", nil)
	if !strings.Contains(str(script["script"]), "echo hello") {
		t.Errorf("重建后脚本未跟随: %v", script)
	}

	// 11) 删除实例并清理配置
	h.call("DELETE", "/api/instances/"+newID, nil)
	list = h.call("GET", "/api/instances", nil)
	if len(list["instances"].([]any)) != 0 {
		t.Errorf("删除后实例仍在: %v", list)
	}
	if pw := h.store.GetPassword(store.InstanceKey("linode", newID)); pw != "" {
		t.Errorf("删除后密码未清理: %q", pw)
	}
	if script := h.store.GetScript(store.InstanceKey("linode", newID)); script != "" {
		t.Errorf("删除后脚本未清理: %q", script)
	}
}

// TestLinodeBadCredential 验证 Linode 401 被归一化成「凭证失效」而不是把面板会话踢下线。
func TestLinodeBadCredential(t *testing.T) {
	h := newHarness(t)
	h.login()
	key := h.call("POST", "/api/account/tokens", map[string]any{
		"provider": "linode", "label": "bad", "apiKey": "BAD-linode-token",
	})
	keyID := str(key["id"])
	health := h.call("POST", "/api/account/tokens/"+keyID+"/check", nil)
	if health["ok"] != false || health["credentialInvalid"] != true {
		t.Fatalf("凭证失效未识别: %v", health)
	}
	// 面板会话仍有效
	if me := h.call("GET", "/api/auth/me", nil); me["username"] != "admin" {
		t.Fatalf("上游 401 不应踢掉面板会话: %v", me)
	}
}
