package tests

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"vultr-panel/internal/cf"
	"vultr-panel/internal/store"
)

// TestProviderNamespacingMigration 回归：旧版单厂商状态升级到多厂商结构时，
// 账号/实例补 provider，实例级配置键加 vultr: 前缀，单对象选项缓存归到 vultr。
func TestProviderNamespacingMigration(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	secretPath := filepath.Join(dir, "state.key")

	raw := `{"version":2,"groups":[],"users":[],` +
		`"keys":[{"id":"k1","ownerId":"u1","label":"old","tail":"1234"}],` +
		`"caches":{"k1":{"keyId":"k1","instances":[{"id":"inst-1","label":"one","osId":2625},{"id":"inst-2","osId":"linode/debian12"}],"fetchedAt":1}},` +
		`"options":{"regions":[{"id":"nrt"}],"plans":[],"os":[],"fetchedAt":1},` +
		`"scripts":{"inst-1":"echo hi"},` +
		`"passwords":{},` +
		`"selfHeal":{"inst-1":{"enabled":true,"keyId":"k1"}},` +
		`"ddns":{"inst-1":{"enabled":true,"hostname":"node1"}},` +
		`"tg":null,"cf":null,"events":[]}`
	if err := os.WriteFile(statePath, []byte(raw), 0o600); err != nil {
		t.Fatalf("写入状态文件失败: %v", err)
	}
	st, err := store.Open(statePath, secretPath, "")
	if err != nil {
		t.Fatalf("打开状态失败: %v", err)
	}
	keys := st.ListKeys("")
	if len(keys) != 1 || keys[0].Provider != "vultr" {
		t.Fatalf("账号 provider 未补齐: %+v", keys)
	}
	if got := st.GetScript(store.InstanceKey("vultr", "inst-1")); got != "echo hi" {
		t.Errorf("脚本未命名空间化: %q", got)
	}
	if cfg := st.GetSelfHeal(store.InstanceKey("vultr", "inst-1")); cfg == nil || cfg.Provider != "vultr" || cfg.InstanceID != "inst-1" {
		t.Errorf("自愈配置迁移不正确: %+v", cfg)
	}
	if cfg := st.GetDDNS(store.InstanceKey("vultr", "inst-1")); cfg == nil || cfg.Provider != "vultr" {
		t.Errorf("DDNS 配置迁移不正确: %+v", cfg)
	}
	if opts := st.GetOptions("vultr"); opts == nil || len(opts.Regions) != 1 {
		t.Errorf("旧选项缓存未归到 vultr: %+v", opts)
	}
	// 旧缓存的 osId 是 JSON 数字（Vultr），新缓存是字符串（Linode/DO slug）：
	// 统一类型后两种都必须能读入且不丢值。
	c := st.GetCache("k1")
	if c == nil || len(c.Instances) != 2 {
		t.Fatalf("缓存实例读取失败: %+v", c)
	}
	if got := string(c.Instances[0].OsID); got != "2625" {
		t.Errorf("旧数字 osId 未保留: %q", got)
	}
	if got := string(c.Instances[1].OsID); got != "linode/debian12" {
		t.Errorf("字符串 osId 未保留: %q", got)
	}
}

// TestDDNSPersistsAcrossRestart 回归：DDNS 配置必须跨重启保留。
// Open 对所有状态文件（含 v2）都走 migrateV1，曾漏拷 DDNS 字段，
// 导致每次重启面板 DDNS 配置全部丢失（脚本/自愈/密码都在，唯独 DDNS 消失）。
func TestDDNSPersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	secretPath := filepath.Join(dir, "state.key")

	st, err := store.Open(statePath, secretPath, "")
	if err != nil {
		t.Fatalf("首次打开状态失败: %v", err)
	}
	if _, err := st.SetDDNS(store.InstanceKey("vultr", "inst-1"), map[string]any{
		"enabled": true, "zoneId": "zone-1", "zoneName": "example.com",
		"hostname": "node1", "ttl": float64(600), "proxied": true,
	}); err != nil {
		t.Fatalf("保存 DDNS 配置失败: %v", err)
	}

	// 模拟重启：同一状态文件重新打开
	st2, err := store.Open(statePath, secretPath, "")
	if err != nil {
		t.Fatalf("重启打开状态失败: %v", err)
	}
	got := st2.GetDDNS(store.InstanceKey("vultr", "inst-1"))
	if got == nil {
		t.Fatal("重启后 DDNS 配置丢失")
	}
	if !got.Enabled || got.ZoneID != "zone-1" || got.ZoneName != "example.com" ||
		got.Hostname != "node1" || got.TTL != 600 || !got.Proxied {
		t.Errorf("重启后 DDNS 配置内容不完整: %+v", got)
	}
}

