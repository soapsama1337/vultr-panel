// Package task 管理创建/重建实例的异步任务：
//   - 内存态任务表（最多留 100 个），前端轮询 GET /api/tasks/:id
//   - 创建按 requestId 幂等去重：同一 requestId 只建一次任务，
//     防止连点重复开真机烧钱
//   - 重建 = DELETE 旧实例 + 以相同配置创建新实例（Vultr 只有 DELETE 停计费）
package task

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"slices"
	"sync"
	"time"

	"vultr-panel/internal/store"
	"vultr-panel/internal/vultr"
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
		ID: t.ID, KeyID: t.KeyID, Label: t.Label, State: t.State,
		Steps:      append([]Step(nil), t.Steps...),
		InstanceID: t.InstanceID, IP: t.IP, SSHCommand: t.SSHCommand,
		Error: t.Error, CreatedAt: t.CreatedAt, FinishedAt: t.FinishedAt,
	}
	return cp
}

// Deps 是任务执行所需的依赖。
type Deps struct {
	Store     *store.Store
	NewClient func(keyID string) *vultr.Client
	SSHPort   int
	// SyncDDNS 在实例（含重建）就绪后同步 DDNS；nil = 未启用。
	SyncDDNS func(instanceID string)
}

// Manager 管理任务表与创建幂等去重。
type Manager struct {
	mu     sync.Mutex
	tasks  map[string]*Task
	dedupe map[string]string // requestId -> taskID
	deps   Deps
}

func NewManager(d Deps) *Manager {
	return &Manager{tasks: map[string]*Task{}, dedupe: map[string]string{}, deps: d}
}

func randomTaskID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func (m *Manager) newTask(keyID, label string) *Task {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.newTaskLocked(keyID, label)
}

