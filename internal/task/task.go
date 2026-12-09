// Package task 管理创建/重建实例的异步任务：
//   - 内存态任务表（最多留 100 个），前端轮询 GET /api/tasks/:id
//   - 创建按 requestId 幂等去重：同一 requestId 只建一次任务，
//     防止连点重复开真机烧钱
//   - 任务执行委托给云厂商模块（provider.Module）：
//     面板核心不出现任何厂商专有 API 细节
package task

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"vultr-panel/internal/convert"
	"vultr-panel/internal/provider"
	"vultr-panel/internal/store"
)

const (
	pollInterval = 3 * time.Second
	pollMax      = 200 // 10 分钟
)

// Step 是任务里的一个步骤。
type Step struct {
	Label  string `json:"label"`
	Status string `json:"status"` // pending/running/ok/fail
	Detail string `json:"detail"`
}

// Task 是一个异步任务。mu 保护 Steps 等字段：任务 goroutine 写入，
// HTTP handler 并发序列化读取，必须加锁。
type Task struct {
	ID         string `json:"id"`
	KeyID      string `json:"keyId"`
	Provider   string `json:"provider"`
	Label      string `json:"label"`
	State      string `json:"state"` // running / done / failed
	Steps      []Step `json:"steps"`
	InstanceID string `json:"instanceId"`
	IP         string `json:"ip"`
	SSHCommand string `json:"sshCommand"`
	Error      string `json:"error"`
	CreatedAt  int64  `json:"createdAt"`
	FinishedAt int64  `json:"finishedAt"`

	mu sync.Mutex
}

// setFinal 标记任务终态（done/failed），供任务 goroutine 调用。
func (t *Task) setFinal(state, errMsg, instanceID, ip, sshCmd string) {
	t.mu.Lock()
	t.State = state
	t.Error = errMsg
	t.InstanceID = instanceID
	t.IP = ip
	t.SSHCommand = sshCmd
	t.FinishedAt = time.Now().UnixMilli()
	t.mu.Unlock()
}

// snapshot 返回可安全序列化的副本（Steps 切片拷贝）。
func (t *Task) snapshot() *Task {
	t.mu.Lock()
	defer t.mu.Unlock()
	cp := &Task{
		ID: t.ID, KeyID: t.KeyID, Provider: t.Provider, Label: t.Label, State: t.State,
		Steps:      append([]Step(nil), t.Steps...),
		InstanceID: t.InstanceID, IP: t.IP, SSHCommand: t.SSHCommand,
		Error: t.Error, CreatedAt: t.CreatedAt, FinishedAt: t.FinishedAt,
	}
	return cp
}

// Deps 是任务执行所需的依赖。
type Deps struct {
	Store *store.Store
	// Module 返回账号对应的厂商模块与明文 token。
	Module  func(keyID string) (provider.Module, string, error)
	SSHPort int
	// SyncDDNS 在实例（含重建）就绪后同步 DDNS；nil = 未启用。
	SyncDDNS func(providerID, instanceID string)
}

// Manager 管理任务表与创建幂等去重。
type Manager struct {
	mu     sync.Mutex
	tasks  map[string]*Task
	dedupe map[string]string // requestId -> taskID
	// busy 记录正在重建/恢复的旧实例 ID（value = 开始时间），
	// 让实例守护知道「这个实例消失是面板自己干的」，不要触发外部删除自动重建。
	busy map[string]int64
	deps Deps
}

func NewManager(d Deps) *Manager {
	return &Manager{tasks: map[string]*Task{}, dedupe: map[string]string{}, busy: map[string]int64{}, deps: d}
}

// IsBusy 报告实例是否正被重建/恢复任务处理（供实例守护跳过）。
func (m *Manager) IsBusy(instanceID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.busy[instanceID]
	return ok
}

func (m *Manager) markBusy(instanceID string) {
	m.mu.Lock()
	m.busy[instanceID] = time.Now().UnixMilli()
	m.mu.Unlock()
}

func (m *Manager) clearBusy(instanceID string) {
	m.mu.Lock()
	delete(m.busy, instanceID)
	m.mu.Unlock()
}

