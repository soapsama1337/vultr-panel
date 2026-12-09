package tests

import (
	"strings"
	"testing"
)

// TestAWSProviderEndToEnd 验证 AWS 面板模块（EC2 + Lightsail 双服务）：
// 注册厂商 → 添加账号（JSON 凭证含 promo）→ 健康检查（赠金自动领取）→ 拉选项（两类 plan/os）
// → 刷新 → 创建 EC2 → 电源操作 → 重建 → 创建 Lightsail → 删除。
func TestAWSProviderEndToEnd(t *testing.T) {
	h := newHarness(t)
	h.login()

	// 1) 厂商注册表含 aws
	providers := h.callArray("GET", "/api/providers", nil)
	found := false
	for _, p := range providers {
		if m, ok := p.(map[string]any); ok && str(m["id"]) == "aws" {
			found = true
			if !strings.Contains(str(m["name"]), "AWS") {
				t.Errorf("AWS 厂商名称不对: %v", m)
			}
		}
	}
	if !found {
		t.Fatalf("厂商注册表缺少 aws: %v", providers)
	}

	// 2) 添加账号：凭证为 JSON（ak/sk/region/svc/promo），promo 自动领取后赠金同步
	key := h.call("POST", "/api/account/tokens", map[string]any{
		"provider": "aws", "label": "AWS Mock",
		"apiKey": `{"ak":"AKIAMOCKEXAMPLE12345","sk":"mocksecret","region":"us-east-1","svc":"ec2","promo":"GOODPROMO"}`,
	})
	if key["provider"] != "aws" {
		t.Fatalf("账号 provider 未保存: %v", key)
	}
	keyID := str(key["id"])
	if keyID == "" {
		t.Fatalf("账号缺少 id: %v", key)
	}

	// 3) 账户健康：ok 且赠金已领取（credit 或 available 为 100），额度已知、凭证未失效
	health := h.callArray("GET", "/api/account/health", nil)
	hd := findHealth(health, keyID)
	if hd == nil {
		t.Fatalf("健康列表缺少该账号: %v", health)
	}
	if hd["ok"] != true {
		t.Errorf("AWS 账号健康检查未通过: %v", hd)
	}
	if hd["credentialInvalid"] == true {
		t.Errorf("AWS 账号被判定凭证失效: %v", hd)
	}
	if numFieldOf(hd, "credit") != 100 && numFieldOf(hd, "available") != 100 {
		t.Errorf("AWS promo 赠金未同步（credit/available 应为 100）: %v", hd)
	}
	if hd["availableKnown"] != true {
		t.Errorf("AWS 可用额度应为已知（availableKnown=true）: %v", hd)
	}

	// 4) 选项：regions/plans/os 非空，且 plans/os 各含 ec2 与 lightsail 两类
	opts := h.call("GET", "/api/account/options?provider=aws", nil)
	regions, _ := opts["regions"].([]any)
	plans, _ := opts["plans"].([]any)
	oses, _ := opts["os"].([]any)
	if len(regions) == 0 || len(plans) == 0 || len(oses) == 0 {
		t.Fatalf("AWS 选项为空: %v", opts)
	}
	hasPrefixed := func(list []any, prefix string) bool {
		for _, it := range list {
			if m, ok := it.(map[string]any); ok {
				if strings.HasPrefix(str(m["id"]), prefix) || str(m["family"]) == strings.TrimSuffix(prefix, ":") {
					return true
				}
			}
		}
		return false
	}
	if !hasPrefixed(plans, "ec2:") || !hasPrefixed(plans, "lightsail:") {
		t.Errorf("AWS plans 缺少 ec2/lightsail 两类: %v", plans)
	}
	if !hasPrefixed(oses, "ec2:") || !hasPrefixed(oses, "lightsail:") {
		t.Errorf("AWS os 缺少 ec2/lightsail 两类: %v", oses)
	}

	// 5) 刷新实例列表
	res := h.call("POST", "/api/instances/refresh", map[string]any{})
	if results, _ := res["results"].([]any); len(results) != 1 || results[0].(map[string]any)["ok"] != true {
		t.Fatalf("刷新失败: %v", res)
	}

	// 6) 创建 EC2 实例
	create := h.call("POST", "/api/account/instances", map[string]any{
		"keyId": keyID, "region": "us-east-1", "plan": "ec2:t3.micro",
		"os": "ec2:al2023", "label": "aws-ec2-test", "user_data": "echo hi", "saveScript": true,
	})
	task := h.waitTask(str(create["taskId"]), "创建 AWS EC2 实例")
	ec2ID := str(task["instanceId"])
	if !strings.HasPrefix(ec2ID, "ec2:") || task["state"] != "done" {
		t.Fatalf("创建 EC2 任务未完成或 ID 不对: %v", task)
	}

	// 7) 实例列表：1 个、provider=aws、ssh 命令存在、状态已归一化非空
	list := h.call("GET", "/api/instances", nil)
	instances := list["instances"].([]any)
	if len(instances) != 1 {
		t.Fatalf("实例列表数量不对: %v", instances)
	}
	inst := instances[0].(map[string]any)
	if inst["provider"] != "aws" || str(inst["id"]) != ec2ID {
		t.Fatalf("实例缺少 AWS/EC2 标识: %v", inst)
	}
	if !strings.HasPrefix(str(inst["sshCommand"]), "ssh ") {
		t.Errorf("SSH 命令缺失: %v", inst["sshCommand"])
	}
	if str(inst["state"]) == "" {
		t.Errorf("AWS 实例状态未归一化为空: %v", inst)
	}

	// 8) 电源操作：halt → start → reboot 均应成功
	h.call("POST", "/api/instances/"+ec2ID+"/halt", nil)
	h.call("POST", "/api/instances/"+ec2ID+"/start", nil)
	h.call("POST", "/api/instances/"+ec2ID+"/reboot", nil)

	// 9) 重建：新 ID 仍为 ec2: 前缀且不同于旧 ID
	rebuild := h.call("POST", "/api/instances/"+ec2ID+"/rebuild", nil)
	rtask := h.waitTask(str(rebuild["taskId"]), "重建 AWS EC2 实例")
	ec2ID = str(rtask["instanceId"])
	if !strings.HasPrefix(ec2ID, "ec2:") || ec2ID == "" {
		t.Fatalf("重建后 EC2 实例 ID 不对: %v", rtask)
	}
	oldEc2ID := str(instances[0].(map[string]any)["id"])
	if ec2ID == oldEc2ID {
		t.Fatalf("重建未产生新实例: %v", rtask)
	}

	// 10) 创建 Lightsail 实例，列表共 2 个
	createLS := h.call("POST", "/api/account/instances", map[string]any{
		"keyId": keyID, "region": "us-east-1", "plan": "lightsail:nano_3_0",
		"os": "lightsail:ubuntu_24_04", "label": "aws-ls-test", "user_data": "echo hi", "saveScript": true,
	})
	lstask := h.waitTask(str(createLS["taskId"]), "创建 AWS Lightsail 实例")
	lsID := str(lstask["instanceId"])
	if !strings.HasPrefix(lsID, "lightsail:") || lstask["state"] != "done" {
		t.Fatalf("创建 Lightsail 任务未完成或 ID 不对: %v", lstask)
	}
	list = h.call("GET", "/api/instances", nil)
	if got := list["instances"].([]any); len(got) != 2 {
		t.Fatalf("Lightsail 创建后实例列表应为 2 个: %v", got)
	}

	// 11) 删除两个实例后列表为空
	h.call("DELETE", "/api/instances/"+ec2ID, nil)
	h.call("DELETE", "/api/instances/"+lsID, nil)
	list = h.call("GET", "/api/instances", nil)
	if len(list["instances"].([]any)) != 0 {
		t.Errorf("删除后实例仍在: %v", list)
	}
}
