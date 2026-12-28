// Package monitor 后台监测：被墙自愈（换 IP）+ 账号替换（替代 Token，赠金耗尽/过期触发）。
//
// 关键判定（改代码前必须知道）：
//   - 只有 DELETE 才停计费，所以「换 IP」= 删机重建，必须有每日上限防止费用失控
//   - 账号可用额度由厂商模块归一化成 Available（负数 = 额度不足）
//   - 探测接口自身不可达（网络层失败）返回 error，不计入失败次数，避免误判导致误删机
//   - 触发重建后 15 分钟冷却期，期间不再探测该机
//
// 本包不出现任何厂商专有 API：所有云操作都通过 provider.Module。
package monitor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"sync"
	"time"

	"vultr-panel/internal/cf"
	"vultr-panel/internal/convert"
	"vultr-panel/internal/probe"
	"vultr-panel/internal/provider"
	"vultr-panel/internal/store"
)

const (
	// rebuildCooldown 实例启动成功后的探测冷却：等服务完全起来再判定被墙
	rebuildCooldown = 2 * time.Minute
)

func today() string { return time.Now().UTC().Format("2006-01-02") }

// Deps 是监测所需的依赖注入。
type Deps struct {
	Store *store.Store
	// Module 返回账号对应的厂商模块与明文 token。
	Module            func(keyID string) (provider.Module, string, error)
	GetInstance       func(keyID, instanceID string) *provider.Instance
	ListInstancesLive func(keyID string) ([]provider.Instance, error)
	RebuildInstance   func(keyID, instanceID, reason string) string
	// RecreateInstance 用保存的配置重建被外部删除的实例（返回新实例 ID）。
	RecreateInstance func(keyID, instanceID, reason string) string
	// SelfHealProbe 是全局探测接口（PANEL_SELF_HEAL_PROBE），空 = TCP 直连。
	SelfHealProbe string
	// MonthlyBurn 返回账号当前实例的预估月费（赠金消耗自估用）；nil = 不折算。
	MonthlyBurn func(keyID string) float64
	// IsBusy 报告实例是否正被面板的重建/恢复任务处理；nil = 不检查。
	IsBusy func(instanceID string) bool
}

// recreatingInProgressTTL 重建中标记的存活期：创建 + 就绪等待最长约 12 分钟，
// 15 分钟未清除则允许重试（首次尝试失败时不要永久放弃）。
const recreatingInProgressTTL = 15 * time.Minute

// Monitor 被墙自愈 + 账号替换（替代 Token）的后台监测器。
type Monitor struct {
	deps      Deps
	mu        sync.Mutex
	ticking   bool
	replaceMu sync.Mutex
	replacing map[string]bool
	// replaceRetryAt 记录迁移失败后的自动重试时间（key=账号 ID，ms）：
	// 失败后节流 10 分钟，避免每个监测周期重复删除/创建刷事件；手动「立即迁移」不受限。
	replaceRetryAt map[string]int64
	// recreating 记录正在自动重建的实例（key=实例 ID，value=开始时间），
	// 防止同一实例并发重复重建；TTL 后允许重试。
	recreating map[string]int64
	// lastClaimTotal 记录各账号上次已记事件的赠金总额（key=账号 ID），
	// 仅总额首次出现或增加时记事件，避免每 tick 重复刷屏（重启后至多重记一条）。
	lastClaimTotal map[string]float64
}

func New(d Deps) *Monitor {
	return &Monitor{
		deps: d, replacing: map[string]bool{}, replaceRetryAt: map[string]int64{},
		recreating: map[string]int64{}, lastClaimTotal: map[string]float64{},
	}
}

// replaceRetryBlocked 报告该账号是否处于迁移失败后的自动重试冷却期。
func (m *Monitor) replaceRetryBlocked(keyID string, now int64) bool {
	m.replaceMu.Lock()
	defer m.replaceMu.Unlock()
	return m.replaceRetryAt[keyID] > now
}

// setReplaceRetry 设置/清除迁移失败后的自动重试时间（ms，0 = 清除）。
func (m *Monitor) setReplaceRetry(keyID string, at int64) {
	m.replaceMu.Lock()
	defer m.replaceMu.Unlock()
	if at <= 0 {
		delete(m.replaceRetryAt, keyID)
		return
	}
	m.replaceRetryAt[keyID] = at
}