// claimBusy 原子占位：实例已有重建/恢复任务在跑时返回 false，
// 让调用方跳过额外重建（防双份计费）。
func (m *Manager) claimBusy(instanceID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.busy[instanceID]; ok {
		return false
	}
	m.busy[instanceID] = time.Now().UnixMilli()
	return true
}

// RunBusy 在实例上执行一个会短暂让它从云端消失的操作（如手动删除），
// 期间实例守护跳过该实例，避免把面板自己的操作当成外部删除去重建。
func (m *Manager) RunBusy(instanceID string, fn func() error) error {
	m.markBusy(instanceID)
	defer m.clearBusy(instanceID)
	return fn()
}

func randomTaskID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func (m *Manager) newTask(keyID, providerID, label string) *Task {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.newTaskLocked(keyID, providerID, label)
}

func (m *Manager) newTaskLocked(keyID, providerID, label string) *Task {
	t := &Task{
		ID: randomTaskID(), KeyID: keyID, Provider: providerID, Label: label,
		State: "running", Steps: []Step{},
		CreatedAt: time.Now().UnixMilli(),
	}
	m.tasks[t.ID] = t
	// 只保留最近 100 个
	if len(m.tasks) > 100 {
		var oldest *Task
		for _, tt := range m.tasks {
			if oldest == nil || tt.CreatedAt < oldest.CreatedAt {
				oldest = tt
			}
		}
		if oldest != nil {
			delete(m.tasks, oldest.ID)
		}
	}
	return t
}

// BeginCreate 原子地完成「幂等查重 → 建任务 → 登记 requestId → 启动」：
// 并发相同 requestId 的请求只会创建一个任务（防连点重复开真机烧钱）。
// 返回 (任务, 是否重复)。
func (m *Manager) BeginCreate(requestID, keyID, providerID, label string, req provider.CreateRequest, saveScript bool) (*Task, bool) {
	m.mu.Lock()
	if requestID != "" {
		if id, ok := m.dedupe[requestID]; ok && m.tasks[id] != nil {
			t := m.tasks[id]
			m.mu.Unlock()
			return t, true
		}
	}
	t := m.newTaskLocked(keyID, providerID, label)
	m.step(t, "提交创建请求", "pending", "")
	if req.Script != "" {
		m.step(t, "注入开机脚本", "pending", "")
	}
	m.step(t, "等待实例就绪", "pending", "")
	if requestID != "" {
		m.dedupe[requestID] = t.ID
		// 去重表最多留 500 个，淘汰任务最旧的一条
		if len(m.dedupe) > 500 {
			var oldestKey string
			var oldestAt int64
			for k, id := range m.dedupe {
				if tt := m.tasks[id]; tt != nil && (oldestKey == "" || tt.CreatedAt < oldestAt) {
					oldestKey, oldestAt = k, tt.CreatedAt
				}
			}
			if oldestKey != "" {
				delete(m.dedupe, oldestKey)
			}
		}
	}
	m.mu.Unlock()

	m.RunCreate(t, req, saveScript)
	return t, false
}

func (m *Manager) pendingStep(t *Task, label string) {
	m.step(t, label, "pending", "")
}

func (m *Manager) step(t *Task, label, status, detail string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := range t.Steps {
		if t.Steps[i].Label == label {
			t.Steps[i].Status = status
			t.Steps[i].Detail = detail
			return
		}
	}
	t.Steps = append(t.Steps, Step{Label: label, Status: status, Detail: detail})
}

func (m *Manager) Get(id string) *Task {
	m.mu.Lock()
	defer m.mu.Unlock()
	return copyTask(m.tasks[id])
}

// copyTask 返回任务副本，避免 HTTP 序列化与任务 goroutine 写共享。
func copyTask(t *Task) *Task {
	if t == nil {
		return nil
	}
	return t.snapshot()
}

// List 按创建时间倒序，最多 50 个。
func (m *Manager) List() []*Task {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Task, 0, len(m.tasks))
	for _, t := range m.tasks {
		out = append(out, copyTask(t))
	}
	// 简单插入排序（任务量 ≤100）
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].CreatedAt > out[j-1].CreatedAt; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	if len(out) > 50 {
		out = out[:50]
	}
	return out
}