// TestCFAndTGPersistAcrossRestart 回归：Cloudflare 凭证与 Telegram 通知配置必须跨重启保留。
// Open 对所有状态文件（含 v2）都走 migrateV1，曾漏拷 CF/TG 字段，
// 导致每次重启面板 Cloudflare 配置（含加密的 API Key）和 Telegram 配置全部丢失。
func TestCFAndTGPersistAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	secretPath := filepath.Join(dir, "state.key")

	st, err := store.Open(statePath, secretPath, "")
	if err != nil {
		t.Fatalf("首次打开状态失败: %v", err)
	}
	if _, err := st.SetCF(map[string]any{
		"email": "me@example.com", "apiKey": "cf-secret-key",
		"zoneId": "zone-1", "zoneName": "example.com",
	}); err != nil {
		t.Fatalf("保存 Cloudflare 配置失败: %v", err)
	}
	if _, err := st.SetTG(map[string]any{
		"chatId": "12345", "botToken": "bot-secret", "enabled": true,
	}); err != nil {
		t.Fatalf("保存 Telegram 配置失败: %v", err)
	}

	// 模拟重启：同一状态文件重新打开
	st2, err := store.Open(statePath, secretPath, "")
	if err != nil {
		t.Fatalf("重启打开状态失败: %v", err)
	}
	cfCfg := st2.PublicCF()
	if !cfCfg.Configured || cfCfg.Email != "me@example.com" || cfCfg.ZoneID != "zone-1" || cfCfg.ZoneName != "example.com" {
		t.Errorf("重启后 Cloudflare 配置丢失: %+v", cfCfg)
	}
	if key, err := st2.CFKey(); err != nil || key != "cf-secret-key" {
		t.Errorf("重启后 Cloudflare Key 无法解密: key=%q err=%v", key, err)
	}
	tgCfg := st2.PublicTG()
	if !tgCfg.Configured || tgCfg.ChatID != "12345" || !tgCfg.Enabled {
		t.Errorf("重启后 Telegram 配置丢失: %+v", tgCfg)
	}
}

// TestCFTokenMode 回归：仅用 scoped Token（邮箱留空）保存 Cloudflare 凭证必须被接受。
// 之前前端强制邮箱必填，Token 用户根本存不进去；后端 handlePutCF 本就允许 Token 模式。
func TestCFTokenMode(t *testing.T) {
	h := newHarness(t)
	h.login()

	cfCfg := h.call("PUT", "/api/cf", map[string]any{
		"email": "", "apiKey": "cfut_TOKEN_ONLY_1234",
	})
	if cfCfg["email"] != "" || cfCfg["configured"] != true || mapValueContains(cfCfg, "cfut_TOKEN_ONLY_1234") {
		t.Errorf("Token 模式保存失败: %v", cfCfg)
	}

	// 只改邮箱、Key 留空 = 保留原值
	cfCfg2 := h.call("PUT", "/api/cf", map[string]any{
		"email": "me@example.com",
	})
	if cfCfg2["email"] != "me@example.com" || cfCfg2["configured"] != true {
		t.Errorf("保留原 Key 保存失败: %v", cfCfg2)
	}

	// 邮箱与 Key 全空应被拒
	if sc := h.doStatus("PUT", "/api/cf", map[string]any{"email": "", "apiKey": ""}); sc != 400 {
		t.Errorf("邮箱与 Key 全空应返回 400，实际 %d", sc)
	}
}

// TestDDNSMigratesFromV1 回归：Node 版 v1 状态文件的 DDNS 配置迁移到 Go 版不能丢。
func TestDDNSMigratesFromV1(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	secretPath := filepath.Join(dir, "state.key")

	v1 := `{"version":1,"groups":[],"users":[],"keys":[],"cache":{},` +
		`"options":null,"scripts":{},"passwords":{},"selfHeal":{},` +
		`"ddns":{"inst-1":{"enabled":true,"zoneId":"zone-1","hostname":"node1","ttl":300}},` +
		`"tg":null,"cf":null,"events":[]}`
	if err := os.WriteFile(statePath, []byte(v1), 0o600); err != nil {
		t.Fatalf("写入 v1 状态文件失败: %v", err)
	}

	st, err := store.Open(statePath, secretPath, "")
	if err != nil {
		t.Fatalf("迁移打开状态失败: %v", err)
	}
	got := st.GetDDNS(store.InstanceKey("vultr", "inst-1"))
	if got == nil {
		t.Fatal("v1 迁移后 DDNS 配置丢失")
	}
	if !got.Enabled || got.ZoneID != "zone-1" || got.Hostname != "node1" {
		t.Errorf("v1 迁移后 DDNS 配置内容不完整: %+v", got)
	}
}

