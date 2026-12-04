// Package monitor 后台监测：被墙自愈（换 IP）+ 账号组故障替换。
//
// 关键判定（改代码前必须知道）：
//   - 只有 DELETE 才停计费，所以「换 IP」= 删机重建，必须有每日上限防止费用失控
//   - 账号可用额度 = -balance - pending_charges，balance 为负数是信用额度不是欠费
//   - 探测接口自身不可达（网络层失败）返回 error，不计入失败次数，避免误判导致误删机
//   - 触发重建后 15 分钟冷却期，期间不再探测该机
package monitor

import (
	"fmt"
	"encoding/base64"
	"log"
	"slices"
	"sync"
	"time"

	"vultr-panel/internal/probe"
	"vultr-panel/internal/store"
	"vultr-panel/internal/task"
	"vultr-panel/internal/vultr"
)

const (
	rebuildCooldown = 15 * time.Minute
	groupInterval   = time.Minute
)

func today() string { return time.Now().UTC().Format("2006-01-02") }

// Vultr 的 balance 为负数表示有信用额度（赠送金/预存款）。
func AvailableCredit(account map[string]any) float64 {
	return -numField(account, "balance") - numField(account, "pending_charges")
}

func numField(m map[string]any, key string) float64 {
	switch n := m[key].(type) {
	case float64:
		return n
	case string:
		var f float64
		fmt.Sscanf(n, "%f", &f)
		return f
	}
	return 0
}

func strField(m map[string]any, key string) string {
	if s, ok := m[key].(string); ok {
		return s
	}
	return ""
}

func strSliceField(m map[string]any, key string) []string {
	if s, ok := m[key].([]any); ok {
		out := make([]string, 0, len(s))
		for _, item := range s {
			if ks, ok := item.(string); ok {
				out = append(out, ks)
			}
		}
		return out
	}
	return []string{}
}

// Deps 是监测所需的依赖注入。
type Deps struct {
	Store             *store.Store
	NewClient         func(keyID string) *vultr.Client
	GetInstance       func(keyID, instanceID string) *vultr.Instance
	ListInstancesLive func(keyID string) ([]vultr.Instance, error)
	RebuildInstance   func(keyID, instanceID, reason string) string
	CreateOnAccount   func(keyID string, payload map[string]any, label string) string
	WaitTask          func(taskID string) (*task.Task, error)
	// SelfHealProbe 是全局探测接口（PANEL_SELF_HEAL_PROBE），空 = probe.DefaultBlockCheckAPI。
	SelfHealProbe string
}

// Monitor 被墙自愈 + 账号组替换的后台监测器。
type Monitor struct {
	deps       Deps
	groupLocks map[string]bool
	mu         sync.Mutex
	ticking    bool
}

func New(d Deps) *Monitor {
	return &Monitor{deps: d, groupLocks: map[string]bool{}}
}

// ---------- 被墙自愈 ----------

func (m *Monitor) probe(cfg *store.SelfHealConfig, ip string) (bool, error) {
	if m.deps.SelfHealProbe != "" {
		return probe.ProbeHttp(probe.ExpandURL(m.deps.SelfHealProbe, ip, cfg.Port), 8*time.Second)
	}
	return probe.ProbeTcp(ip, cfg.Port, 5*time.Second)
}