// WaitDone 轮询任务直到完成（供账号组替换等同步流程使用）。
func (m *Manager) WaitDone(taskID string, maxWait time.Duration) (*Task, error) {
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		t := m.Get(taskID)
		if t == nil {
			return nil, fmt.Errorf("任务不存在")
		}
		if t.State != "running" {
			return t, nil
		}
		time.Sleep(2 * time.Second)
	}
	return nil, fmt.Errorf("等待任务完成超时")
}

// instanceKey 是实例级配置的命名空间 key。
func instanceKey(providerID, instanceID string) string {
	return store.InstanceKey(providerID, instanceID)
}

// ---------- 创建 ----------

// RunCreate 提交创建请求，异步执行：提交 → 存密码/脚本 → 等就绪。
func (m *Manager) RunCreate(t *Task, req provider.CreateRequest, saveScript bool) {
	go m.runCreate(t, req, saveScript)
}

func (m *Manager) runCreate(t *Task, req provider.CreateRequest, saveScript bool) {
	d := m.deps
	module, token, err := d.Module(t.KeyID)
	if err != nil {
		t.setFinal("failed", err.Error(), "", "", "")
		return
	}
	res, err := module.Create(context.Background(), token, req, func(label, status, detail string) {
		m.step(t, label, status, detail)
	})
	if err != nil {
		t.setFinal("failed", err.Error(), "", "", "")
		return
	}
	ik := instanceKey(module.ID(), res.Instance.ID)
	if res.Password != "" {
		d.Store.SetPassword(ik, res.Password)
	}
	if saveScript && req.Script != "" {
		d.Store.SetScript(ik, req.Script)
	}
	if req.Script != "" {
		m.step(t, "注入开机脚本", "ok", "创建时注入（cloud-init / user_data）")
	}
	final, err := m.waitReady(module, token, res.Instance.ID, t)
	if err != nil {
		t.setFinal("failed", err.Error(), "", "", "")
		return
	}
	m.finishCreate(t, module, final)
}

