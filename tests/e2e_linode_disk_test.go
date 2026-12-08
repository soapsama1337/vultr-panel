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