func (m *Manager) newTaskLocked(keyID, label string) *Task {
	t := &Task{
		ID: randomTaskID(), KeyID: keyID, Label: label,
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
func (m *Manager) BeginCreate(requestID, keyID, label string, payload map[string]any, saveScript bool) (*Task, bool) {
	m.mu.Lock()
	if requestID != "" {
		if id, ok := m.dedupe[requestID]; ok && m.tasks[id] != nil {
			t := m.tasks[id]
			m.mu.Unlock()
			return t, true
		}
	}
	t := m.newTaskLocked(keyID, label)
	m.step(t, "提交创建请求", "pending", "")
	if ud, ok := payload["user_data"].(string); ok && ud != "" {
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

	m.RunCreate(t, payload, saveScript)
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

// ---------- 创建 ----------

// RunCreate 提交创建请求，异步执行：提交 → 存密码/脚本 → 等就绪。
func (m *Manager) RunCreate(t *Task, payload map[string]any, saveScript bool) {
	go m.runCreate(t, payload, saveScript)
}

func (m *Manager) runCreate(t *Task, payload map[string]any, saveScript bool) {
	d := m.deps
	client := d.NewClient(t.KeyID)
	stepLabel := "提交创建请求"
	m.step(t, stepLabel, "running", "")
	raw, err := client.CreateInstance(payload)
	if err != nil {
		m.step(t, stepLabel, "fail", err.Error())
		t.setFinal("failed", err.Error(), "", "", "")
		return
	}
	inst := vultr.NormalizeMap(raw)
	m.step(t, stepLabel, "ok", inst.ID)
	// Vultr 的 default_password 只在创建响应里给一次，加密存下来；
	// 请求里指定了自定义密码时优先用它（Vultr 响应可能不回显）
	password, _ := payload["default_password"].(string)
	if password == "" {
		password = inst.DefaultPassword
	}
	if password != "" {
		d.Store.SetPassword(inst.ID, password)
	}
	if saveScript {
		if ud, ok := payload["user_data"].(string); ok {
			if decoded, err := base64.StdEncoding.DecodeString(ud); err == nil {
				d.Store.SetScript(inst.ID, string(decoded))
			} else {
				d.Store.SetScript(inst.ID, ud)
			}
		}
	}
	if ud, ok := payload["user_data"].(string); ok && ud != "" {
		m.step(t, "注入开机脚本", "ok", "cloud-init user_data（Vultr 无串口控制台，仅创建时注入）")
	}
	final, err := m.waitReady(client, inst.ID, t)
	if err != nil {
		t.setFinal("failed", err.Error(), "", "", "")
		return
	}
	m.finishCreate(t, client, final)
}

func (m *Manager) waitReady(client *vultr.Client, instanceID string, t *Task) (vultr.Instance, error) {
	// 自适应轮询 + 总时限 10 分钟：前 30 秒每 2 秒查一次（实例通常
	// 60~90 秒就绪），之后逐步放宽到 15 秒——固定 3 秒轮询会让长任务
	// 白白发几十次 API 请求。deadline 保证总时长不变。
	deadline := time.Now().Add(pollMax * pollInterval)
	for i := 0; ; i++ {
		raw, err := client.GetInstance(instanceID)
		if err != nil {
			return vultr.Instance{}, err
		}
		inst := vultr.NormalizeMap(raw)
		m.step(t, "等待实例就绪", "running",
			fmt.Sprintf("status=%s power=%s ip=%s", inst.Status, inst.PowerStatus, orDash(inst.MainIP)))
		if inst.Status == "active" && inst.PowerStatus == "running" && inst.MainIP != "" {
			return inst, nil
		}
		interval := pollInterval
		if i >= 15 { // 30 秒后
			interval = 15 * time.Second
		} else if i >= 6 { // 12 秒后
			interval = 5 * time.Second
		}
		if time.Now().Add(interval).After(deadline) {
			return vultr.Instance{}, fmt.Errorf("等待实例就绪超时（10 分钟）")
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

func (m *Manager) finishCreate(t *Task, client *vultr.Client, inst vultr.Instance) {
	d := m.deps
	m.step(t, "等待实例就绪", "ok", inst.MainIP)
	// 更新缓存，让新实例立即可操作
	cache := d.Store.GetCache(t.KeyID)
	var list []store.Instance
	if cache != nil {
		list = cache.Instances
	}
	filtered := list[:0]
	for _, x := range list {
		if x.ID != inst.ID {
			filtered = append(filtered, x)
		}
	}
	public := vultr.PublicInstance(inst, t.KeyID, "", d.SSHPort, d.Store.GetPassword(inst.ID) != "")
	filtered = append([]store.Instance{public}, filtered...)
	d.Store.SetCache(t.KeyID, filtered)

	t.setFinal("done", "", inst.ID, inst.MainIP, vultr.SSHCommand(inst, d.SSHPort))
}

// RunRebuild 删除旧实例并以相同配置创建新实例（开机脚本与自愈配置自动跟随）。
func (m *Manager) RunRebuild(t *Task, oldID string, overrides map[string]any) {
	go m.runRebuild(t, oldID, overrides)
}

func (m *Manager) runRebuild(t *Task, oldID string, overrides map[string]any) {
	d := m.deps
	client := d.NewClient(t.KeyID)

	var old vultr.Instance
	cache := d.Store.GetCache(t.KeyID)
	found := false
	if cache != nil {
		for _, x := range cache.Instances {
			if x.ID == oldID {
				old = storeToVultr(x)
				found = true
				break
			}
		}
	}
	if !found {
		// 缓存里没有（例如自愈触发时还未刷新过列表），实时拉取配置
		raw, err := client.GetInstance(oldID)
		if err != nil {
			m.failRebuild(t, err)
			return
		}
		old = vultr.NormalizeMap(raw)
	}
	script := d.Store.GetScript(oldID)

	m.step(t, "删除旧实例", "running", "")
	if err := client.DeleteInstance(oldID); err != nil {
		m.failRebuild(t, err)
		return
	}
	m.step(t, "删除旧实例", "ok", "旧实例磁盘数据已销毁")

	payload := map[string]any{
		"region":           old.Region,
		"plan":             old.Plan,
		"os_id":            old.OsID,
		"label":            old.Label,
		"hostname":         old.Hostname,
		"tags":             old.Tags,
		"activation_email": false,
	}
	if script != "" {
		payload["user_data"] = base64.StdEncoding.EncodeToString([]byte(script))
	}
	// 重建沿用旧实例的 SSH 密码：Vultr 重建默认重新生成密码，
	// 沿用则 SSH 凭证不变（旧密码已加密保存在本地）
	if oldPw := d.Store.GetPassword(oldID); oldPw != "" {
		payload["default_password"] = oldPw
	}
	// IPv6 重建保留：上游 features 含 "ipv6" 时回传 enable_ipv6，避免重建后丢 IPv6
	if slices.Contains(old.Features, "ipv6") {
		payload["enable_ipv6"] = true
	}
	for k, v := range overrides {
		payload[k] = v
	}

	m.step(t, "以相同配置创建新实例", "running", "")
	createdRaw, err := client.CreateInstance(payload)
	if err != nil {
		m.failRebuild(t, err)
		return
	}
	created := vultr.NormalizeMap(createdRaw)
	m.step(t, "以相同配置创建新实例", "ok", created.ID)
	// 响应回显了密码用它；没回显则沿用旧密码——绝不能丢
	password := created.DefaultPassword
	if password == "" {
		if oldPw := d.Store.GetPassword(oldID); oldPw != "" {
			password = oldPw
		}
	}
	if password != "" {
		d.Store.SetPassword(created.ID, password)
	}
	d.Store.SetPassword(oldID, "")
	if script != "" {
		d.Store.SetScript(created.ID, script)
	}

	final, err := m.waitReady(client, created.ID, t)
	if err != nil {
		m.failRebuild(t, err)
		return
	}
	d.Store.MoveScript(oldID, created.ID)
	d.Store.MoveSelfHeal(oldID, created.ID)
	d.Store.MoveDDNS(oldID, created.ID)
	// 从缓存移除旧实例，避免残留
	if cache := d.Store.GetCache(t.KeyID); cache != nil {
		var list []store.Instance
		for _, x := range cache.Instances {
			if x.ID != oldID {
				list = append(list, x)
			}
		}
		d.Store.SetCache(t.KeyID, list)
	}
	// 重建换 IP：DDNS 记录立即同步（不等监测周期）
	if d.SyncDDNS != nil {
		d.SyncDDNS(created.ID)
	}
	m.finishCreate(t, client, final)
}

func (m *Manager) failRebuild(t *Task, err error) {
	t.setFinal("failed", err.Error(), "", "", "")
	m.deps.Store.AddEvent("rebuild", "error",
		fmt.Sprintf("%s 失败：%s", t.Label, err.Error()))
}

// NewCreateTask 创建一个「创建实例」任务并启动。
func (m *Manager) NewCreateTask(keyID, label string, payload map[string]any, saveScript bool) *Task {
	t := m.newTask(keyID, label)
	m.pendingStep(t, "提交创建请求")
	if ud, ok := payload["user_data"].(string); ok && ud != "" {
		m.pendingStep(t, "注入开机脚本")
	}
	m.pendingStep(t, "等待实例就绪")
	m.RunCreate(t, payload, saveScript)
	return t
}

// NewRebuildTask 创建一个「删机重建」任务并启动。
func (m *Manager) NewRebuildTask(keyID, label, oldID string, overrides map[string]any) *Task {
	t := m.newTask(keyID, label)
	for _, l := range []string{"删除旧实例", "以相同配置创建新实例", "等待实例就绪"} {
		m.pendingStep(t, l)
	}
	m.RunRebuild(t, oldID, overrides)
	return t
}

// NewRecreateTask 创建一个「外部删除后自动重建」任务并启动：
// 旧实例已不在 Vultr（被外部删除），用本地保存的配置原样重建一个新实例，
// 开机脚本 / 自愈配置 / DDNS 配置全部迁移到新实例。绝不能再删旧实例（已不存在）。
func (m *Manager) NewRecreateTask(keyID, label, oldID string) *Task {
	t := m.newTask(keyID, label)
	for _, l := range []string{"以保存配置重建实例", "等待实例就绪"} {
		m.pendingStep(t, l)
	}
	m.RunRecreate(t, oldID)
	return t
}

// buildRecreatePayload 从缓存实例 + 保存的开机脚本还原创建参数（一模一样重建）。
func buildRecreatePayload(old vultr.Instance, script string) map[string]any {
	payload := map[string]any{
		"region":           old.Region,
		"plan":             old.Plan,
		"os_id":            old.OsID,
		"label":            old.Label,
		"hostname":         old.Hostname,
		"tags":             old.Tags,
		"activation_email": false,
	}
	if script != "" {
		payload["user_data"] = base64.StdEncoding.EncodeToString([]byte(script))
	}
	// IPv6 重建保留：上游 features 含 "ipv6" 时回传 enable_ipv6，避免重建后丢 IPv6
	if slices.Contains(old.Features, "ipv6") {
		payload["enable_ipv6"] = true
	}
	return payload
}

func (m *Manager) RunRecreate(t *Task, oldID string) {
	go m.runRecreate(t, oldID)
}

func (m *Manager) runRecreate(t *Task, oldID string) {
	d := m.deps
	client := d.NewClient(t.KeyID)

	var old vultr.Instance
	cache := d.Store.GetCache(t.KeyID)
	found := false
	if cache != nil {
		for _, x := range cache.Instances {
			if x.ID == oldID {
				old = storeToVultr(x)
				found = true
				break
			}
		}
	}
	if !found {
		m.failRecreate(t, fmt.Errorf("本地缓存里没有实例 %s，无法还原配置", oldID))
		return
	}
	script := d.Store.GetScript(oldID)
	// 重建沿用旧实例的 SSH 密码（Vultr 重建默认重新生成，沿用则 SSH 凭证不变）
	oldPw := d.Store.GetPassword(oldID)

	m.step(t, "以保存配置重建实例", "running", "")
	payload := buildRecreatePayload(old, script)
	if oldPw != "" {
		payload["default_password"] = oldPw
	}
	createdRaw, err := client.CreateInstance(payload)
	if err != nil {
		m.failRecreate(t, err)
		return
	}
	created := vultr.NormalizeMap(createdRaw)
	m.step(t, "以保存配置重建实例", "ok", created.ID)
	// 响应回显了密码用它；没回显（部分 API 行为）则沿用旧密码——绝不能丢
	password := created.DefaultPassword
	if password == "" {
		password = oldPw
	}
	if password != "" {
		d.Store.SetPassword(created.ID, password)
	}
	d.Store.SetPassword(oldID, "") // 旧实例已不存在，清掉残留密码记录

	final, err := m.waitReady(client, created.ID, t)
	if err != nil {
		m.failRecreate(t, err)
		return
	}
	d.Store.MoveScript(oldID, created.ID)
	d.Store.MoveSelfHeal(oldID, created.ID)
	d.Store.MoveDDNS(oldID, created.ID)
	// 从缓存移除旧实例、加入新实例
	if cache := d.Store.GetCache(t.KeyID); cache != nil {
		var list []store.Instance
		for _, x := range cache.Instances {
			if x.ID != oldID {
				list = append(list, x)
			}
		}
		public := vultr.PublicInstance(final, t.KeyID, "", d.SSHPort, d.Store.GetPassword(created.ID) != "")
		list = append([]store.Instance{public}, list...)
		d.Store.SetCache(t.KeyID, list)
	}
	// 重建换 IP：DDNS 记录立即同步（不等监测周期）
	if d.SyncDDNS != nil {
		d.SyncDDNS(created.ID)
	}
	m.finishCreate(t, client, final)
}

func (m *Manager) failRecreate(t *Task, err error) {
	t.setFinal("failed", err.Error(), "", "", "")
	m.deps.Store.AddEvent("recreate", "error",
		fmt.Sprintf("%s 失败：%s", t.Label, err.Error()))
}

// storeToVultr 把缓存实例转成 vultr 实例（重建时读配置用）。
func storeToVultr(x store.Instance) vultr.Instance {
	return vultr.Instance{
		ID: x.ID, Label: x.Label, Hostname: x.Hostname, Status: x.Status,
		PowerStatus: x.PowerStatus, ServerStatus: x.ServerStatus, Region: x.Region,
		Plan: x.Plan, OS: x.OS, OsID: x.OsID, MainIP: x.MainIP, V4: x.V4, V6: x.V6,
		VcpuCount: x.VcpuCount, Ram: x.Ram, Disk: x.Disk, Tags: x.Tags,
		DateCreated: x.DateCreated, Features: x.Features,
	}
}