func (m *Manager) waitReady(module provider.Module, token, instanceID string, t *Task) (provider.Instance, error) {
	// 自适应轮询 + 总时限 10 分钟：前 30 秒每 2 秒查一次（实例通常
	// 60~90 秒就绪），之后逐步放宽到 15 秒。deadline 保证总时长不变。
	deadline := time.Now().Add(pollMax * pollInterval)
	var lastErr error
	for i := 0; ; i++ {
		inst, err := module.GetInstance(context.Background(), token, instanceID)
		if err != nil {
			// 瞬时错误（限流/5xx）不致命：跳过本轮继续等，deadline 到了才认失败
			lastErr = err
		} else {
			lastErr = nil
			m.step(t, "等待实例就绪", "running",
				fmt.Sprintf("status=%s power=%s ip=%s", inst.Status, inst.PowerStatus, orDash(inst.MainIP)))
			if inst.Running() {
				return inst, nil
			}
		}
		interval := pollInterval
		if i >= 15 { // 30 秒后
			interval = 15 * time.Second
		} else if i >= 6 { // 12 秒后
			interval = 5 * time.Second
		}
		if time.Now().Add(interval).After(deadline) {
			if lastErr != nil {
				return provider.Instance{}, lastErr
			}
			return provider.Instance{}, fmt.Errorf("等待实例就绪超时（10 分钟）")
		}
		time.Sleep(interval)
	}
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

func (m *Manager) finishCreate(t *Task, module provider.Module, inst provider.Instance) {
	d := m.deps
	m.step(t, "等待实例就绪", "ok", inst.MainIP)
	m.upsertCache(t.KeyID, module.ID(), inst)
	t.setFinal("done", "", inst.ID, inst.MainIP, convert.SSHCommand(inst, d.SSHPort))
}

// upsertCache 把实例写入账号缓存（新建/重建后立即可操作）。
func (m *Manager) upsertCache(keyID, providerID string, inst provider.Instance) {
	d := m.deps
	ik := instanceKey(providerID, inst.ID)
	cache := d.Store.GetCache(keyID)
	var list []store.Instance
	if cache != nil {
		list = cache.Instances
	}
	filtered := make([]store.Instance, 0, len(list)+1)
	for _, x := range list {
		if x.ID != inst.ID {
			filtered = append(filtered, x)
		}
	}
	public := convert.StoreInstance(inst, providerID, keyID, "", d.SSHPort, d.Store.GetPassword(ik) != "")
	filtered = append([]store.Instance{public}, filtered...)
	d.Store.SetCache(keyID, filtered)
}

// removeFromCache 从账号缓存移除实例。
func (m *Manager) removeFromCache(keyID, instanceID string) {
	if cache := m.deps.Store.GetCache(keyID); cache != nil {
		list := make([]store.Instance, 0, len(cache.Instances))
		for _, x := range cache.Instances {
			if x.ID != instanceID {
				list = append(list, x)
			}
		}
		m.deps.Store.SetCache(keyID, list)
	}
}

// ---------- 重建 / 恢复 ----------

// RunRebuild 删除旧实例并以相同配置创建新实例（开机脚本与自愈配置自动跟随）。
func (m *Manager) RunRebuild(t *Task, oldID string, overrides map[string]any) {
	// 同步登记「旧实例正在重建」：守护循环下一轮看到旧实例消失时
	// 必须跳过，否则会把它当成外部删除又重建一台（双份计费）。
	m.markBusy(oldID)
	go func() {
		defer m.clearBusy(oldID)
		m.runRebuild(t, oldID, overrides)
	}()
}

func (m *Manager) runRebuild(t *Task, oldID string, overrides map[string]any) {
	d := m.deps
	module, token, err := d.Module(t.KeyID)
	if err != nil {
		m.failRebuild(t, err)
		return
	}
	old, err := m.resolveOld(module, token, t.KeyID, oldID)
	if err != nil {
		m.failRebuild(t, err)
		return
	}
	ik := instanceKey(module.ID(), oldID)
	script := d.Store.GetScript(ik)
	if script == "" {
		// 本地没存脚本（创建时未勾选「保存开机脚本」）：删机前从云端读回
		// 已部署的 user_data，否则旧实例一删，脚本就永久丢失。
		if ud, uerr := module.GetUserData(context.Background(), token, oldID); uerr == nil {
			script = ud
		}
	}
	oldPw := d.Store.GetPassword(ik)

	res, err := module.Rebuild(context.Background(), token, old, script, oldPw, overrides, func(label, status, detail string) {
		m.step(t, label, status, detail)
	})
	if err != nil {
		m.failRebuild(t, err)
		return
	}
	// 新实例已创建：立即迁移本地配置（密码/脚本/自愈/DDNS）与缓存，再等就绪。
	// 等待失败也不能把配置留在已删除的旧实例 ID 上。
	m.migrateInstanceConfig(t, module, old, oldID, oldPw, script, &res)
	final, err := m.waitReady(module, token, res.Instance.ID, t)
	if err != nil {
		// 失败边缘最后确认：瞬时 API 错误/超时边缘，实例可能其实已就绪
		if last, lerr := module.GetInstance(context.Background(), token, res.Instance.ID); lerr == nil && last.Running() {
			last.SpentBase = res.Instance.SpentBase // 云端拉回的实例不带本地结转基数
			res.Instance = last
			m.finishRebuild(t, module, res)
			return
		}
		// 确认失败：缓存同步真实状态（避免卡在创建响应的 pending），再标记任务失败
		m.syncCacheAfterFail(t, module, token, res.Instance)
		m.failWait(t, "rebuild", res.Instance, err)
		return
	}
	final.SpentBase = res.Instance.SpentBase // 云端拉回的实例不带本地结转基数
	res.Instance = final
	m.finishRebuild(t, module, res)
}

// RunRecreate 外部删除后自动重建：旧实例已不存在，用本地保存的配置原样重建，
// 开机脚本 / 自愈配置 / DDNS 配置全部迁移到新实例。绝不能再删旧实例。
func (m *Manager) RunRecreate(t *Task, oldID string) {
	m.markBusy(oldID)
	go func() {
		defer m.clearBusy(oldID)
		m.runRecreate(t, oldID)
	}()
}

func (m *Manager) runRecreate(t *Task, oldID string) {
	d := m.deps
	module, token, err := d.Module(t.KeyID)
	if err != nil {
		m.failRecreate(t, err)
		return
	}
	old, err := m.resolveOld(module, token, t.KeyID, oldID)
	if err != nil {
		m.failRecreate(t, err)
		return
	}
	ik := instanceKey(module.ID(), oldID)
	script := d.Store.GetScript(ik)
	oldPw := d.Store.GetPassword(ik)

	res, err := module.Recreate(context.Background(), token, old, script, oldPw, func(label, status, detail string) {
		m.step(t, label, status, detail)
	})
	if err != nil {
		m.failRecreate(t, err)
		return
	}
	m.migrateInstanceConfig(t, module, old, oldID, oldPw, script, &res)
	final, err := m.waitReady(module, token, res.Instance.ID, t)
	if err != nil {
		// 失败边缘最后确认：瞬时 API 错误/超时边缘，实例可能其实已就绪
		if last, lerr := module.GetInstance(context.Background(), token, res.Instance.ID); lerr == nil && last.Running() {
			last.SpentBase = res.Instance.SpentBase // 云端拉回的实例不带本地结转基数
			res.Instance = last
			m.finishRebuild(t, module, res)
			return
		}
		m.syncCacheAfterFail(t, module, token, res.Instance)
		m.failWait(t, "recreate", res.Instance, err)
		return
	}
	final.SpentBase = res.Instance.SpentBase // 云端拉回的实例不带本地结转基数
	res.Instance = final
	m.finishRebuild(t, module, res)
}

// resolveOld 优先用缓存里的实例配置；缓存没有时实时拉取。
func (m *Manager) resolveOld(module provider.Module, token, keyID, oldID string) (provider.Instance, error) {
	if cache := m.deps.Store.GetCache(keyID); cache != nil {
		for _, x := range cache.Instances {
			if x.ID == oldID {
				return convert.ToProvider(x), nil
			}
		}
	}
	return module.GetInstance(context.Background(), token, oldID)
}

// parseCreated 解析实例创建时间（与 server.parseCreatedAt 同口径）。
func parseCreated(s string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02T15:04:05.999999999"} {
		if ts, err := time.Parse(layout, s); err == nil {
			return ts, true
		}
	}
	return time.Time{}, false
}