// CheckOne 检查单实例。force=true 跳过间隔与冷却（立即探测，可能触发重建）。
func (m *Monitor) CheckOne(cfg *store.SelfHealConfig, force bool) map[string]any {
	now := time.Now().UnixMilli()
	if !force {
		if cfg.IntervalSec > 0 && now-cfg.LastCheckAt < int64(cfg.IntervalSec)*1000 {
			return nil
		}
		if now-cfg.LastActionAt < rebuildCooldown.Milliseconds() {
			return nil
		}
	}
	keyID := cfg.KeyID
	if keyID == "" {
		return nil
	}

	inst := m.deps.GetInstance(keyID, cfg.InstanceID)
	if inst == nil {
		m.deps.Store.PatchSelfHeal(cfg.InstanceID, map[string]any{
			"lastCheckAt": float64(now), "lastStatus": "实例不存在",
			"lastError": "实例已被删除或不在该账号下",
		}, false)
		return map[string]any{"status": "missing"}
	}
	if inst.PowerStatus != "running" || inst.V4 == "" {
		m.deps.Store.PatchSelfHeal(cfg.InstanceID, map[string]any{
			"lastCheckAt": float64(now), "lastStatus": "跳过", "failCount": float64(0),
			"lastError": "实例未运行或无公网 IPv4，不判定被墙",
		}, false)
		return map[string]any{"status": "skipped"}
	}

	ok, probeErr := m.probe(cfg, inst.V4)
	if probeErr != nil {
		// 探测接口自身不可达（网络层失败）：不计入失败次数，避免误判导致误删机
		m.deps.Store.PatchSelfHeal(cfg.InstanceID, map[string]any{
			"lastCheckAt": float64(now), "lastStatus": "检测出错", "lastError": probeErr.Error(),
		}, false)
		return map[string]any{"status": "error", "error": probeErr.Error()}
	}

	if ok {
		m.deps.Store.PatchSelfHeal(cfg.InstanceID, map[string]any{
			"lastCheckAt": float64(now), "lastStatus": "连通",
			"failCount": float64(0), "lastError": "",
		}, false)
		return map[string]any{"status": "ok"}
	}

	failCount := cfg.FailCount + 1
	if failCount < cfg.FailThreshold {
		m.deps.Store.PatchSelfHeal(cfg.InstanceID, map[string]any{
			"lastCheckAt": float64(now), "lastStatus": "疑似被墙",
			"failCount": float64(failCount),
			"lastError": fmt.Sprintf("连续 %d/%d 次探测失败", failCount, cfg.FailThreshold),
		}, false)
		return map[string]any{"status": "failing", "failCount": failCount}
	}

	// 达到阈值：检查每日重建上限
	day := today()
	used := 0
	if cfg.RebuildDay == day {
		used = cfg.RebuildsToday
	}
	if used >= cfg.MaxRebuildPerDay {
		m.deps.Store.PatchSelfHeal(cfg.InstanceID, map[string]any{
			"lastCheckAt": float64(now), "failCount": float64(failCount),
			"lastStatus": "已达每日重建上限",
			"lastError":  fmt.Sprintf("今日已重建 %d 次，上限 %d，停止自动换 IP 以免费用失控", used, cfg.MaxRebuildPerDay),
		}, false)
		m.deps.Store.AddEvent("self-heal", "warn",
			fmt.Sprintf("%s 疑似被墙，但已达每日重建上限（%d/%d），未执行重建", labelOf(cfg.InstanceID), used, cfg.MaxRebuildPerDay))
		return map[string]any{"status": "capped"}
	}

	m.deps.Store.PatchSelfHeal(cfg.InstanceID, map[string]any{
		"lastCheckAt": float64(now), "failCount": float64(0),
		"lastStatus": "重建换 IP 中", "lastActionAt": float64(now),
		"rebuildDay": day, "rebuildsToday": float64(used + 1),
		"lastError": fmt.Sprintf("连续 %d 次失败，触发删机重建", failCount),
	}, true)
	m.deps.Store.AddEvent("self-heal", "info",
		fmt.Sprintf("%s（%s）连续 %d 次探测失败，开始删机重建换 IP（今日第 %d 次）", labelOf(cfg.InstanceID), inst.V4, failCount, used+1))
	m.deps.RebuildInstance(keyID, cfg.InstanceID, "被墙自愈换 IP")
	return map[string]any{"status": "rebuilding"}
}

func labelOf(instanceID string) string { return instanceID }

