package tests

import (
	"testing"
)

// TestLinodeDeleteRemovesDisks 回归：Linode 删机后磁盘仍残留（计费照走）。
// 修复：删机前显式删除实例的全部磁盘；磁盘删不掉则中止删机（不做半吊子删除）。
func TestLinodeDeleteRemovesDisks(t *testing.T) {
	h := newHarness(t)
	h.login()

	key := h.call("POST", "/api/account/tokens", map[string]string{
		"provider": "linode", "label": "disk-test", "apiKey": "linode-token-disk",
	})
	keyID := str(key["id"])

	create := h.call("POST", "/api/account/instances", map[string]any{
		"keyId": keyID, "region": "us-east", "plan": "g6-nanode-1",
		"os": "linode/debian12", "label": "disk-inst", "password": "TestPass123!",
	})
	task := h.waitTask(str(create["taskId"]), "创建")
	instanceID := str(task["instanceId"])
	if instanceID == "" {
		t.Fatalf("创建未产生实例: %v", task)
	}

	// 创建后应有一块磁盘
	disks := h.linode.disks["linode-token-disk"]
	if len(disks) != 1 {
		t.Fatalf("创建后应有 1 块磁盘: %v", disks)
	}

	// 删除实例：磁盘应一并删除
	h.call("DELETE", "/api/instances/"+instanceID, nil)
	if len(h.linode.disks["linode-token-disk"]) != 0 {
		t.Fatalf("删机后磁盘残留: %v", h.linode.disks["linode-token-disk"])
	}
}

// TestLinodeDeleteToleratesMissingDisk 回归：删机时磁盘列表里出现「已不存在」
// 的磁盘（并发删除/已清理过，Linode 返回 404）不应让整个删机失败——404 视为
// 已删除，继续删其余磁盘与实例。修复前：删机直接报「删除磁盘 999999 失败」。
func TestLinodeDeleteToleratesMissingDisk(t *testing.T) {
	h := newHarness(t)
	h.login()

	key := h.call("POST", "/api/account/tokens", map[string]string{
		"provider": "linode", "label": "ghost-disk", "apiKey": "linode-token-GHOSTDISK",
	})
	keyID := str(key["id"])

	create := h.call("POST", "/api/account/instances", map[string]any{
		"keyId": keyID, "region": "us-east", "plan": "g6-nanode-1",
		"os": "linode/debian12", "label": "ghost-inst", "password": "TestPass123!",
	})
	task := h.waitTask(str(create["taskId"]), "创建")
	instanceID := str(task["instanceId"])
	if instanceID == "" {
		t.Fatalf("创建未产生实例: %v", task)
	}

	// 删除实例：磁盘列表含幽灵盘 999999（删时 404），真实磁盘应一并删除
	h.call("DELETE", "/api/instances/"+instanceID, nil)
	if n := len(h.linode.disks["linode-token-GHOSTDISK"]); n != 0 {
		t.Fatalf("删机后真实磁盘残留: %v", h.linode.disks["linode-token-GHOSTDISK"])
	}
}