// TestDDNSSkipsSyncWhenIPUnchanged 回归：IP 未变化时周期同步不得打 Cloudflare API。
// 手动「立即同步」仍校验一次（可修复记录被外部改动的情况）。
func TestDDNSSkipsSyncWhenIPUnchanged(t *testing.T) {
	cfMock := NewMockCloudflare()
	orig := cf.BaseURL
	cf.BaseURL = cfMock.Start()
	t.Cleanup(func() { cf.BaseURL = orig })
	t.Cleanup(cfMock.Close)

	h := newHarness(t)
	h.login()
	tok := h.call("POST", "/api/account/tokens", map[string]any{"label": "mock", "apiKey": "MOCK-TOKEN-5678"})
	keyID, _ := tok["id"].(string)
	inst := h.call("POST", "/api/account/instances", map[string]any{
		"keyId": keyID, "region": "nrt", "plan": "vc2-1c-2gb",
		"os_id": float64(1743), "label": "ddns-skip",
	})
	task := h.waitTask(inst["taskId"].(string), "创建实例")
	instID, _ := task["instanceId"].(string)

	// Cloudflare 配置（Token 模式，邮箱空）+ DDNS 配置
	h.call("PUT", "/api/cf", map[string]any{"email": "", "apiKey": "cfut_mock_token"})
	h.call("PUT", "/api/instances/"+instID+"/ddns", map[string]any{
		"enabled": true, "zoneId": "zone-1", "hostname": "node1", "ttl": float64(300),
	})

	// 手动同步（force）：首次无 lastIp → 打 CF 并记录 lastIp
	h.call("POST", "/api/instances/"+instID+"/ddns/sync", nil)
	if got := cfMock.Gets(); got != 1 {
		t.Errorf("首次同步应查询 1 次 DNS 记录，实际 %d", got)
	}
	cfg := h.call("GET", "/api/instances/"+instID+"/ddns", nil)
	if ip, _ := cfg["lastIp"].(string); ip == "" {
		t.Errorf("同步成功应记录 lastIp: %v", cfg)
	}

	// 等监测 tick（IP 未变）：CF 查询次数必须保持 1（跳过生效）
	time.Sleep(4 * time.Second)
	if got := cfMock.Gets(); got != 1 {
		t.Errorf("IP 未变仍打 Cloudflare（跳过失效）: gets=%d writes=%d", got, cfMock.Writes())
	}
}

// TestDDNSGlobalZoneFallback 回归：实例 DDNS 未设置 zoneId 时回退全局默认 Zone；
// 实例单独设置 zoneId 时优先用实例的。
func TestDDNSGlobalZoneFallback(t *testing.T) {
	cfMock := NewMockCloudflare()
	orig := cf.BaseURL
	cf.BaseURL = cfMock.Start()
	t.Cleanup(func() { cf.BaseURL = orig })
	t.Cleanup(cfMock.Close)

	h := newHarness(t)
	h.login()
	tok := h.call("POST", "/api/account/tokens", map[string]any{"label": "mock", "apiKey": "MOCK-TOKEN-5678"})
	keyID, _ := tok["id"].(string)
	inst := h.call("POST", "/api/account/instances", map[string]any{
		"keyId": keyID, "region": "nrt", "plan": "vc2-1c-2gb",
		"os_id": float64(1743), "label": "ddns-zone",
	})
	task := h.waitTask(inst["taskId"].(string), "创建实例")
	instID, _ := task["instanceId"].(string)

	// 全局默认 Zone（只配 zoneId，不配 zoneName）
	h.call("PUT", "/api/cf", map[string]any{"email": "", "apiKey": "cfut_mock_token", "zoneId": "zone-global"})

	// 实例 DDNS 不填 zoneId → 应回退全局 zone-global
	h.call("PUT", "/api/instances/"+instID+"/ddns", map[string]any{
		"enabled": true, "hostname": "node1", "ttl": float64(300),
	})
	h.call("POST", "/api/instances/"+instID+"/ddns/sync", nil)
	if z := cfMock.LastZone(); z != "zone-global" {
		t.Errorf("未设实例 Zone 应回退全局 zone-global，实际 %q", z)
	}

	// 实例单独设置 zoneId → 优先实例的
	h.call("PUT", "/api/instances/"+instID+"/ddns", map[string]any{
		"enabled": true, "zoneId": "zone-1", "hostname": "node2", "ttl": float64(300),
	})
	h.call("POST", "/api/instances/"+instID+"/ddns/sync", nil)
	if z := cfMock.LastZone(); z != "zone-1" {
		t.Errorf("实例 Zone 应优先于全局，实际 %q", z)
	}
}

// TestRebuildStats 回归：重建记录按实例累计，重建后历史迁到新实例 ID，未知实例为 0。
func TestRebuildStats(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "state.json"), filepath.Join(dir, "state.key"), "")
	if err != nil {
		t.Fatalf("打开状态失败: %v", err)
	}
	ik := store.InstanceKey("vultr", "inst-1")
	st.RecordRebuild(ik)
	st.RecordRebuild(ik)
	if day, week, month := st.RebuildStats(ik); day != 2 || week != 2 || month != 2 {
		t.Errorf("重建计数错误: day=%d week=%d month=%d", day, week, month)
	}
	// 重建后历史迁到新实例 ID，计数连续累计
	newIK := store.InstanceKey("vultr", "inst-2")
	st.MoveRebuilds(ik, newIK)
	st.RecordRebuild(newIK)
	// 迁移带来 2 条历史 + 本次重建 = 3
	if day, week, month := st.RebuildStats(newIK); day != 3 || week != 3 || month != 3 {
		t.Errorf("迁移后计数错误: day=%d week=%d month=%d", day, week, month)
	}
	if day, week, month := st.RebuildStats(ik); day != 0 || week != 0 || month != 0 {
		t.Errorf("旧实例 ID 应无记录: day=%d week=%d month=%d", day, week, month)
	}
}