// selfHealTick 遍历所有启用的自愈配置，运行时状态批量落盘。
// 各实例的探测相互独立（CheckOne 只碰自己的 SelfHealConfig），用有界并发
// 并行探测：串行时一轮 tick = N × (API 调用 + 探测)，实例多时一轮要几十秒。
func (m *Monitor) selfHealTick() {
	cfgs := make([]*store.SelfHealConfig, 0)
	for _, cfg := range m.deps.Store.ListSelfHeal() {
		if cfg.Enabled {
			cfgs = append(cfgs, cfg)
		}
	}
	// 探测并发上限：探测接口是第三方 API，过高会触发限流；8 足够
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for _, cfg := range cfgs {
		wg.Add(1)
		go func(cfg *store.SelfHealConfig) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			m.CheckOne(cfg, false)
		}(cfg)
	}
	wg.Wait()
	m.deps.Store.Save()
}

// ---------- 账号状态 ----------

// AccountStatus 检测单账号：凭证有效性 / 可用额度 / 开机权限。
func (m *Monitor) AccountStatus(keyID string) map[string]any {
	out := map[string]any{"keyId": keyID}
	acc, err := m.deps.NewClient(keyID).GetAccount()
	if err == nil {
		available := AvailableCredit(acc)
		acls := strSliceField(acc, "acls")
		// root 或 provisioning 才能创建实例；acls 字段缺失（旧版 API）时视为有权限
		canProvision := true
		if len(acls) > 0 {
			canProvision = false
			for _, a := range acls {
				if a == "root" || a == "provisioning" {
					canProvision = true
					break
				}
			}
		}
		out["ok"] = true
		out["balance"] = numField(acc, "balance")
		out["pendingCharges"] = numField(acc, "pending_charges")
		out["available"] = available
		out["email"] = strField(acc, "email")
		out["name"] = strField(acc, "name")
		out["acls"] = acls
		out["canProvision"] = canProvision
	} else {
		out["ok"] = false
		out["available"] = 0
		out["credentialInvalid"] = isVultrStatus(err, 401) || isVultrStatus(err, 403)
		out["error"] = err.Error()
	}
	return mergeVerdict(out)
}

func isVultrStatus(err error, status int) bool {
	ve, ok := err.(*vultr.VultrError)
	return ok && ve.Status == status
}

func mergeVerdict(s map[string]any) map[string]any {
	ok, _ := s["ok"].(bool)
	if !ok {
		if invalid, _ := s["credentialInvalid"].(bool); invalid {
			s["verdict"] = "不可用"
			s["reason"] = "凭证失效（401/403）：API Key 错误/被吊销，或面板出口 IP 不在 Vultr Access Control 白名单"
		} else {
			s["verdict"] = "检测失败"
			s["reason"] = "无法连接 Vultr API"
		}
		return s
	}
	available, _ := s["available"].(float64)
	if available < 0 {
		s["verdict"] = "欠费"
		s["reason"] = fmt.Sprintf("可用额度 $%.2f，无法新开实例，需先充值", available)
		return s
	}
	if canProvision, _ := s["canProvision"].(bool); !canProvision {
		s["verdict"] = "受限"
		s["reason"] = "账号缺少 provisioning（创建实例）权限"
		return s
	}
	s["verdict"] = "可用"
	s["reason"] = fmt.Sprintf("可用额度 $%.2f，具备开机权限", available)
	return s
}

// unusable 返回账号不可用原因（空串 = 可用）。
func unusable(s map[string]any, threshold float64) string {
	ok, _ := s["ok"].(bool)
	if !ok {
		if invalid, _ := s["credentialInvalid"].(bool); invalid {
			return "凭证失效（401/403）"
		}
		return ""
	}
	available, _ := s["available"].(float64)
	if available < threshold {
		return fmt.Sprintf("可用额度 $%.2f 低于阈值 $%.2f", available, threshold)
	}
	if canProvision, _ := s["canProvision"].(bool); !canProvision {
		return "缺少 provisioning（创建实例）权限"
	}
	return ""
}

// ---------- 账号组替换 ----------

