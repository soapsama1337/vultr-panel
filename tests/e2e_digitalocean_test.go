package tests

import (
	"strings"
	"testing"
)

// TestDigitalOceanProviderEndToEnd 验证第三个面板模块（DigitalOcean）：
// 注册厂商 → 添加账号 → 拉选项 → 刷新 → 创建 → 电源 → 删机重建 → 删除。
func TestDigitalOceanProviderEndToEnd(t *testing.T) {
	h := newHarness(t)
	h.login()

	providers := h.callArray("GET", "/api/providers", nil)
	found := false
	for _, p := range providers {
		if m, ok := p.(map[string]any); ok && str(m["id"]) == "digitalocean" {
			found = true
			if m["name"] != "DigitalOcean" {
				t.Errorf("厂商名称不对: %v", m)
			}
		}
	}
	if !found {
		t.Fatalf("厂商注册表缺少 digitalocean: %v", providers)
	}

	key := h.call("POST", "/api/account/tokens", map[string]any{
		"provider": "digitalocean", "label": "DO Mock", "apiKey": "do-token-1234",
	})
	if key["provider"] != "digitalocean" {
		t.Fatalf("账号 provider 未保存: %v", key)
	}
	keyID := str(key["id"])

	// 账户状态：DigitalOcean 不提供余额，必须标成「未知」而不是 $0（否则低额度告警误报）
	health := h.callArray("GET", "/api/account/health", nil)
	hd := findHealth(health, keyID)
	if hd == nil || hd["availableKnown"] != false {
		t.Errorf("DigitalOcean 余额未知时应标记 availableKnown=false: %v", hd)
	} else if !strings.Contains(str(hd["reason"]), "余额") {
		t.Errorf("DigitalOcean 账号状态应说明无法查询余额: %v", hd)
	}

	opts := h.call("GET", "/api/account/options?provider=digitalocean", nil)
	if len(opts["regions"].([]any)) == 0 || len(opts["plans"].([]any)) == 0 || len(opts["os"].([]any)) == 0 {
		t.Fatalf("DigitalOcean 选项为空: %v", opts)
	}

	res := h.call("POST", "/api/instances/refresh", map[string]any{})
	if results, _ := res["results"].([]any); len(results) != 1 || results[0].(map[string]any)["ok"] != true {
		t.Fatalf("刷新失败: %v", res)
	}

	create := h.call("POST", "/api/account/instances", map[string]any{
		"keyId": keyID, "region": "nyc3", "plan": "s-1vcpu-1gb",
		"os": "ubuntu-24-04-x64", "label": "do-test", "user_data": "echo hi", "saveScript": true,
	})
	task := h.waitTask(str(create["taskId"]), "创建 DigitalOcean Droplet")
	instanceID := str(task["instanceId"])
	if instanceID == "" || task["state"] != "done" {
		t.Fatalf("创建任务未完成: %v", task)
	}

	list := h.call("GET", "/api/instances", nil)
	instances := list["instances"].([]any)
	if len(instances) != 1 {
		t.Fatalf("实例列表数量不对: %v", instances)
	}
	inst := instances[0].(map[string]any)
	if inst["provider"] != "digitalocean" || str(inst["id"]) != instanceID {
		t.Fatalf("实例缺少 DigitalOcean 标识: %v", inst)
	}
	if !strings.HasPrefix(str(inst["sshCommand"]), "ssh root@") {
		t.Errorf("SSH 命令缺失: %v", inst["sshCommand"])
	}
	// 状态归一化成统一枚举
	if inst["state"] != "running" {
		t.Errorf("DigitalOcean 实例状态未归一化: %v", inst["state"])
	}

	// 6.5 实例流量查询：DO 监控指标单位 Mbps，按 60s 采样间隔积分
	// inbound 0.008 Mbps × 120s ÷ 8 × 1e6 = 120000 字节；outbound 翻倍
	bw := h.call("GET", "/api/instances/"+instanceID+"/bandwidth", nil)
	if int64num(bw["in"]) != 120000 || int64num(bw["out"]) != 240000 {
		t.Errorf("DigitalOcean 实例流量查询失败: %v", bw)
	}

	h.call("POST", "/api/instances/"+instanceID+"/halt", nil)
	h.call("POST", "/api/instances/"+instanceID+"/start", nil)
	h.call("POST", "/api/instances/"+instanceID+"/reboot", nil)

	rebuild := h.call("POST", "/api/instances/"+instanceID+"/rebuild", nil)
	rtask := h.waitTask(str(rebuild["taskId"]), "重建 DigitalOcean Droplet")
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
	if !strings.Contains(str(script["script"]), "echo hi") {
		t.Errorf("重建后脚本未跟随: %v", script)
	}

	h.call("DELETE", "/api/instances/"+newID, nil)
	list = h.call("GET", "/api/instances", nil)
	if len(list["instances"].([]any)) != 0 {
		t.Errorf("删除后实例仍在: %v", list)
	}
}
