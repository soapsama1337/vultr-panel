package tests

import (
	"testing"

	"vultr-panel/internal/store"
)

// TestLinodeRebuildFallsBackWhenImageStale 回归：重建时缓存里的镜像已被
// Linode 下架/删除（发行版退役、私有镜像过期），API 返回 400
// "image is not valid"。修复前：重建直接失败，旧实例已删、新实例建不出，
// 用户只能手动重建。修复后：自动回退到当前可用的默认发行版镜像完成重建，
// 并在任务步骤里明示镜像被替换。
func TestLinodeRebuildFallsBackWhenImageStale(t *testing.T) {
	h := newHarness(t)
	h.login()

	key := h.call("POST", "/api/account/tokens", map[string]string{
		"provider": "linode", "label": "stale-image", "apiKey": "linode-token-stale",
	})
	keyID := str(key["id"])

	// 正常创建一台实例，随后把缓存里的镜像改成已下架的 linode/ghost
	//（mock 对该镜像一律返回 400 image is not valid）
	create := h.call("POST", "/api/account/instances", map[string]any{
		"keyId": keyID, "region": "us-east", "plan": "g6-nanode-1",
		"os": "linode/debian12", "label": "stale-inst", "password": "TestPass123!",
	})
	task := h.waitTask(str(create["taskId"]), "创建")
	instanceID := str(task["instanceId"])
	if instanceID == "" {
		t.Fatalf("创建未产生实例: %v", task)
	}
	if c := h.store.GetCache(keyID); c != nil {
		insts := append([]store.Instance(nil), c.Instances...)
		for i := range insts {
			if insts[i].ID == instanceID {
				insts[i].OS = "linode/ghost"
				insts[i].OsID = store.OSID("linode/ghost")
			}
		}
		h.store.SetCache(keyID, insts)
	}

	rb := h.call("POST", "/api/instances/"+instanceID+"/rebuild", nil)
	task = h.waitTask(str(rb["taskId"]), "重建")
	if task["state"] != "done" {
		t.Fatalf("镜像失效时重建应回退默认镜像完成: %v", task)
	}
	newID := str(task["instanceId"])
	if newID == "" || newID == instanceID {
		t.Fatalf("重建未产生新实例: %v", task)
	}

	// 任务步骤应明示原镜像失效、改用了默认镜像
	found := false
	for _, s := range task["steps"].([]any) {
		if label, _ := s.(map[string]any)["label"].(string); label == "原镜像 linode/ghost 已失效，改用默认镜像 linode/debian12" {
			found = true
		}
	}
	if !found {
		t.Errorf("任务步骤未明示镜像回退: %v", task["steps"])
	}

	// 新实例应以默认镜像（linode/debian12）创建
	list := h.call("GET", "/api/instances", nil)
	instances := list["instances"].([]any)
	if len(instances) != 1 {
		t.Fatalf("重建后实例数量不对: %v", instances)
	}
	inst := instances[0].(map[string]any)
	if str(inst["id"]) != newID || str(inst["os"]) != "linode/debian12" {
		t.Fatalf("新实例未以默认镜像创建: %v", inst)
	}
}