func (m *Monitor) replaceAccount(group *store.AccountGroup, badKeyID, goodKeyID, reason string) {
	badLabel := m.keyLabelOf(badKeyID)
	goodLabel := m.keyLabelOf(goodKeyID)
	m.deps.Store.AddEvent("account-group", "warn",
		fmt.Sprintf("账号「%s」%s，开始把其实例替换到「%s」", badLabel, reason, goodLabel))

	// 账号可能已 401，拉不到实例时回退到缓存快照
	var list []vultr.Instance
	if live, err := m.deps.ListInstancesLive(badKeyID); err == nil {
		list = live
	} else {
		if c := m.deps.Store.GetCache(badKeyID); c != nil {
			list = cacheToInstances(c)
		}
		m.deps.Store.AddEvent("account-group", "info",
			fmt.Sprintf("账号「%s」实时拉取失败（%s），改用缓存快照（%d 台）", badLabel, err.Error(), len(list)))
	}

	if len(list) == 0 {
		m.deps.Store.AddEvent("account-group", "info",
			fmt.Sprintf("账号「%s」下没有实例，仅标记隔离，不执行替换", badLabel))
		return
	}

	for i := range list {
		inst := list[i]
		target := group.Target
		if target == nil {
			target = map[string]any{}
		}
		payload := map[string]any{
			"region":           fieldOr(target, "region", inst.Region),
			"plan":             fieldOr(target, "plan", inst.Plan),
			"os_id":            fieldOrNum(target, "os_id", inst.OsID),
			"label":            fieldOr(target, "label", inst.Label),
			"activation_email": false,
		}
		if ud, ok := target["user_data"].(string); ok && ud != "" {
			payload["user_data"] = base64.StdEncoding.EncodeToString([]byte(ud))
		} else if script := m.deps.Store.GetScript(inst.ID); script != "" {
			payload["user_data"] = base64.StdEncoding.EncodeToString([]byte(script))
		}
		if inst.Hostname != "" {
			payload["hostname"] = inst.Hostname
		}
		// 账号替换保留 IPv6：原实例 features 含 "ipv6" 时回传 enable_ipv6
		if slices.Contains(inst.Features, "ipv6") {
			payload["enable_ipv6"] = true
		}
		m.tryReplace(group, badKeyID, goodKeyID, goodLabel, &inst, payload)
	}
}

func (m *Monitor) tryReplace(group *store.AccountGroup, badKeyID, goodKeyID, goodLabel string, inst *vultr.Instance, payload map[string]any) {
	label := payloadLabel(payload)
	taskID := m.deps.CreateOnAccount(goodKeyID, payload, fmt.Sprintf("账号替换 %s", label))
	t, err := m.deps.WaitTask(taskID)
	if err != nil {
		m.deps.Store.AddEvent("account-group", "error",
			fmt.Sprintf("实例「%s」替换失败：%s", label, err.Error()))
		return
	}
	if t.State != "done" {
		m.deps.Store.AddEvent("account-group", "error",
			fmt.Sprintf("实例「%s」替换失败：%s", label, t.Error))
		return
	}
	newID := t.InstanceID
	m.deps.Store.AddEvent("account-group", "info",
		fmt.Sprintf("实例「%s」已在「%s」重建：%s（%s）", label, goodLabel, newID, t.IP))

	// 配置跟随到新实例
	m.deps.Store.MoveScript(inst.ID, newID)
	m.deps.Store.MoveSelfHeal(inst.ID, newID)
	m.deps.Store.SetPassword(inst.ID, "")

	// 旧账号可能已失效，删除失败只记录不阻塞
	if err := m.deps.NewClient(badKeyID).DeleteInstance(inst.ID); err != nil {
		m.deps.Store.AddEvent("account-group", "warn",
			fmt.Sprintf("旧实例 %s 删除失败（%s）。若该账号仍在计费，请手动到 Vultr 控制台删除", inst.ID, err.Error()))
	} else {
		m.deps.Store.AddEvent("account-group", "info",
			fmt.Sprintf("旧实例 %s 已删除，停止计费", inst.ID))
	}
	if c := m.deps.Store.GetCache(badKeyID); c != nil {
		var list []store.Instance
		for _, x := range c.Instances {
			if x.ID != inst.ID {
				list = append(list, x)
			}
		}
		m.deps.Store.SetCache(badKeyID, list)
	}
}

