package tests

import (
	"testing"
	"time"

	"vultr-panel/internal/store"
)

// TestRebuildInheritsSpentCost 回归：重建后「已花费」应继承旧实例的累计值，
// 而不是从新实例创建时间从零重算。修复前：重建后已花费归零，账单口径断裂。
func TestRebuildInheritsSpentCost(t *testing.T) {
	h := newHarness(t)
	h.login()

	key := h.call("POST", "/api/account/tokens", map[string]string{
		"provider": "linode", "label": "spend", "apiKey": "linode-token-spend",
	})
	keyID := str(key["id"])

	// 拉取选项（已花费估算与重建结转都依赖套餐月费）
	h.call("GET", "/api/account/options?provider=linode", nil)

	create := h.call("POST", "/api/account/instances", map[string]any{
		"keyId": keyID, "region": "us-east", "plan": "g6-nanode-1",
		"os": "linode/debian12", "label": "spend-inst", "password": "TestPass123!",
	})
	task := h.waitTask(str(create["taskId"]), "创建")
	instanceID := str(task["instanceId"])
	if instanceID == "" {
		t.Fatalf("创建未产生实例: %v", task)
	}

	// 把缓存里的创建时间改成 30 天前（mock 套餐月费 $12），模拟实例已存在一个月
	if c := h.store.GetCache(keyID); c != nil {
		insts := append([]store.Instance(nil), c.Instances...)
		for i := range insts {
			if insts[i].ID == instanceID {
				insts[i].DateCreated = time.Now().UTC().Add(-30 * 24 * time.Hour).Format(time.RFC3339)
			}
		}
		h.store.SetCache(keyID, insts)
	}

	rb := h.call("POST", "/api/instances/"+instanceID+"/rebuild", nil)
	task = h.waitTask(str(rb["taskId"]), "重建")
	if task["state"] != "done" {
		t.Fatalf("重建失败: %v", task)
	}
	newID := str(task["instanceId"])

	// 新实例刚创建（存在时长≈0），但已花费应继承旧实例约一个月的 $12
	list := h.call("GET", "/api/instances", nil)
	inst := list["instances"].([]any)[0].(map[string]any)
	if str(inst["id"]) != newID {
		t.Fatalf("实例 ID 不对: %v", inst)
	}
	if spent, ok := inst["spentCost"].(float64); !ok || spent < 10 {
		t.Errorf("重建后已花费未继承（应约 $12）: %v", inst["spentCost"])
	}
}