// planPrice 从选项缓存查套餐月费（重建结转已花费用），取不到返回 0。
func (m *Manager) planPrice(providerID, plan string) float64 {
	opts := m.deps.Store.GetOptions(providerID)
	if opts == nil {
		return 0
	}
	for _, p := range opts.Plans {
		if p.ID == plan {
			return p.Price
		}
	}
	return 0
}

// migrateInstanceConfig 把旧实例的本地配置迁移到新实例（密码/脚本/自愈/DDNS）并更新缓存。
// 新实例创建成功后必须立即调用：旧实例此时已销毁，配置再留在旧 ID 上就等于丢失。
// SpentBase：把旧实例当时的已花费结转到新实例，已花费估算跨重建连续累计。
func (m *Manager) migrateInstanceConfig(t *Task, module provider.Module, old provider.Instance, oldID, oldPw, script string, res *provider.CreateResult) {
	d := m.deps
	newID := res.Instance.ID
	oldIK := instanceKey(module.ID(), oldID)
	newIK := instanceKey(module.ID(), newID)

	// 结转已花费：旧实例基数 + 旧套餐月费 × 旧实例存在时长（取不到价格时只结转基数）
	if cost := m.planPrice(module.ID(), old.Plan); cost > 0 {
		if created, ok := parseCreated(old.DateCreated); ok && created.Before(time.Now()) {
			res.Instance.SpentBase += old.SpentBase + cost*time.Since(created).Hours()/720
		} else {
			res.Instance.SpentBase += old.SpentBase
		}
	} else {
		res.Instance.SpentBase += old.SpentBase
	}

	password := res.Password
	if password == "" {
		password = oldPw // 绝不能丢旧密码
	}
	if password != "" {
		d.Store.SetPassword(newIK, password)
	}
	d.Store.SetPassword(oldIK, "")
	if script != "" {
		d.Store.SetScript(newIK, script)
	}
	d.Store.MoveScript(oldIK, newIK)
	d.Store.MoveSelfHeal(oldIK, newIK)
	d.Store.MoveDDNS(oldIK, newIK)
	d.Store.MoveRebuilds(oldIK, newIK)
	d.Store.RecordRebuild(newIK) // 手动/自愈/外部删除三条重建路径都汇聚于此
	m.removeFromCache(t.KeyID, oldID)
	m.upsertCache(t.KeyID, module.ID(), res.Instance)
}