func payloadLabel(payload map[string]any) string {
	if l, ok := payload["label"].(string); ok && l != "" {
		return l
	}
	return "vultr-panel"
}

func (m *Monitor) keyLabelOf(keyID string) string {
	for _, k := range m.deps.Store.ListKeys("") {
		if k.ID == keyID {
			return k.Label
		}
	}
	return keyID
}

// CheckGroup 检查账号组。force=true 立即检测（可能触发替换）。
func (m *Monitor) CheckGroup(group *store.AccountGroup, force bool) map[string]any {
	now := time.Now().UnixMilli()
	if !force && now-group.LastCheckAt < groupInterval.Milliseconds() {
		return nil
	}
	// 原子占位：Tick 与 CheckGroupNow（force）并发时同一组只跑一遍替换，
	// 避免重复开真机
	m.mu.Lock()
	if m.groupLocks[group.ID] {
		m.mu.Unlock()
		return nil
	}
	m.groupLocks[group.ID] = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.groupLocks, group.ID)
		m.mu.Unlock()
	}()

	members := []string{}
	for _, kid := range group.KeyIDs {
		for _, k := range m.deps.Store.ListKeys("") {
			if k.ID == kid {
				members = append(members, kid)
				break
			}
		}
	}
	if len(members) < 2 {
		m.deps.Store.PatchAccountGroup(group.ID, map[string]any{
			"lastCheckAt": float64(now), "lastStatus": "组内账号不足 2 个，无法替换",
		})
		return map[string]any{"status": "insufficient"}
	}

	statuses := make([]map[string]any, len(members))
	// 各账号的 /account 检测相互独立，并行执行（串行时 N 个账号 = N 次
	// 串行 HTTP，账号多时一轮检测要几十秒）；保持结果顺序与 members 一致
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, kid := range members {
		wg.Add(1)
		go func(i int, kid string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			statuses[i] = m.AccountStatus(kid)
		}(i, kid)
	}
	wg.Wait()

	var healthy, broken []map[string]any
	for _, s := range statuses {
		keyID, _ := s["keyId"].(string)
		if group.Quarantined != nil {
			if _, quarantined := group.Quarantined[keyID]; quarantined {
				continue // 已隔离的账号不再参与
			}
		}
		if reason := unusable(s, group.BalanceThreshold); reason != "" {
			s["reason"] = reason
			broken = append(broken, s)
		} else if ok, _ := s["ok"].(bool); ok {
			healthy = append(healthy, s)
		}
	}

	if len(broken) == 0 {
		m.deps.Store.PatchAccountGroup(group.ID, map[string]any{
			"lastCheckAt": float64(now),
			"lastStatus":  fmt.Sprintf("正常（%d 个可用账号）", len(healthy)),
		})
		return map[string]any{"status": "ok", "healthy": len(healthy)}
	}
	if len(healthy) == 0 {
		m.deps.Store.PatchAccountGroup(group.ID, map[string]any{
			"lastCheckAt": float64(now),
			"lastStatus":  fmt.Sprintf("%d 个账号不可用，但组内没有可用账号，等待人工补充", len(broken)),
		})
		m.deps.Store.AddEvent("account-group", "warn",
			fmt.Sprintf("账号组「%s」：%s，但无可用账号，未替换", group.Name, joinReasons(broken)))
		return map[string]any{"status": "no-healthy"}
	}

	m.deps.Store.PatchAccountGroup(group.ID, map[string]any{
		"lastCheckAt": float64(now),
		"lastStatus":  fmt.Sprintf("替换中：%d 个账号不可用", len(broken)),
	})
	for _, b := range broken {
		badKeyID, _ := b["keyId"].(string)
		m.replaceAccount(group, badKeyID, healthy[0]["keyId"].(string), reasonOf(b))
		m.deps.Store.PatchAccountGroup(group.ID, map[string]any{
			"lastCheckAt":   float64(now),
			"quarantineAdd": map[string]int64{badKeyID: now},
		})
	}
	m.deps.Store.PatchAccountGroup(group.ID, map[string]any{
		"lastCheckAt": float64(now),
		"lastStatus":  fmt.Sprintf("已完成替换，%d 个账号被隔离", len(broken)),
	})
	m.deps.Store.AddEvent("account-group", "info",
		fmt.Sprintf("账号组「%s」替换完成，已隔离 %d 个账号。确认无误后可在页面重置隔离", group.Name, len(broken)))
	return map[string]any{"status": "replaced", "count": len(broken)}
}

