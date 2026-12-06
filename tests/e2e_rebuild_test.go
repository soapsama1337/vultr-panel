package tests

import (
	"testing"
)

// TestRebuildToleratesTransientPollError 回归：重建后等待就绪期间，GET 实例
// 接口偶发错误（限流/5xx）不应让任务失败——跳过本轮继续等，实例就绪后任务照常完成。
// 修复前：任何一次轮询出错直接失败，实例已创建却显示未就绪/关机状态，用户被迫手动处理。
func TestRebuildToleratesTransientPollError(t *testing.T) {
	h := newHarness(t)
	h.login()

	// FLAKY token：mock 对每个实例的首次 GET 返回 500（模拟瞬时 API 错误）
	key := h.call("POST", "/api/account/tokens", map[string]string{
		"label": "flaky", "apiKey": "FLAKY-TOKEN-1234",
	})
	keyID := str(key["id"])

	cr := h.call("POST", "/api/account/instances", map[string]any{
		"keyId": keyID, "region": "nrt", "plan": "vc2-1c-2gb", "os_id": float64(1743),
		"label": "flaky-inst",
	})
	t1 := h.waitTask(cr["taskId"].(string), "创建")
	if t1["state"] != "done" {
		t.Fatalf("创建任务应在瞬时轮询错误下完成: %v", t1)
	}
	oldID := str(t1["instanceId"])

	rb := h.call("POST", "/api/instances/"+oldID+"/rebuild", nil)
	t2 := h.waitTask(str(rb["taskId"]), "重建")
	if t2["state"] != "done" {
		t.Fatalf("重建任务应在瞬时轮询错误下完成: %v", t2)
	}
	newID := str(t2["instanceId"])
	if newID == "" || newID == oldID {
		t.Fatalf("重建未产生新实例: %v", t2)
	}
	st := h.call("GET", "/api/instances/"+newID+"/status", nil)
	if power, _ := st["powerStatus"].(string); power != "running" {
		t.Errorf("重建后新实例应在运行（瞬时轮询错误被容忍）: %v", st)
	}
}