// finishRebuild 在实例就绪后收尾：刷新缓存、立即同步 DDNS、标记任务完成。
func (m *Manager) finishRebuild(t *Task, module provider.Module, res provider.CreateResult) {
	d := m.deps
	m.upsertCache(t.KeyID, module.ID(), res.Instance)
	// 重建换 IP：DDNS 记录立即同步（不等监测周期）
	if d.SyncDDNS != nil {
		d.SyncDDNS(module.ID(), res.Instance.ID)
	}
	// 实例已确认 running：重启 2 分钟探测冷却，等服务完全起来再判定被墙
	if ik := store.InstanceKey(module.ID(), res.Instance.ID); ik != "" {
		d.Store.PatchSelfHeal(ik, map[string]any{"lastActionAt": float64(time.Now().UnixMilli())}, true)
	}
	t.setFinal("done", "", res.Instance.ID, res.Instance.MainIP, convert.SSHCommand(res.Instance, d.SSHPort))
}

// syncCacheAfterFail 重建等待失败后，把缓存同步为实例真实状态（拉得到就拉，
// 拉不到保持现状），避免缓存一直停在创建响应的 pending 上。
func (m *Manager) syncCacheAfterFail(t *Task, module provider.Module, token string, inst provider.Instance) {
	if last, err := module.GetInstance(context.Background(), token, inst.ID); err == nil {
		inst = last
	}
	m.upsertCache(t.KeyID, module.ID(), inst)
}

// failWait 处理「实例已创建、配置已迁移，但等待就绪失败」：任务标记失败，
// 但仍回填新实例 ID，避免用户误以为实例没建出来而重复创建。
func (m *Manager) failWait(t *Task, kind string, inst provider.Instance, err error) {
	t.setFinal("failed", err.Error(), inst.ID, inst.MainIP, convert.SSHCommand(inst, m.deps.SSHPort))
	m.deps.Store.AddEvent(kind, "error", fmt.Sprintf("%s 已创建但等待就绪失败：%s", t.Label, err.Error()))
}

func (m *Manager) failRebuild(t *Task, err error) {
	t.setFinal("failed", err.Error(), "", "", "")
	m.deps.Store.AddEvent("rebuild", "error",
		fmt.Sprintf("%s 失败：%s", t.Label, err.Error()))
}

func (m *Manager) failRecreate(t *Task, err error) {
	t.setFinal("failed", err.Error(), "", "", "")
	m.deps.Store.AddEvent("recreate", "error",
		fmt.Sprintf("%s 失败：%s", t.Label, err.Error()))
}

// NewCreateTask 创建一个「创建实例」任务并启动。
func (m *Manager) NewCreateTask(keyID, providerID, label string, req provider.CreateRequest, saveScript bool) *Task {
	t := m.newTask(keyID, providerID, label)
	m.pendingStep(t, "提交创建请求")
	if req.Script != "" {
		m.pendingStep(t, "注入开机脚本")
	}
	m.pendingStep(t, "等待实例就绪")
	m.RunCreate(t, req, saveScript)
	return t
}

// NewRebuildTask 创建一个「删机重建」任务并启动；已有重建在跑时返回 nil。
func (m *Manager) NewRebuildTask(keyID, providerID, label, oldID string, overrides map[string]any) *Task {
	if !m.claimBusy(oldID) {
		return nil
	}
	t := m.newTask(keyID, providerID, label)
	for _, l := range []string{"删除旧实例", "以相同配置创建新实例", "等待实例就绪"} {
		m.pendingStep(t, l)
	}
	m.RunRebuild(t, oldID, overrides)
	return t
}

// NewRecreateTask 创建一个「外部删除后自动重建」任务并启动；已有恢复在跑时返回 nil。
func (m *Manager) NewRecreateTask(keyID, providerID, label, oldID string) *Task {
	if !m.claimBusy(oldID) {
		return nil
	}
	t := m.newTask(keyID, providerID, label)
	for _, l := range []string{"以保存配置重建实例", "等待实例就绪"} {
		m.pendingStep(t, l)
	}
	m.RunRecreate(t, oldID)
	return t
}