func reasonOf(s map[string]any) string {
	if r, ok := s["reason"].(string); ok {
		return r
	}
	return ""
}

func joinReasons(broken []map[string]any) string {
	out := ""
	for i, b := range broken {
		if i > 0 {
			out += "；"
		}
		out += reasonOf(b)
	}
	return out
}

// groupTick 遍历所有启用的账号组。
func (m *Monitor) groupTick() {
	for _, g := range m.deps.Store.ListAccountGroups() {
		if !g.Enabled {
			continue
		}
		m.CheckGroup(&g, false)
	}
}

// Tick 跑一轮监测（自愈 + 账号组）。并发安全：同一时刻只跑一轮。
func (m *Monitor) Tick() {
	m.mu.Lock()
	if m.ticking {
		m.mu.Unlock()
		return
	}
	m.ticking = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.ticking = false
		m.mu.Unlock()
	}()
	m.safe(m.selfHealTick)
	m.safe(m.groupTick)
}

// safe 执行监测步骤并吞掉 panic（Node 版 try/catch 的等价物：
// 单实例配置异常不应让整个监测循环和进程挂掉）。
func (m *Monitor) safe(fn func()) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("监测步骤异常（已跳过本轮）: %v", r)
		}
	}()
	fn()
}

// Start 启动监测循环，intervalMs 为扫描周期。
func (m *Monitor) Start(intervalMs int) {
	go func() {
		m.Tick() // 启动后先跑一轮，不用等第一个周期
		ticker := time.NewTicker(time.Duration(intervalMs) * time.Millisecond)
		for range ticker.C {
			m.Tick()
		}
	}()
}

// CheckInstanceNow 立即探测（可能触发重建）。
func (m *Monitor) CheckInstanceNow(instanceID string) (map[string]any, error) {
	cfg := m.deps.Store.GetSelfHeal(instanceID)
	if cfg == nil {
		return nil, fmt.Errorf("该实例未配置自愈")
	}
	return m.CheckOne(cfg, true), nil
}

// CheckGroupNow 立即检测（可能触发替换）。
func (m *Monitor) CheckGroupNow(groupID string) (map[string]any, error) {
	g := m.deps.Store.GetAccountGroup(groupID)
	if g == nil {
		return nil, fmt.Errorf("账号组不存在")
	}
	return m.CheckGroup(g, true), nil
}

// cacheToInstances 把缓存实例转成 vultr 实例（账号组替换回退路径）。
func cacheToInstances(c *store.InstanceCache) []vultr.Instance {
	out := make([]vultr.Instance, 0, len(c.Instances))
	for _, x := range c.Instances {
		out = append(out, vultr.Instance{
			ID: x.ID, Label: x.Label, Hostname: x.Hostname, Status: x.Status,
			PowerStatus: x.PowerStatus, Region: x.Region, Plan: x.Plan,
			OsID: x.OsID, MainIP: x.MainIP, V4: x.V4, V6: x.V6, Tags: x.Tags,
		})
	}
	return out
}

func fieldOr(target map[string]any, key, fallback string) string {
	if v, ok := target[key].(string); ok && v != "" {
		return v
	}
	return fallback
}

func fieldOrNum(target map[string]any, key string, fallback int) int {
	switch n := target[key].(type) {
	case float64:
		return int(n)
	case string:
		var f float64
		fmt.Sscanf(n, "%f", &f)
		return int(f)
	}
	return fallback
}