// keyLabelOf 账号显示名。
func (m *Monitor) keyLabelOf(keyID string) string {
	for _, k := range m.deps.Store.ListKeys("") {
		if k.ID == keyID {
			if k.Label != "" {
				return k.Label
			}
			return "****" + k.Tail
		}
	}
	return keyID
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
		// 重建任务进行中（IsBusy 覆盖删机+创建+就绪等待全程）：跳过，
		// 避免对同一旧实例二次触发重建造成双份计费。
		if m.deps.IsBusy != nil && m.deps.IsBusy(cfg.InstanceID) {
			return nil
		}
		// 实例启动成功后冷却 2 分钟：等服务完全起来再探测，避免开机未完成误判被墙
		if now-cfg.LastActionAt < rebuildCooldown.Milliseconds() {
			return nil
		}
	}
	keyID := cfg.KeyID
	if keyID == "" {
		return nil
	}
	ik := store.InstanceKey(cfg.Provider, cfg.InstanceID)

	inst := m.deps.GetInstance(keyID, cfg.InstanceID)
	if inst == nil {
		m.deps.Store.PatchSelfHeal(ik, map[string]any{
			"lastCheckAt": float64(now), "lastStatus": "实例不存在",
			"lastError": "实例已被删除或不在该账号下",
		}, false)
		return map[string]any{"status": "missing"}
	}
	if inst.PowerStatus != "running" || inst.V4 == "" {
		m.deps.Store.PatchSelfHeal(ik, map[string]any{
			"lastCheckAt": float64(now), "lastStatus": "跳过", "failCount": float64(0),
			"lastError": "实例未运行或无公网 IPv4，不判定被墙",
		}, false)
		return map[string]any{"status": "skipped"}
	}

	ok, probeErr := m.probe(cfg, inst.V4)
	if probeErr != nil {
		// 探测接口自身不可达（网络层失败）：不计入失败次数，避免误判导致误删机
		m.deps.Store.PatchSelfHeal(ik, map[string]any{
			"lastCheckAt": float64(now), "lastStatus": "检测出错", "lastError": probeErr.Error(),
		}, false)
		return map[string]any{"status": "error", "error": probeErr.Error()}
	}

	if ok {
		m.deps.Store.PatchSelfHeal(ik, map[string]any{
			"lastCheckAt": float64(now), "lastStatus": "连通",
			"failCount": float64(0), "lastError": "",
		}, false)
		return map[string]any{"status": "ok"}
	}

	failCount := cfg.FailCount + 1
	if failCount < cfg.FailThreshold {
		m.deps.Store.PatchSelfHeal(ik, map[string]any{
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
		m.deps.Store.PatchSelfHeal(ik, map[string]any{
			"lastCheckAt": float64(now), "failCount": float64(failCount),
			"lastStatus": "已达每日重建上限",
			"lastError":  fmt.Sprintf("今日已重建 %d 次，上限 %d，停止自动换 IP 以免费用失控", used, cfg.MaxRebuildPerDay),
		}, false)
		m.deps.Store.AddEvent("self-heal", "warn",
			fmt.Sprintf("%s 疑似被墙，但已达每日重建上限（%d/%d），未执行重建", labelOf(cfg.InstanceID), used, cfg.MaxRebuildPerDay))
		return map[string]any{"status": "capped"}
	}

	m.deps.Store.PatchSelfHeal(ik, map[string]any{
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

// promoValidDays 赠金典型有效期（发放 + 30 天），仅作 expire_date 缺失时的回退。
const promoValidDays = 30

// derivePromo 从账单历史推算赠金到期与总额（返回 0 = 推不出）。
func (m *Monitor) derivePromo(keyID string) (int64, float64, string) {
	module, token, err := m.deps.Module(keyID)
	if err == nil {
		if hist, herr := module.BillingHistory(context.Background(), token); herr == nil {
			var grantEarliest, expireEarliest time.Time
			grantFound, expireFound := false, false
			var grantAmount float64
			for _, e := range hist {
				// credit / payment 都是充值/赠金发放；invoice 是账单，无到期概念
				if e.Type != "credit" && e.Type != "payment" {
					continue
				}
				if exp := e.ExpireDate; exp != "" {
					var ts time.Time
					if t1, err := time.Parse("2006-01-02", exp); err == nil {
						ts = t1
					} else if t2, err := time.Parse(time.RFC3339, exp); err == nil {
						ts = t2
					} else {
						continue
					}
					if !expireFound || ts.Before(expireEarliest) {
						expireEarliest, expireFound = ts, true
						grantAmount = math.Abs(e.Amount)
					}
					continue
				}
				if ts, err := time.Parse(time.RFC3339, e.Date); err == nil {
					if !grantFound || ts.Before(grantEarliest) {
						grantEarliest, grantFound = ts, true
						grantAmount = math.Abs(e.Amount)
					}
				}
			}
			if expireFound {
				return expireEarliest.UnixMilli(), grantAmount, "expire_date"
			}
			if grantFound {
				return grantEarliest.AddDate(0, 0, promoValidDays).UnixMilli(), grantAmount, "billing"
			}
		}
	}
	if insts, err := m.deps.ListInstancesLive(keyID); err == nil && len(insts) > 0 {
		var earliest time.Time
		found := false
		for _, inst := range insts {
			if ts, err := time.Parse(time.RFC3339, inst.DateCreated); err == nil {
				if !found || ts.Before(earliest) {
					earliest, found = ts, true
				}
			}
		}
		if found {
			return earliest.AddDate(0, 0, promoValidDays).UnixMilli(), 0, "instance"
		}
	}
	return 0, 0, ""
}

// promoExpiryFromAccount 从账户促销里取最早的赠金到期时间。
func promoExpiryFromAccount(acc provider.Account) (int64, float64) {
	var earliest time.Time
	found := false
	total := 0.0
	for _, p := range acc.Promotions {
		total += p.CreditRemaining
		if p.ExpireDate == "" {
			continue
		}
		var ts time.Time
		if t1, err := time.Parse("2006-01-02", p.ExpireDate); err == nil {
			ts = t1
		} else if t2, err := time.Parse(time.RFC3339, p.ExpireDate); err == nil {
			ts = t2
		} else {
			continue
		}
		if !found || ts.Before(earliest) {
			earliest, found = ts, true
		}
	}
	if !found {
		return 0, total
	}
	return earliest.UnixMilli(), total
}

func (m *Monitor) AccountStatus(keyID string) map[string]any {
	out := map[string]any{"keyId": keyID}
	module, token, merr := m.deps.Module(keyID)
	var (
		acc    provider.Account
		accErr error
	)
	if merr != nil {
		accErr = merr
	} else {
		acc, accErr = module.Account(context.Background(), token)
	}
	if accErr == nil {
		out["ok"] = true
		out["balance"] = acc.Balance
		out["pendingCharges"] = acc.PendingCharges
		out["available"] = acc.Available
		out["availableKnown"] = acc.AvailableKnown
		out["credit"] = acc.Credit
		out["email"] = acc.Email
		out["name"] = acc.Name
		out["acls"] = acc.ACLs
		out["canProvision"] = acc.CanProvision
		// 赠金到期/总额自动推算：未手登记时用促销/账单历史（手登记值优先）
		if k, kerr := m.deps.Store.GetKey(keyID); kerr == nil {
			if k.PromoExpireAt == 0 {
				ts, total := promoExpiryFromAccount(acc)
				src := "promotion"
				if ts == 0 {
					ts, total, src = m.derivePromo(keyID)
				}
				if ts > 0 {
					m.deps.Store.SetKeyPromoExpire(keyID, ts)
					out["promoExpireAt"] = ts
					out["promoExpireAtSource"] = src
					if k.PromoTotal <= 0 && total > 0 {
						m.deps.Store.SetKeyPromoTotal(keyID, total)
						out["promoTotal"] = total
						out["promoTotalSource"] = src
					}
				}
			} else {
				out["promoExpireAt"] = k.PromoExpireAt
				out["promoExpireAtSource"] = "manual"
			}
		}
	} else {
		out["ok"] = false
		out["available"] = 0
		invalid := false
		if module != nil {
			invalid = module.IsAuthError(accErr)
		}
		out["credentialInvalid"] = invalid
		out["error"] = accErr.Error()
	}
	return mergeVerdict(out)
}

func mergeVerdict(s map[string]any) map[string]any {
	ok, _ := s["ok"].(bool)
	if !ok {
		if invalid, _ := s["credentialInvalid"].(bool); invalid {
			s["verdict"] = "不可用"
			s["reason"] = "凭证失效（401/403）：API Key 错误/被吊销，或面板出口 IP 不在厂商 Access Control 白名单"
		} else {
			s["verdict"] = "检测失败"
			s["reason"] = "无法连接云厂商 API"
		}
		return s
	}
	available, _ := s["available"].(float64)
	availableKnown := true
	if v, ok := s["availableKnown"].(bool); ok {
		availableKnown = v
	}
	if availableKnown && available < 0 {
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
	if !availableKnown {
		s["reason"] = "该云厂商不提供余额查询，无法显示可用额度"
	} else {
		s["reason"] = fmt.Sprintf("可用额度 $%.2f，具备开机权限", available)
	}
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

// ---------- 账号替换（替代 Token）----------

// replaceTick 遍历所有配了替代 Token 且未作废的账号，
// 不可用 = 赠金消耗完 / 赠金过期 / 可用额度为负（欠费）/ API 探测失败（401/网络），
// 立即异步把其实例全部迁到替代 Token。
func (m *Monitor) replaceTick() {
	now := time.Now().UnixMilli()
	for _, k := range m.deps.Store.ListKeys("") {
		if k.Invalidated {
			continue
		}
		if m.replaceRetryBlocked(k.ID, now) {
			continue
		}
		reason := m.unavailableReason(k, now)
		if reason == "" {
			// 账号已恢复：清掉挂起标记（配置替代 Token 时会再次置位）
			if k.PendingReplace {
				m.deps.Store.SetKeyPendingReplace(k.ID, false)
			}
			continue // 账号健康
		}
		if !m.hasReplacement(k.ID) {
			// 暂无替代 Token：实例配置已在本地缓存，标记挂起，等配置替代 Token 后自动迁移
			if !k.PendingReplace {
				m.deps.Store.SetKeyPendingReplace(k.ID, true)
				m.deps.Store.AddEvent("replace", "warn",
					fmt.Sprintf("账号「%s」%s，但未配置替代 Token——实例配置已保存在本地，配置替代 Token 后自动迁移",
						m.keyLabelOf(k.ID), reason))
			}
			continue
		}
		// 账号不可用且有替代 Token：异步替换（分钟级），不阻塞监测循环
		m.startReplace(k.ID, reason)
	}
}

// unavailableReason 返回账号不可用原因（空串 = 健康）：
// 赠金消耗完 / 赠金过期 / 可用额度为负（欠费）/ API 探测失败（401/网络）。
func (m *Monitor) unavailableReason(k store.Key, now int64) string {
	if k.PromoTotal > 0 && k.PromoSpent >= k.PromoTotal {
		return "赠金已耗尽"
	}
	if k.PromoExpireAt > 0 && now > k.PromoExpireAt {
		return "赠金已过期"
	}
	module, token, err := m.deps.Module(k.ID)
	if err != nil {
		return "API 探测失败"
	}
	acc, err := module.Account(context.Background(), token)
	if err != nil {
		return "API 探测失败"
	}
	// 可用额度为负 = 欠费，和账号页「欠费：无法新开实例」判定保持一致
	if acc.AvailableKnown && acc.Available < 0 {
		return fmt.Sprintf("欠费：可用额度 $%.2f，无法新开实例", acc.Available)
	}
	return ""
}

// UnavailableReason 账号不可用原因（空串 = 健康），供配置替代 Token 时判断是否立即迁移。
func (m *Monitor) UnavailableReason(keyID string) string {
	for _, k := range m.deps.Store.ListKeys("") {
		if k.ID == keyID {
			return m.unavailableReason(k, time.Now().UnixMilli())
		}
	}
	return ""
}

// hasReplacement 账号是否配置了替代 Token。
func (m *Monitor) hasReplacement(keyID string) bool {
	_, err := m.deps.Store.GetKeyReplacement(keyID)
	return err == nil
}

// startReplace 触发替换（同一账号防并发）。
func (m *Monitor) startReplace(keyID, reason string) {
	m.replaceMu.Lock()
	if m.replacing[keyID] {
		m.replaceMu.Unlock()
		return
	}
	m.replacing[keyID] = true
	m.replaceMu.Unlock()

	go func() {
		defer func() {
			m.replaceMu.Lock()
			delete(m.replacing, keyID)
			m.replaceMu.Unlock()
		}()
		m.replaceAccountFromKey(keyID, reason)
	}()
}

// ReplaceNow 手动触发替换（调试 / 确认故障时用）。
func (m *Monitor) ReplaceNow(keyID string) map[string]any {
	if !m.hasReplacement(keyID) {
		return map[string]any{"status": "no-replacement", "reason": "该账号未配置替代 Token"}
	}
	reason := m.UnavailableReason(keyID)
	if reason == "" {
		reason = "手动触发迁移"
	}
	m.startReplace(keyID, reason)
	return map[string]any{"status": "replacing", "reason": "已开始替换，实例迁到替代 Token 账号"}
}

// replaceAccountFromKey 把原账号所有实例迁到替代 Token 账号，然后作废原 Token。
// 流程：清空替代 Token 账号已有实例 → 逐个创建（沿用原配置 region/plan/os/label/脚本）→
// 删旧实例 → 等新实例运行 → 迁移脚本/自愈/DDNS → 原 Key 作废（加密清空，绝不再用）。
// 删旧实例放在等新实例运行之前，缩短新旧实例并存的双份计费窗口。
func (m *Monitor) replaceAccountFromKey(keyID, reason string) {
	label := m.keyLabelOf(keyID)
	m.deps.Store.AddEvent("replace", "warn",
		fmt.Sprintf("账号「%s」%s，实例开始迁移到替代 Token 账号", label, reason))

	replToken, err := m.deps.Store.GetKeyReplacement(keyID)
	if err != nil {
		m.deps.Store.AddEvent("replace", "error", fmt.Sprintf("替代 Token 读取失败：%s", err.Error()))
		return
	}
	module, token, merr := m.deps.Module(keyID)
	if merr != nil {
		m.deps.Store.AddEvent("replace", "error", fmt.Sprintf("厂商模块解析失败：%s", merr.Error()))
		return
	}

	// 实时拉取失败（账号已死）时回退缓存快照
	var list []provider.Instance
	if live, err := m.deps.ListInstancesLive(keyID); err == nil {
		list = live
	} else if c := m.deps.Store.GetCache(keyID); c != nil {
		list = cacheToInstances(c)
		m.deps.Store.AddEvent("replace", "info",
			fmt.Sprintf("账号「%s」实时拉取失败（%s），改用缓存快照（%d 台）", label, err.Error(), len(list)))
	}

	// 迁移前先清空替代 Token 账号上已有的全部实例，避免新旧实例混杂、重复计费。
	// 原实例列表已在上方取好：替代 Token 与原账号属于同一账号（同账号新 Key）时，
	// 清空的就是这些原实例，后续仍按已保存的配置重建迁移。
	oldIDs := make(map[string]bool, len(list))
	for _, inst := range list {
		oldIDs[inst.ID] = true
	}
	replInsts, err := module.ListInstances(context.Background(), replToken)
	if err != nil {
		m.deps.Store.AddEvent("replace", "error",
			fmt.Sprintf("替代 Token 账号实例列表读取失败，迁移中止：%s", err.Error()))
		return
	}
	preDeleted := make(map[string]bool, len(replInsts))
	if len(replInsts) > 0 {
		m.deps.Store.AddEvent("replace", "warn",
			fmt.Sprintf("替代 Token 账号上已有 %d 台实例，迁移前先全部删除", len(replInsts)))
		deleteFailed := 0
		for _, ri := range replInsts {
			if err := module.Delete(context.Background(), replToken, ri.ID); err != nil {
				deleteFailed++
				m.deps.Store.AddEvent("replace", "error",
					fmt.Sprintf("替代 Token 账号旧实例 %s 删除失败：%s", ri.ID, err.Error()))
				continue
			}
			preDeleted[ri.ID] = true
			m.deps.Store.AddEvent("replace", "info",
				fmt.Sprintf("替代 Token 账号旧实例 %s 已删除", ri.ID))
			// 非本次迁移源实例（不同账号）的本地配置一并清掉，避免孤儿配置
			if !oldIDs[ri.ID] {
				ik := store.InstanceKey(module.ID(), ri.ID)
				m.deps.Store.SetScript(ik, "")
				m.deps.Store.SetPassword(ik, "")
				m.deps.Store.DeleteDDNS(ik)
				m.deps.Store.DeleteSelfHeal(ik)
			}
		}
		if deleteFailed > 0 {
			m.deps.Store.AddEvent("replace", "error",
				fmt.Sprintf("替代 Token 账号有 %d 台旧实例删除失败，迁移中止", deleteFailed))
			return
		}
	}
	// 替代 Token 若是面板里已绑定的另一个账号，把它的实例缓存同步为空，
	// 避免实例守护把这些刚删掉的实例当成外部删除自动重建。
	for _, k := range m.deps.Store.ListKeys("") {
		if k.ID == keyID || k.Invalidated {
			continue
		}
		if t, terr := m.deps.Store.KeyToken(k.ID); terr == nil && t == replToken {
			m.deps.Store.SetCache(k.ID, []store.Instance{})
		}
	}

	migrated, failed := 0, 0
	var remainingOld []provider.Instance
	for _, inst := range list {
		ik := store.InstanceKey(module.ID(), inst.ID)
		// 创建请求的 OS 必须是厂商镜像 ID（Vultr 是数字 os_id、DO 是 image slug、Linode 是 image id）；
		// inst.OS 是可读镜像名，直接传会让 Vultr 收到非整数 os_id 报 422。
		// 优先 OSID → Image → OS（最后一项兼容旧缓存）。
		image := inst.OSID
		if image == "" {
			image = inst.Image
		}
		if image == "" {
			image = inst.OS
		}
		req := provider.CreateRequest{
			Region: inst.Region, Plan: inst.Plan, OS: image,
			Label: inst.Label, Hostname: inst.Hostname, Tags: inst.Tags,
		}
		if script := m.deps.Store.GetScript(ik); script != "" {
			req.Script = script
		}
		// 迁移沿用原实例的 SSH 密码（新实例 SSH 凭证不变）
		if pw := m.deps.Store.GetPassword(ik); pw != "" {
			req.Password = pw
		}
		res, err := module.Create(context.Background(), replToken, req, nil)
		if err != nil {
			failed++
			if !preDeleted[inst.ID] {
				remainingOld = append(remainingOld, inst)
			}
			m.deps.Store.AddEvent("replace", "error",
				fmt.Sprintf("实例 %s 迁移创建失败：%s", inst.ID, err.Error()))
			continue
		}
		newInst := res.Instance
		if newInst.ID == "" {
			failed++
			if !preDeleted[inst.ID] {
				remainingOld = append(remainingOld, inst)
			}
			m.deps.Store.AddEvent("replace", "error",
				fmt.Sprintf("实例 %s 迁移创建无实例 ID", inst.ID))
			continue
		}
		newIK := store.InstanceKey(module.ID(), newInst.ID)
		if res.Password != "" {
			m.deps.Store.SetPassword(newIK, res.Password)
		}
		// 新实例已创建，先删旧实例再等新实例运行，缩短双份计费窗口。
		// 删旧实例用原账号 Token（账号已死时可能失败，不阻断迁移结果）。
		// 同账号新 Key 场景下旧实例已在迁移前清空阶段删除，跳过避免重复删除报错。
		if !preDeleted[inst.ID] {
			if err := module.Delete(context.Background(), token, inst.ID); err != nil {
				m.deps.Store.AddEvent("replace", "warn",
					fmt.Sprintf("旧实例 %s 删除失败（%s），请在面板手动删除，避免双份计费", inst.ID, err.Error()))
			}
		}
		// 等新实例运行（自适应轮询，总时限 10 分钟）
		ready, err := m.waitRunning(module, replToken, newInst.ID)
		if err != nil {
			failed++
			m.deps.Store.AddEvent("replace", "error",
				fmt.Sprintf("实例 %s 迁移后等待运行失败：%v（旧实例已删除，新实例 %s 请到替代账号手动检查）", inst.ID, err, newInst.ID))
			continue
		}
		newID := ready.ID
		newIK = store.InstanceKey(module.ID(), newID)
		// 配置迁移：脚本 / 自愈 / DDNS / 密码跟随新实例
		m.deps.Store.MoveScript(ik, newIK)
		m.deps.Store.MoveSelfHeal(ik, newIK)
		m.deps.Store.MoveDDNS(ik, newIK)
		if pw := m.deps.Store.GetPassword(ik); pw != "" {
			m.deps.Store.SetPassword(newIK, pw) // 迁移沿用原密码
			m.deps.Store.SetPassword(ik, "")
		}
		migrated++
		m.deps.Store.AddEvent("replace", "info",
			fmt.Sprintf("实例 %s 已迁移到新实例 %s（替代账号）", inst.ID, newID))
	}

	if failed > 0 {
		if migrated > 0 {
			// 部分成功：替代 Token 提升为正式 Key 管理已迁新实例，原 Token 保留管理剩余旧实例。
			if newKey, err := m.deps.Store.AdoptReplacementAsKey(keyID); err == nil && newKey != nil {
				newID, _ := newKey["id"].(string)
				if insts, err := module.ListInstances(context.Background(), replToken); err == nil {
					m.deps.Store.SetCache(newID, toCacheInstances(module.ID(), newID, insts))
				}
			} else if err != nil {
				m.deps.Store.AddEvent("replace", "warn", fmt.Sprintf("替代 Token 提升为账号失败：%s", err.Error()))
			}
			// 清除原账号的替代配置，避免下轮自动重试时把新账号已迁好的实例先清空。
			_ = m.deps.Store.SetKeyReplacement(keyID, "")
			// 原账号缓存只保留仍未迁走的旧实例，避免实例守护把已删旧实例当外部删除重建。
			m.deps.Store.SetCache(keyID, toCacheInstances(module.ID(), keyID, remainingOld))
			m.setReplaceRetry(keyID, 0)
			m.deps.Store.AddEvent("replace", "error",
				fmt.Sprintf("账号「%s」迁移部分失败（成功 %d / 失败 %d）：已迁实例由替代 Token 管理，原 Token 保留管理剩余实例；请处理剩余实例后重新配置替代 Token 重试", label, migrated, failed))
		} else {
			// 全部失败：不提升替代账号、不作废旧 Token；保留替代配置，10 分钟后自动重试。
			if len(preDeleted) == 0 {
				// 旧实例都还在原账号上：缓存与剩余旧实例对齐，保证面板仍可管理/重试。
				m.deps.Store.SetCache(keyID, toCacheInstances(module.ID(), keyID, remainingOld))
			} else if live, lerr := m.deps.ListInstancesLive(keyID); lerr == nil {
				// 同账号新 Key 场景旧实例已在迁移前清空：缓存同步为空，避免守护误重建。
				m.deps.Store.SetCache(keyID, toCacheInstances(module.ID(), keyID, live))
			}
			m.setReplaceRetry(keyID, time.Now().Add(10*time.Minute).UnixMilli())
			m.deps.Store.AddEvent("replace", "error",
				fmt.Sprintf("账号「%s」迁移失败：0 台成功 / %d 台失败；原 Token 保留（未作废），10 分钟后自动重试，也可手动点「立即迁移」", label, failed))
		}
		return
	}
	m.setReplaceRetry(keyID, 0)

	// 替代 Token 提升为正式 Key（新实例由此账号管理，实例列表/健康检测覆盖到），并刷新其缓存
	if newKey, err := m.deps.Store.AdoptReplacementAsKey(keyID); err == nil && newKey != nil {
		newID, _ := newKey["id"].(string)
		if insts, err := module.ListInstances(context.Background(), replToken); err == nil {
			m.deps.Store.SetCache(newID, toCacheInstances(module.ID(), newID, insts))
		}
	} else if err != nil {
		m.deps.Store.AddEvent("replace", "warn", fmt.Sprintf("替代 Token 提升为账号失败：%s", err.Error()))
	}

	// 仅当全部实例迁移成功时作废原 Token（加密清空并标记，绝不再用）
	m.deps.Store.InvalidateKey(keyID)
	m.deps.Store.AddEvent("replace", "warn",
		fmt.Sprintf("账号「%s」Token 已作废：迁移 %d 台成功 / %d 台失败", label, migrated, failed))
}

// toCacheInstances 把统一实例转成 store 缓存实例（账号替换后填充新账号缓存）。
func toCacheInstances(providerID, keyID string, insts []provider.Instance) []store.Instance {
	out := make([]store.Instance, 0, len(insts))
	for _, x := range insts {
		out = append(out, convert.StoreInstance(x, providerID, keyID, "", 22, false))
	}
	return out
}

// waitRunning 轮询等实例运行（自适应间隔，总时限 10 分钟）。
func (m *Monitor) waitRunning(module provider.Module, token, instanceID string) (provider.Instance, error) {
	deadline := time.Now().Add(10 * time.Minute)
	for i := 0; ; i++ {
		inst, err := module.GetInstance(context.Background(), token, instanceID)
		if err != nil {
			return provider.Instance{}, err
		}
		if inst.Running() {
			return inst, nil
		}
		if time.Now().After(deadline) {
			return provider.Instance{}, fmt.Errorf("等待实例运行超时（10 分钟）")
		}
		time.Sleep(time.Duration(2+(i/15)*13) * time.Second)
	}
}

// ---------- DDNS 同步 ----------

const ddnsSyncInterval = 5 * time.Minute

// SyncDDNSFor 立即同步单个实例的 DDNS（重建完成后调用，不等周期）。
func (m *Monitor) SyncDDNSFor(providerID, instanceID string) {
	cfg := m.deps.Store.GetDDNS(store.InstanceKey(providerID, instanceID))
	if cfg == nil || !cfg.Enabled || cfg.Hostname == "" {
		return
	}
	m.syncDDNS(cfg, true)
}

// ddnsTick 周期性同步所有启用 DDNS 的实例：实例 IP 与 DNS 记录不一致时更新。
func (m *Monitor) ddnsTick() {
	for _, cfg := range m.deps.Store.ListDDNS() {
		if !cfg.Enabled || cfg.Hostname == "" {
			continue
		}
		now := time.Now().UnixMilli()
		if cfg.LastSyncAt > 0 && now-cfg.LastSyncAt < ddnsSyncInterval.Milliseconds() {
			continue // 同步间隔内不重复打 DNS API
		}
		m.syncDDNS(cfg, false)
	}
}

// cfClient 构造 Cloudflare 客户端；未配置凭证时返回 nil。
func (m *Monitor) cfClient() *cf.Client {
	pub := m.deps.Store.PublicCF()
	if !pub.Configured {
		return nil
	}
	key, err := m.deps.Store.CFKey()
	if err != nil {
		return nil
	}
	return cf.New(pub.Email, key)
}

// instanceOwner 反查实例当前所在账号（账号组替换后实例换了账号）。
func (m *Monitor) instanceOwner(instanceID string) (string, *provider.Instance) {
	for _, k := range m.deps.Store.ListKeys("") {
		if inst := m.deps.GetInstance(k.ID, instanceID); inst != nil {
			return k.ID, inst
		}
	}
	return "", nil
}

// syncDDNS 执行一次同步：拉实例当前 IP → upsert Cloudflare A 记录 → 落状态。
func (m *Monitor) syncDDNS(cfg *store.DDNSConfig, force bool) {
	now := time.Now().UnixMilli()
	ik := store.InstanceKey(cfg.Provider, cfg.InstanceID)
	if !force && cfg.LastSyncAt > 0 && now-cfg.LastSyncAt < ddnsSyncInterval.Milliseconds() {
		return
	}
	client := m.cfClient()
	if client == nil {
		m.deps.Store.PatchDDNS(ik, map[string]any{
			"lastSyncAt": float64(now),
			"lastStatus": "未配置 Cloudflare 凭证", "lastError": "请在 DDNS 设置里填写 Cloudflare 邮箱与 API Key",
		}, true)
		return
	}
	_, inst := m.instanceOwner(cfg.InstanceID)
	if inst == nil || inst.MainIP == "" {
		m.deps.Store.PatchDDNS(ik, map[string]any{
			"lastSyncAt": float64(now),
			"lastStatus": "实例不可用", "lastError": "实例不在任何账号下或无公网 IP",
		}, true)
		return
	}
	// IP 未变化：周期同步直接跳过 Cloudflare API（记录必然一致，连查询都省）；
	// 手动同步（force）仍校验一次，可修复记录被外部改动/删除的情况。
	if !force && cfg.LastIP != "" && cfg.LastIP == inst.MainIP {
		return
	}
	// Zone 解析：实例优先，未设置则回退全局默认 Zone
	zoneID := cfg.ZoneID
	zoneLabel := cfg.ZoneName
	if zoneID == "" {
		if pub := m.deps.Store.PublicCF(); pub.ZoneID != "" {
			zoneID = pub.ZoneID
			if zoneLabel == "" {
				zoneLabel = pub.ZoneName
			}
		}
	}
	if zoneLabel == "" {
		zoneLabel = zoneID // 未配置名称时用 Zone ID 显示
	}
	if zoneID == "" {
		m.deps.Store.PatchDDNS(ik, map[string]any{
			"lastSyncAt": float64(now),
			"lastStatus": "未配置 Zone", "lastError": "实例未设置 Zone ID，全局设置里也没有默认 Zone（Zone ID 与主机名至少配一项）",
		}, true)
		return
	}
	newIP, err := client.UpsertRecord(zoneID, cfg.Hostname, inst.MainIP, cfg.TTL, cfg.Proxied)
	if err != nil {
		m.deps.Store.PatchDDNS(ik, map[string]any{
			"lastSyncAt": float64(now), "lastStatus": "同步失败",
			"lastError": fmt.Sprintf("Cloudflare API 调用失败：%s（确认 Zone ID 与 Token 权限）", err.Error()),
		}, true)
		m.deps.Store.AddEvent("ddns", "warn",
			fmt.Sprintf("实例 %s 的 DDNS 同步失败：%s", cfg.InstanceID, err.Error()))
		return
	}
	m.deps.Store.PatchDDNS(ik, map[string]any{
		"lastSyncAt": float64(now), "lastStatus": "已同步", "lastError": "",
		"lastIp": inst.MainIP,
	}, true)
	m.deps.Store.AddEvent("ddns", "info",
		fmt.Sprintf("实例 %s DDNS 已同步：%s.%s → %s", cfg.InstanceID, cfg.Hostname, zoneLabel, newIP))
}

// ---------- Telegram 通知 ----------

// sendTG 发送一条文本消息。失败只记日志，绝不影响监测循环。
func (m *Monitor) sendTG(text string) {
	cfg := m.deps.Store.PublicTG()
	if !cfg.Enabled || cfg.ChatID == "" {
		return
	}
	token, err := m.deps.Store.TGToken()
	if err != nil {
		return // 未配置 Bot Token
	}
	apiURL := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", token)
	body, _ := json.Marshal(map[string]any{
		"chat_id": cfg.ChatID, "text": text, "disable_web_page_preview": true,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Printf("Telegram 通知发送失败: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		log.Printf("Telegram 通知发送失败: HTTP %d", resp.StatusCode)
	}
}

// creditTick 检查各账号可用额度与赠金到期，触发 Telegram 告警（每类每天最多一次）。
func (m *Monitor) creditTick() {
	cfg := m.deps.Store.PublicTG()
	if !cfg.Enabled {
		return
	}
	now := time.Now().UnixMilli()
	for _, k := range m.deps.Store.ListKeys("") {
		module, token, err := m.deps.Module(k.ID)
		if err != nil {
			continue
		}
		label := k.Label
		if label == "" {
			label = "****" + k.Tail
		}
		// 尽力领取赠金（领取去重由模块负责）；失败忽略，不影响后续账号检查。
		// 与紧随的 Account 会重复调厂商 API，靠模块内短时缓存消除（依赖 T08），本层不处理。
		if m.lastClaimTotal == nil {
			m.lastClaimTotal = map[string]float64{}
		}
		if claimer, ok := module.(provider.CreditsClaimer); ok {
			if promos, cerr := claimer.ClaimCredits(context.Background(), token); cerr == nil && len(promos) > 0 {
				total := 0.0
				for _, p := range promos {
					total += p.CreditRemaining
				}
				// 仅总额首次出现或较上次增加时记事件（模块去重后仍返回全量列表，不能每 tick 都记）
				if total > 0 {
					if prev, seen := m.lastClaimTotal[k.ID]; !seen || total > prev {
						m.lastClaimTotal[k.ID] = total
						m.deps.Store.AddEvent("credit", "info", fmt.Sprintf("账号「%s」自动领取赠金成功，共 $%.2f", label, total))
					}
				}
			}
		}
		acc, err := module.Account(context.Background(), token)
		if err != nil {
			continue // 账号级检测失败在账号组/健康检查里体现，不重复告警
		}
		available := acc.Available
		// 0) 赠金消耗折算（每小时一次）：预估已消耗 += 月费 × 小时 / 720
		if m.deps.MonthlyBurn != nil && k.PromoTotal > 0 {
			base := k.LastAccrueAt
			if base == 0 {
				base = now // 首次折算从现在开始计
			}
			if hours := float64(now-base) / float64(time.Hour.Milliseconds()); hours >= 1 {
				spent := m.deps.MonthlyBurn(k.ID) * hours / 720.0
				if spent > 0 {
					if remaining := m.deps.Store.PatchKeyPromo(k.ID, spent, now); remaining >= 0 {
						k.PromoSpent = k.PromoTotal - remaining
					}
				}
			}
		}
		// 1) 可用额度过低（厂商不提供余额时跳过，避免把「未知」当成 $0 误报）
		if acc.AvailableKnown && available < cfg.LowCredit && now-k.LastCreditAlertAt > 24*time.Hour.Milliseconds() {
			text := fmt.Sprintf("⚠️ 账号「%s」可用额度不足 $%.2f（阈值 $%.2f），即将无法新开实例，请及时处理",
				label, available, cfg.LowCredit)
			m.sendTG(text)
			m.markAlert(k.ID, "lastCreditAlertAt", now)
			m.deps.Store.AddEvent("credit", "warn", text)
		}
		// 2) 赠金即将过期 / 已过期
		if k.PromoExpireAt > 0 {
			daysLeft := int64((k.PromoExpireAt - now) / (24 * time.Hour.Milliseconds()))
			if daysLeft <= int64(cfg.ExpireWarnDays) && now-k.LastExpireAlertAt > 24*time.Hour.Milliseconds() {
				text := fmt.Sprintf("⏰ 账号「%s」赠金将于 %s 到期（剩 %d 天）",
					label, time.UnixMilli(k.PromoExpireAt).Format("2006-01-02"), daysLeft)
				if daysLeft < 0 {
					text = fmt.Sprintf("🚨 账号「%s」赠金已于 %s 过期，实例若未删除将继续按真钱计费！",
						label, time.UnixMilli(k.PromoExpireAt).Format("2006-01-02"))
				}
				m.sendTG(text)
				m.markAlert(k.ID, "lastExpireAlertAt", now)
				m.deps.Store.AddEvent("credit", "warn", text)
			}
		}
		// 3) 预估赠金剩余：剩余 ≤ 总额 10%，或按当前消耗速度还能撑 ≤ 5 天
		if k.PromoTotal > 0 {
			remaining := k.PromoTotal - k.PromoSpent
			if remaining < 0 {
				remaining = 0
			}
			text := ""
			if remaining <= k.PromoTotal*cfg.PromoRemainPercent/100 {
				text = fmt.Sprintf("💸 账号「%s」预估赠金剩余 %.0f%%（$%.2f / $%.2f，按实例月费自估），即将转为真钱计费",
					label, remaining/k.PromoTotal*100, remaining, k.PromoTotal)
				if remaining <= 0 {
					text = fmt.Sprintf("🚨 账号「%s」预估赠金已耗尽，实例即将按真钱计费，请及时处理或删除实例",
						label)
				}
			}
			// runway：剩余金额 ÷ 月消耗 = 还能撑多少天（月费为 0 视为无消耗，不告警）
			burn := m.deps.MonthlyBurn(k.ID)
			if burn > 0 {
				runwayDays := remaining / burn * 30
				if runwayDays <= float64(cfg.PromoRunwayDays) {
					if text != "" {
						text += "；"
					}
					text += fmt.Sprintf("⏳ 按当前消耗速度赠金约还能撑 %.1f 天", runwayDays)
				}
			}
			if text != "" && now-k.LastPromoAlertAt > 24*time.Hour.Milliseconds() {
				m.sendTG(text)
				m.markAlert(k.ID, "lastPromoAlertAt", now)
				m.deps.Store.AddEvent("credit", "warn", text)
			}
		}
	}
}

// markAlert 更新告警节流时间戳（Key 字段更新，委托给 PatchKeyAlert）。
func (m *Monitor) markAlert(keyID, field string, at int64) {
	m.deps.Store.PatchKeyAlert(keyID, field, at)
}

// Tick 跑一轮监测（自愈 + 账号组 + DDNS + 额度告警）。并发安全：同一时刻只跑一轮。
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
	m.safe(m.ddnsTick)
	m.safe(m.creditTick)
	// replaceTick 放最后：赠金消耗折算在 creditTick，先折算再判定「赠金耗尽」
	m.safe(m.replaceTick)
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

// Start 启动监测循环，intervalMs 为扫描周期，guardMs 为实例守护周期（默认 60s）。
func (m *Monitor) Start(intervalMs, guardMs int) {
	go func() {
		m.Tick() // 启动后先跑一轮，不用等第一个周期
		ticker := time.NewTicker(time.Duration(intervalMs) * time.Millisecond)
		for range ticker.C {
			m.Tick()
		}
	}()
	if guardMs > 0 {
		go func() {
			m.guardTick() // 启动后先跑一轮
			ticker := time.NewTicker(time.Duration(guardMs) * time.Millisecond)
			for range ticker.C {
				m.guardTick()
			}
		}()
	}
}

// ---------- 实例守护（外部删除自动重建）----------

// guardTick 每分钟拉一次各账号 live 实例列表：缓存里存在但 live 里消失的实例
// = 被外部删除 → 自动用保存的配置重建（只有面板删除才会清缓存，不会触发）。
// API 拉取失败时跳过整轮，绝不基于陈旧数据误重建。
func (m *Monitor) guardTick() {
	for _, k := range m.deps.Store.ListKeys("") {
		// 账号替换进行中：旧实例会被逐个删除并迁移，绝不能当外部删除重建
		m.replaceMu.Lock()
		replacing := m.replacing[k.ID]
		m.replaceMu.Unlock()
		if replacing {
			continue
		}
		live, err := m.deps.ListInstancesLive(k.ID)
		if err != nil {
			continue
		}
		liveIDs := make(map[string]bool, len(live))
		for _, inst := range live {
			liveIDs[inst.ID] = true
		}
		c := m.deps.Store.GetCache(k.ID)
		if c == nil {
			continue
		}
		for _, x := range c.Instances {
			if liveIDs[x.ID] {
				continue
			}
			// 面板自己的重建/恢复任务正在处理这个实例：跳过
			if m.deps.IsBusy != nil && m.deps.IsBusy(x.ID) {
				continue
			}
			m.mu.Lock()
			if at, ok := m.recreating[x.ID]; ok && time.Since(time.UnixMilli(at)) < recreatingInProgressTTL {
				m.mu.Unlock()
				continue
			}
			m.recreating[x.ID] = time.Now().UnixMilli()
			m.mu.Unlock()
			go m.recreateOne(k.ID, x)
		}
	}
}

// recreateOne 自动重建一个被外部删除的实例：事件日志 + TG 通知 + 用保存配置重建。
func (m *Monitor) recreateOne(keyID string, old store.Instance) {
	label := fieldOr(map[string]any{"label": old.Label}, "label", old.ID)
	m.deps.Store.AddEvent("recreate", "warn",
		fmt.Sprintf("实例 %s（%s）已从账号列表消失（可能被外部删除），正在用保存配置自动重建", label, old.ID))
	m.sendTG(fmt.Sprintf("实例 %s（%s）已被外部删除，已自动用保存配置重建", label, old.ID))
	newID := m.deps.RecreateInstance(keyID, old.ID, "外部删除自动重建")
	if newID != "" {
		m.deps.Store.AddEvent("recreate", "info",
			fmt.Sprintf("实例 %s 已自动重建为新实例 %s", label, newID))
	}
}

// CheckInstanceNow 立即探测（可能触发重建）。
func (m *Monitor) CheckInstanceNow(providerID, instanceID string) (map[string]any, error) {
	cfg := m.deps.Store.GetSelfHeal(store.InstanceKey(providerID, instanceID))
	if cfg == nil {
		return nil, fmt.Errorf("该实例未配置自愈")
	}
	return m.CheckOne(cfg, true), nil
}

// cacheToInstances 把缓存实例转成统一实例（账号替换回退路径）。
func cacheToInstances(c *store.InstanceCache) []provider.Instance {
	out := make([]provider.Instance, 0, len(c.Instances))
	for _, x := range c.Instances {
		out = append(out, convert.ToProvider(x))
	}
	return out
}

func fieldOr(target map[string]any, key, fallback string) string {
	if v, ok := target[key].(string); ok && v != "" {
		return v
	}
	return fallback
}
