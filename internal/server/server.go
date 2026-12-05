// Package server 是 HTTP 入口：路由、鉴权中间件、各业务 handler、静态资源。
//
// 安全约定：
//   - 每个路由显式声明是否需要登录与所需权限，默认拒绝
//   - resolveInstance 只查当前用户自己的实例缓存，防越权（IDOR）
//   - 上游 Vultr 的 401 不当「面板会话过期」，统一按 400 返回，避免误踢下线
//   - 请求体限 1MB；错误响应只给简短信息，不泄露堆栈/SQL/内部路径
package server

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"vultr-panel/internal/cf"
	"vultr-panel/internal/monitor"
	"vultr-panel/internal/probe"
	"vultr-panel/internal/store"
	"vultr-panel/internal/task"
	"vultr-panel/internal/vultr"
)

// Config 是面板运行配置（来自环境变量）。
type Config struct {
	Bind          string
	Port          int
	StatePath     string
	SecretPath    string
	Secret        string // VULTR_PANEL_SECRET_KEY
	SSHPort       int
	APIBase       string
	MonitorTickMs int
	SelfHealProbe string // PANEL_SELF_HEAL_PROBE（空 = probe.DefaultBlockCheckAPI）
}

const (
	sessionCookie = "vp_session"
	sessionTTL    = 12 * time.Hour
	maxBodyBytes  = 1 << 20 // 1MB
)

// Server 聚合所有依赖。
type Server struct {
	cfg     Config
	store   *store.Store
	tasks   *task.Manager
	monitor *monitor.Monitor
}

func New(cfg Config, st *store.Store) (*Server, error) {
	s := &Server{cfg: cfg, store: st}
	// 探测接口默认走国内 ipcheck API；PANEL_SELF_HEAL_PROBE 可覆盖
	selfHealProbe := cfg.SelfHealProbe
	if selfHealProbe == "" {
		selfHealProbe = probe.DefaultBlockCheckAPI
	}
	s.monitor = monitor.New(monitor.Deps{
		Store:             st,
		NewClient:         s.newClient,
		GetInstance:       s.getInstanceLive,
		ListInstancesLive: s.listInstancesLive,
		RebuildInstance:   s.rebuildInstance,
		RecreateInstance:  s.recreateInstance,

		SelfHealProbe: selfHealProbe,
		MonthlyBurn:   s.monthlyBurn,
		APIBase:       s.cfg.APIBase,
	})
	s.tasks = task.NewManager(task.Deps{
		Store:     st,
		NewClient: s.newClient,
		SSHPort:   cfg.SSHPort,
		SyncDDNS:  s.monitor.SyncDDNSFor,
	})
	return s, nil
}

// StartMonitor 启动后台监测循环（PANEL_MONITOR=0 时不调用）。
func (s *Server) StartMonitor(tickMs, guardMs int) {
	s.monitor.Start(tickMs, guardMs)
}

func (s *Server) newClient(keyID string) *vultr.Client {
	token, err := s.store.KeyToken(keyID)
	if err != nil {
		// 账号已作废 / Key 不存在：返回带默认 http.Client 的空 Token 客户端，
		// 请求会 401 失败而不是 nil 指针崩溃
		return vultr.New("", s.cfg.APIBase)
	}
	return vultr.New(token, s.cfg.APIBase)
}

func (s *Server) getInstanceLive(keyID, instanceID string) *vultr.Instance {
	raw, err := s.newClient(keyID).GetInstance(instanceID)
	if err != nil {
		if c := s.store.GetCache(keyID); c != nil {
			for _, x := range c.Instances {
				if x.ID == instanceID {
					return &vultr.Instance{
						ID: x.ID, Label: x.Label, Hostname: x.Hostname,
						Status: x.Status, PowerStatus: x.PowerStatus,
						Region: x.Region, Plan: x.Plan, OsID: x.OsID,
						MainIP: x.MainIP, V4: x.V4, V6: x.V6, Tags: x.Tags,
					}
				}
			}
		}
		return nil
	}
	inst := vultr.NormalizeMap(raw)
	return &inst
}

func (s *Server) listInstancesLive(keyID string) ([]vultr.Instance, error) {
	raw, err := s.newClient(keyID).ListInstances()
	if err != nil {
		return nil, err
	}
	out := make([]vultr.Instance, 0, len(raw))
	for _, m := range raw {
		out = append(out, vultr.NormalizeMap(m))
	}
	return out, nil
}

func (s *Server) rebuildInstance(keyID, instanceID, reason string) string {
	t := s.tasks.NewRebuildTask(keyID, reason+" "+instanceID, instanceID, nil)
	return t.ID
}

// recreateInstance 用保存的配置重建被外部删除的实例（旧实例已不在 Vultr）。
func (s *Server) recreateInstance(keyID, instanceID, reason string) string {
	c := s.store.GetCache(keyID)
	label := instanceID
	if c != nil {
		for _, x := range c.Instances {
			if x.ID == instanceID && x.Label != "" {
				label = x.Label
				break
			}
		}
	}
	t := s.tasks.NewRecreateTask(keyID, reason+" "+label, instanceID)
	return t.ID
}

func (s *Server) createOnAccount(keyID string, payload map[string]any, label string) string {
	t := s.tasks.NewCreateTask(keyID, label, payload, false)
	return t.ID
}

// ---------- HTTP 基础 ----------

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func failErr(w http.ResponseWriter, err error) {
	code := 400
	var ve *vultr.VultrError
	if errors.As(err, &ve) {
		code = 400 // 上游 Vultr 的 401/403 不能当「面板会话过期」，统一 400
	} else if e, ok := err.(*httpError); ok {
		code = e.code
	}
	fail(w, code, err.Error())
}

// httpError 携带状态码的内部错误。
type httpError struct {
	code int
	msg  string
}

func (e *httpError) Error() string { return e.msg }

func badRequest(msg string) error { return &httpError{code: 400, msg: msg} }
func notFound(msg string) error   { return &httpError{code: 404, msg: msg} }

// readBody 解析 JSON 请求体（限 1MB）。
func readBody(r *http.Request) (map[string]any, error) {
	if r.Method == http.MethodGet || r.Method == http.MethodDelete {
		return map[string]any{}, nil
	}
	r.Body = http.MaxBytesReader(nil, r.Body, maxBodyBytes)
	var body map[string]any
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&body); err != nil {
		return nil, badRequest("JSON 格式错误")
	}
	if body == nil {
		body = map[string]any{}
	}
	return body, nil
}

func parseCookies(r *http.Request) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(r.Header.Get("Cookie"), ";") {
		i := strings.IndexByte(part, '=')
		if i > 0 {
			out[strings.TrimSpace(part[:i])] = strings.TrimSpace(part[i+1:])
		}
	}
	return out
}

// userFromRequest 从 cookie 解析会话；perm 非空时还需该权限。
// perm="" 仅要求登录（Node 版语义：null=公开，”=需登录，其余=需该权限）。
func (s *Server) userFromRequest(r *http.Request, perm string) (map[string]any, error) {
	token := parseCookies(r)[sessionCookie]
	user := s.store.VerifySession(token)
	if user == nil {
		return nil, &httpError{code: 401, msg: "未登录或登录已过期"}
	}
	if perm != "" {
		perms, _ := user["perms"].([]string)
		for _, p := range perms {
			if p == perm {
				return user, nil
			}
		}
		return nil, &httpError{code: 403, msg: "缺少 " + perm + " 权限"}
	}
	return user, nil
}

// authPublic 无需登录（仅 login/logout）。
func (s *Server) authPublic(h http.HandlerFunc) http.HandlerFunc {
	return h
}

// auth 需登录；perm 非空时还需该权限。
func (s *Server) auth(perm string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, err := s.userFromRequest(r, perm)
		if err != nil {
			failErr(w, err)
			return
		}
		h(w, r.WithContext(withUser(r.Context(), user)))
	}
}

// ---------- 实例工具 ----------

// resolveInstance 从当前用户的缓存里定位实例，顺便拿到它归属的 API Key。
// 这样用户不能拿自己的身份去操作别人的实例。
// 用 FindInstance 按 key 查找单实例拷贝，避免 GetCache 把该用户所有账号的
// 实例列表整体深拷贝（每次开关机请求都要走这条路径）。
func (s *Server) resolveInstance(user map[string]any, instanceID string) (keyID string, inst *store.Instance, err error) {
	uid := userIDOf(user)
	for _, k := range s.store.KeysForUser(uid) {
		if inst := s.store.FindInstance(k.ID, instanceID); inst != nil {
			return k.ID, inst, nil
		}
	}
	return "", nil, notFound("实例不在缓存中，请先点击「刷新」。若为刚创建的实例，请等待任务完成")
}

// publicInstanceForList 构造 API 响应里的实例对象（绝不含明文密码）。
func (s *Server) publicInstanceForList(inst *store.Instance, keyID, keyLabel string, sshPort int) map[string]any {
	return map[string]any{
		"id":              inst.ID,
		"label":           inst.Label,
		"hostname":        inst.Hostname,
		"status":          inst.Status,
		"powerStatus":     inst.PowerStatus,
		"serverStatus":    inst.ServerStatus,
		"region":          inst.Region,
		"plan":            inst.Plan,
		"os":              inst.OS,
		"osId":            inst.OsID,
		"mainIp":          inst.MainIP,
		"v4":              inst.V4,
		"v6":              inst.V6,
		"vcpuCount":       inst.VcpuCount,
		"ram":             inst.Ram,
		"disk":            inst.Disk,
		"tags":            inst.Tags,
		"dateCreated":     inst.DateCreated,
		"firewallGroupId": inst.FirewallGroupID,
		"features":        inst.Features,
		"keyId":           keyID,
		"keyLabel":        keyLabel,
		"sshCommand":      inst.SSHCommand,
		"hasPassword":     inst.HasPassword,
	}
}

// ---------- 选项缓存 ----------

func (s *Server) loadOptions(force bool) (*store.Options, error) {
	if !force {
		if c := s.store.GetOptions(); c != nil && time.Now().UnixMilli()-c.FetchedAt < 3600_000 {
			return c, nil
		}
	}
	keys := s.store.ListKeys("")
	if len(keys) == 0 {
		return nil, badRequest("尚未添加任何 Vultr API Key")
	}
	client := s.newClient(keys[0].ID)

	// 多接口并行拉取（Node 版 Promise.all）；regions/plans/os 任一失败即报错
	var mu sync.Mutex
	var wg sync.WaitGroup
	var regions, plans, os, sshKeys, startupScripts []map[string]any
	fetch := func(dst *[]map[string]any, fn func() ([]map[string]any, error), failFast bool) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			items, err := fn()
			mu.Lock()
			if err != nil && failFast {
				*dst = nil
			} else {
				*dst = items
			}
			mu.Unlock()
		}()
	}
	fetch(&regions, client.ListRegions, true)
	fetch(&plans, client.ListPlans, true)
	fetch(&os, client.ListOS, true)
	fetch(&sshKeys, client.ListSSHKeys, false) // 容错：失败为空
	fetch(&startupScripts, client.ListStartupScripts, false)
	wg.Wait()
	mu.Lock()
	regionsErr := regions == nil
	plansErr := plans == nil
	osErr := os == nil
	mu.Unlock()
	if regionsErr || plansErr || osErr {
		return nil, badRequest("拉取下拉选项失败（地区/套餐/镜像），请稍后重试")
	}

	out := &store.Options{
		Regions:        make([]store.RegionOption, 0, len(regions)),
		Plans:          make([]store.PlanOption, 0, len(plans)),
		OS:             make([]store.OSOption, 0, len(os)),
		SSHKeys:        make([]store.SSHKeyOption, 0, len(sshKeys)),
		StartupScripts: make([]store.StartupScriptOption, 0, len(startupScripts)),
	}
	for _, r := range regions {
		out.Regions = append(out.Regions, store.RegionOption{
			ID: str(r["id"]), City: str(r["city"]), Country: str(r["country"]), Continent: str(r["continent"]),
		})
	}
	for _, p := range plans {
		locs := []string{}
		if l, ok := p["locations"].([]any); ok {
			for _, item := range l {
				if ls, ok := item.(string); ok {
					locs = append(locs, ls)
				}
			}
		}
		price := num(p["monthly_cost"])
		if price == 0 {
			price = num(p["price"])
		}
		out.Plans = append(out.Plans, store.PlanOption{
			ID: str(p["id"]), Type: str(p["type"]), Vcpu: int(num(p["vcpu_count"])),
			Ram: int(num(p["ram"])), Disk: int(num(p["disk"])), Bandwidth: int(num(p["bandwidth"])),
			Price: price, Locations: locs,
		})
	}
	for _, o := range os {
		out.OS = append(out.OS, store.OSOption{
			ID: fmt.Sprintf("%d", numOr(o["id"])), Name: str(o["name"]), Family: str(o["family"]), Arch: str(o["arch"]),
		})
	}
	for _, k := range sshKeys {
		out.SSHKeys = append(out.SSHKeys, store.SSHKeyOption{ID: str(k["id"]), Name: str(k["name"])})
	}
	for _, st := range startupScripts {
		out.StartupScripts = append(out.StartupScripts, store.StartupScriptOption{ID: str(st["id"]), Name: str(st["name"])})
	}
	s.store.SetOptions(out)
	return out, nil
}

// monthlyBurn 估算账号当前实例的预估月费（赠金消耗自估用）。
// 只用缓存实例 + 已缓存的套餐价格，不额外打 API。
func (s *Server) monthlyBurn(keyID string) float64 {
	cache := s.store.GetCache(keyID)
	if cache == nil {
		return 0
	}
	opts, err := s.loadOptions(false)
	if err != nil || opts == nil {
		return 0
	}
	price := make(map[string]float64, len(opts.Plans))
	for _, p := range opts.Plans {
		price[p.ID] = p.Price
	}
	total := 0.0
	for _, inst := range cache.Instances {
		total += price[inst.Plan]
	}
	return total
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func num(v any) float64 {
	if n, ok := v.(float64); ok {
		return n
	}
	return 0
}

// ---------- 路由 ----------

func (s *Server) Router() http.Handler {
	mux := http.NewServeMux()

	// ---- 认证（公开路由）----
	mux.HandleFunc("POST /api/auth/login", s.authPublic(s.handleLogin))
	mux.HandleFunc("POST /api/auth/logout", s.authPublic(s.handleLogout))
	mux.HandleFunc("GET /api/auth/me", s.auth("", s.handleMe))
	mux.HandleFunc("PUT /api/auth/password", s.auth("", s.handlePassword))

	// ---- 账号（API Key）----
	mux.HandleFunc("GET /api/account/tokens", s.auth("", s.handleListKeys))
	mux.HandleFunc("POST /api/account/tokens", s.auth("", s.handleAddKey))
	mux.HandleFunc("DELETE /api/account/tokens/{keyId}", s.auth("", s.handleDeleteKey))
	mux.HandleFunc("PATCH /api/account/tokens/{keyId}", s.auth("", s.handleUpdateKey))
	mux.HandleFunc("PUT /api/account/tokens/{keyId}/replacement", s.auth("create", s.handleSetReplacement))
	mux.HandleFunc("POST /api/account/tokens/{keyId}/replace", s.auth("create", s.handleReplaceNow))
	mux.HandleFunc("GET /api/account/health", s.auth("", s.handleAccountHealth))
	mux.HandleFunc("POST /api/account/tokens/{keyId}/check", s.auth("", s.handleCheckKey))
	mux.HandleFunc("GET /api/account/options", s.auth("", s.handleOptions))
	mux.HandleFunc("POST /api/account/options/refresh", s.auth("", s.handleOptionsRefresh))

	// ---- 实例列表 / 刷新 / 状态 ----
	mux.HandleFunc("GET /api/instances", s.auth("view", s.handleListInstances))
	mux.HandleFunc("POST /api/instances/refresh", s.auth("view", s.handleRefreshInstances))
	mux.HandleFunc("GET /api/instances/{id}/status", s.auth("view", s.handleInstanceStatus))
	mux.HandleFunc("POST /api/instances/{id}/start", s.auth("power", s.handlePower("start", "开机")))
	mux.HandleFunc("POST /api/instances/{id}/halt", s.auth("power", s.handlePower("halt", "关机")))
	mux.HandleFunc("POST /api/instances/{id}/reboot", s.auth("power", s.handlePower("reboot", "重启")))
	mux.HandleFunc("DELETE /api/instances/{id}", s.auth("create", s.handleDeleteInstance))
	mux.HandleFunc("GET /api/instances/{id}/script", s.auth("script", s.handleGetScript))
	mux.HandleFunc("PUT /api/instances/{id}/script", s.auth("script", s.handlePutScript))
	mux.HandleFunc("GET /api/instances/{id}/password", s.auth("script", s.handleGetPassword))
	mux.HandleFunc("POST /api/account/instances", s.auth("create", s.handleCreateInstance))
	mux.HandleFunc("POST /api/instances/{id}/rebuild", s.auth("create", s.handleRebuild))

	// ---- 任务 ----
	mux.HandleFunc("GET /api/tasks", s.auth("view", s.handleListTasks))
	mux.HandleFunc("GET /api/tasks/{id}", s.auth("view", s.handleGetTask))

	// ---- 被墙自愈 ----
	mux.HandleFunc("GET /api/self-heal", s.auth("view", s.handleListSelfHeal))
	mux.HandleFunc("GET /api/instances/{id}/self-heal", s.auth("view", s.handleGetSelfHeal))
	mux.HandleFunc("PUT /api/instances/{id}/self-heal", s.auth("create", s.handlePutSelfHeal))
	mux.HandleFunc("DELETE /api/instances/{id}/self-heal", s.auth("create", s.handleDeleteSelfHeal))
	mux.HandleFunc("POST /api/instances/{id}/self-heal/check", s.auth("create", s.handleCheckSelfHeal))

	// ---- DDNS ----
	mux.HandleFunc("GET /api/instances/{id}/ddns", s.auth("view", s.handleGetDDNS))
	mux.HandleFunc("PUT /api/instances/{id}/ddns", s.auth("create", s.handlePutDDNS))
	mux.HandleFunc("DELETE /api/instances/{id}/ddns", s.auth("create", s.handleDeleteDDNS))
	mux.HandleFunc("POST /api/instances/{id}/ddns/sync", s.auth("create", s.handleSyncDDNS))

	// ---- Telegram 通知 ----
	mux.HandleFunc("GET /api/tg", s.auth("admin", s.handleGetTG))
	mux.HandleFunc("PUT /api/tg", s.auth("admin", s.handlePutTG))

	// ---- Cloudflare（DDNS 凭证）----
	mux.HandleFunc("GET /api/cf", s.auth("", s.handleGetCF))
	mux.HandleFunc("PUT /api/cf", s.auth("", s.handlePutCF))
	mux.HandleFunc("GET /api/cf/zones", s.auth("", s.handleCFZones))

	// ---- 账号组 ----

	// ---- 事件 / 用户 / 权限组 ----
	mux.HandleFunc("GET /api/events", s.auth("view", s.handleEvents))
	mux.HandleFunc("GET /api/users", s.auth("admin", s.handleListUsers))
	mux.HandleFunc("GET /api/groups", s.auth("admin", s.handleListPermGroups))
	mux.HandleFunc("POST /api/users", s.auth("admin", s.handleCreateUser))
	mux.HandleFunc("PATCH /api/users/{id}", s.auth("admin", s.handleUpdateUser))
	mux.HandleFunc("DELETE /api/users/{id}", s.auth("admin", s.handleDeleteUser))

	mux.HandleFunc("/", s.handleStatic)
	return mux
}

// ---------- 认证 handlers ----------

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r)
	if err != nil {
		failErr(w, err)
		return
	}
	user := s.store.Authenticate(str(body["username"]), str(body["password"]))
	if user == nil {
		fail(w, 401, "用户名或密码错误")
		return
	}
	token := s.store.SignSession(map[string]any{"uid": userIDOf(user), "exp": time.Now().Add(sessionTTL).UnixMilli()})
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/",
		HttpOnly: true, Secure: false, SameSite: http.SameSiteLaxMode,
		MaxAge: int(sessionTTL.Seconds()),
	})
	writeJSON(w, 200, user)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: "", Path: "/",
		HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: -1,
	})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	writeJSON(w, 200, user)
}

func (s *Server) handlePassword(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r)
	if err != nil {
		failErr(w, err)
		return
	}
	newPassword := str(body["newPassword"])
	if newPassword == "" || len(newPassword) < 6 {
		fail(w, 400, "新密码至少 6 位")
		return
	}
	user := userFromCtx(r.Context())
	if !s.store.ChangePassword(userIDOf(user), str(body["oldPassword"]), newPassword) {
		fail(w, 400, "原密码不正确")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---------- 账号 handlers ----------

func (s *Server) handleListKeys(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	keys := s.store.ListKeys(userIDOf(user))
	// 只回投影字段：绝不把 AES-GCM 密文（iv/tag/data）交给前端
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		out = append(out, map[string]any{
			"id": k.ID, "ownerId": k.OwnerID, "label": k.Label,
			"tail": k.Tail, "createdAt": k.CreatedAt,
			"promoExpireAt": k.PromoExpireAt,
			"promoTotal":    k.PromoTotal, "promoSpent": k.PromoSpent,
			"hasReplacement": k.ReplacementEnc.IV != "",
			"invalidated":    k.Invalidated,
			"pendingReplace": k.PendingReplace,
		})
	}
	writeJSON(w, 200, out)
}

// userIDOf 安全取用户 ID（nil/缺失时返回空串，调用方需自行拒绝）。
func userIDOf(user map[string]any) string {
	if user == nil {
		return ""
	}
	uid, _ := user["id"].(string)
	return uid
}

func (s *Server) handleAddKey(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r)
	if err != nil {
		failErr(w, err)
		return
	}
	user := userFromCtx(r.Context())
	var promoExpireAt int64
	if v, ok := body["promoExpireAt"]; ok {
		switch n := v.(type) {
		case float64:
			promoExpireAt = int64(n)
		case string:
			if ms, err := strconv.ParseInt(n, 10, 64); err == nil {
				promoExpireAt = ms
			}
		}
	}
	var promoTotal float64
	if v, ok := body["promoTotal"]; ok {
		switch n := v.(type) {
		case float64:
			promoTotal = n
		case string:
			if f, err := strconv.ParseFloat(n, 64); err == nil {
				promoTotal = f
			}
		}
	}
	k, err := s.store.AddKey(userIDOf(user), str(body["label"]), str(body["apiKey"]), promoExpireAt, promoTotal)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, 201, k)
}

// handleUpdateKey 更新账号名称 / 赠金过期时间（添加时没填或赠金活动续期时用）。
func (s *Server) handleUpdateKey(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	keyID := r.PathValue("keyId")
	found := false
	for _, k := range s.store.ListKeys(userIDOf(user)) {
		if k.ID == keyID {
			found = true
			break
		}
	}
	if !found {
		fail(w, 404, "账号不存在")
		return
	}
	body, err := readBody(r)
	if err != nil {
		failErr(w, err)
		return
	}
	k, err := s.store.UpdateKey(keyID, body)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, 200, k)
}

func (s *Server) handleDeleteKey(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	keyID := r.PathValue("keyId")
	found := false
	for _, k := range s.store.ListKeys(userIDOf(user)) {
		if k.ID == keyID {
			found = true
			break
		}
	}
	if !found {
		fail(w, 404, "账号不存在")
		return
	}
	if err := s.store.DeleteKey(keyID); err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleAccountHealth(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	keys := s.store.ListKeys(userIDOf(user))
	out := make([]map[string]any, 0, len(keys))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, k := range keys {
		wg.Add(1)
		go func(k store.Key) {
			defer wg.Done()
			st := s.monitor.AccountStatus(k.ID)
			st["label"] = k.Label
			st["tail"] = k.Tail
			mu.Lock()
			out = append(out, st)
			mu.Unlock()
		}(k)
	}
	wg.Wait()
	writeJSON(w, 200, out)
}

func (s *Server) handleCheckKey(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	keyID := r.PathValue("keyId")
	found := false
	for _, k := range s.store.ListKeys(userIDOf(user)) {
		if k.ID == keyID {
			found = true
			break
		}
	}
	if !found {
		fail(w, 404, "账号不存在")
		return
	}
	st := s.monitor.AccountStatus(keyID)
	for _, k := range s.store.ListKeys(userIDOf(user)) {
		if k.ID == keyID {
			st["label"] = k.Label
			st["tail"] = k.Tail
			break
		}
	}
	writeJSON(w, 200, st)
}

func (s *Server) handleOptions(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("force") == "1"
	opts, err := s.loadOptions(force)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, 200, opts)
}

func (s *Server) handleOptionsRefresh(w http.ResponseWriter, r *http.Request) {
	opts, err := s.loadOptions(true)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, 200, opts)
}

// ---------- 实例 handlers ----------

func (s *Server) handleListInstances(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	var out []map[string]any
	minCached := int64(0)
	for _, k := range s.store.KeysForUser(userIDOf(user)) {
		c := s.store.GetCache(k.ID)
		if c == nil {
			continue
		}
		for _, inst := range c.Instances {
			public := s.publicInstanceForList(&inst, k.ID, k.Label, s.cfg.SSHPort)
			public["stale"] = c.Stale
			public["cachedAt"] = c.FetchedAt
			out = append(out, public)
			if minCached == 0 || c.FetchedAt < minCached {
				minCached = c.FetchedAt
			}
		}
	}
	if out == nil {
		out = []map[string]any{}
	}
	writeJSON(w, 200, map[string]any{"instances": out, "cachedAt": minCached})
}

func (s *Server) handleRefreshInstances(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	body, _ := readBody(r)
	keys := s.store.ListKeys(userIDOf(user))
	if keyID := str(body["keyId"]); keyID != "" {
		var filtered []store.Key
		for _, k := range keys {
			if k.ID == keyID {
				filtered = append(filtered, k)
			}
		}
		keys = filtered
	}
	type result struct {
		KeyID  string `json:"keyId"`
		Label  string `json:"label"`
		OK     bool   `json:"ok"`
		Count  int    `json:"count,omitempty"`
		Error  string `json:"error,omitempty"`
		Cached bool   `json:"cached,omitempty"`
	}
	results := make([]result, 0, len(keys))
	type fetch struct {
		keyID  string
		label  string
		raw    []map[string]any
		err    error
		cached bool
	}
	// 并行拉取各账号实例（限并发 5，避免瞬间打满 Vultr API 限流），
	// 全部完成后 SetCaches 一次落盘（原来逐个 SetCache = N 次全量写盘）
	fetched := make([]fetch, len(keys))
	sem := make(chan struct{}, 5)
	var wg sync.WaitGroup
	for i, k := range keys {
		wg.Add(1)
		go func(i int, k store.Key) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			raw, err := s.newClient(k.ID).ListInstances()
			fetched[i] = fetch{keyID: k.ID, label: k.Label, raw: raw, err: err,
				cached: s.store.GetCache(k.ID) != nil}
		}(i, k)
	}
	wg.Wait()

	caches := map[string][]store.Instance{}
	for i, k := range keys {
		rs := result{KeyID: k.ID, Label: k.Label}
		if fetched[i].err != nil {
			rs.OK = false
			rs.Error = fetched[i].err.Error()
			// GetCache 返回副本，必须走 MarkStale 在锁内置位
			if fetched[i].cached {
				s.store.MarkStale(k.ID)
				rs.Cached = true
			}
		} else {
			list := make([]store.Instance, 0, len(fetched[i].raw))
			// 自动为没有防火墙组的实例挂「允许全部」防火墙
			fwClient := s.newClient(k.ID)
			fwGroupID, _ := fwClient.EnsureAllowAllFirewall()
			for _, m := range fetched[i].raw {
				inst := vultr.NormalizeMap(m)
				inst.DefaultPassword = "" // 缓存里绝不落明文密码
				// 实例没有防火墙组 → 自动开放全部端口（尽力而为，失败不阻塞刷新）
				if inst.FirewallGroupID == "" && fwGroupID != "" {
					_ = fwClient.PatchInstance(inst.ID, map[string]any{"firewall_group_id": fwGroupID})
					inst.FirewallGroupID = fwGroupID
				}
				list = append(list, store.Instance{
					ID: inst.ID, Label: inst.Label, Hostname: inst.Hostname,
					Status: inst.Status, PowerStatus: inst.PowerStatus, ServerStatus: inst.ServerStatus,
					Region: inst.Region, Plan: inst.Plan, OS: inst.OS, OsID: inst.OsID,
					MainIP: inst.MainIP, V4: inst.V4, V6: inst.V6, Tags: inst.Tags,
					DateCreated: inst.DateCreated, Features: inst.Features,
					FirewallGroupID: inst.FirewallGroupID,
				})
			}
			caches[k.ID] = list
			rs.OK = true
			rs.Count = len(list)
		}
		results = append(results, rs)
	}
	if len(caches) > 0 {
		s.store.SetCaches(caches)
	}
	writeJSON(w, 200, map[string]any{"results": results})
}

func (s *Server) handleInstanceStatus(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	keyID, inst, err := s.resolveInstance(user, r.PathValue("id"))
	if err != nil {
		failErr(w, err)
		return
	}
	raw, err := s.newClient(keyID).GetInstance(inst.ID)
	if err != nil {
		failErr(w, err)
		return
	}
	fresh := vultr.NormalizeMap(raw)
	s.store.UpdateCachedInstance(keyID, inst.ID, func(x *store.Instance) {
		x.DefaultPassword = ""
		x.Status = fresh.Status
		x.PowerStatus = fresh.PowerStatus
		x.MainIP = fresh.MainIP
		x.V4 = fresh.V4
		x.V6 = fresh.V6
		x.ServerStatus = fresh.ServerStatus
	})
	public := vultr.PublicInstance(fresh, keyID, "", s.cfg.SSHPort, s.store.GetPassword(inst.ID) != "")
	writeJSON(w, 200, public)
}

func (s *Server) handlePower(action, label string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := userFromCtx(r.Context())
		keyID, inst, err := s.resolveInstance(user, r.PathValue("id"))
		if err != nil {
			failErr(w, err)
			return
		}
		var opErr error
		switch action {
		case "start":
			opErr = s.newClient(keyID).Start(inst.ID)
		case "halt":
			opErr = s.newClient(keyID).Halt(inst.ID)
		case "reboot":
			opErr = s.newClient(keyID).Reboot(inst.ID)
		}
		if opErr != nil {
			failErr(w, opErr)
			return
		}
		s.store.MarkStale(keyID)
		writeJSON(w, 200, map[string]any{
			"ok": true, "message": fmtMessage(inst.Label, inst.ID) + "已" + label,
		})
	}
}

func fmtMessage(label, id string) string {
	if label != "" {
		return label + " "
	}
	return id + " "
}

func (s *Server) handleDeleteInstance(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	keyID, inst, err := s.resolveInstance(user, r.PathValue("id"))
	if err != nil {
		failErr(w, err)
		return
	}
	if err := s.newClient(keyID).DeleteInstance(inst.ID); err != nil {
		failErr(w, err)
		return
	}
	if c := s.store.GetCache(keyID); c != nil {
		var list []store.Instance
		for _, x := range c.Instances {
			if x.ID != inst.ID {
				list = append(list, x)
			}
		}
		s.store.SetCache(keyID, list)
	}
	// 只有面板删除才真正删除：清掉按实例存的全部配置，避免孤儿数据
	s.store.SetScript(inst.ID, "")
	s.store.SetPassword(inst.ID, "")
	s.store.DeleteDDNS(inst.ID)
	s.store.DeleteSelfHeal(inst.ID)
	writeJSON(w, 200, map[string]any{
		"ok": true, "message": fmtMessage(inst.Label, inst.ID) + "已删除，计费停止",
	})
}

// ensureShebang 确保开机脚本以 #!/bin/bash 开头，没有则自动补上。
func ensureShebang(script string) string {
	trimmed := strings.TrimLeft(script, "\r\n")
	if !strings.HasPrefix(trimmed, "#!") {
		return "#!/bin/bash\n" + script
	}
	return script
}

func (s *Server) handleGetScript(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	keyID, inst, err := s.resolveInstance(user, r.PathValue("id"))
	if err != nil {
		failErr(w, err)
		return
	}
	script := s.store.GetScript(inst.ID)
	if script == "" {
		// 本地无记录：回退到 Vultr API 读取已部署的 user_data
		// （非本面板创建的实例、或创建时未勾选「保存脚本」的场景）
		if ud, err := s.newClient(keyID).GetUserData(inst.ID); err == nil && ud != "" {
			script = ud
		}
	}
	writeJSON(w, 200, map[string]string{"script": script})
}

func (s *Server) handlePutScript(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	_, inst, err := s.resolveInstance(user, r.PathValue("id"))
	if err != nil {
		failErr(w, err)
		return
	}
	body, err := readBody(r)
	if err != nil {
		failErr(w, err)
		return
	}
	s.store.SetScript(inst.ID, ensureShebang(str(body["script"])))
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleGetPassword(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	_, inst, err := s.resolveInstance(user, r.PathValue("id"))
	if err != nil {
		failErr(w, err)
		return
	}
	password := s.store.GetPassword(inst.ID)
	note := ""
	if password == "" {
		note = "未保存初始密码（该实例可能不是通过本面板创建的）"
	}
	writeJSON(w, 200, map[string]string{"password": password, "note": note})
}

// ---------- 创建实例 ----------

func (s *Server) handleCreateInstance(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	body, err := readBody(r)
	if err != nil {
		failErr(w, err)
		return
	}
	keyID := str(body["keyId"])
	found := false
	for _, k := range s.store.ListKeys(userIDOf(user)) {
		if k.ID == keyID {
			found = true
			break
		}
	}
	if !found {
		fail(w, 400, "请选择有效的 Vultr 账号")
		return
	}
	if str(body["region"]) == "" || str(body["plan"]) == "" || numOr(body["os_id"]) == 0 {
		fail(w, 400, "地区 / 套餐 / 系统为必填")
		return
	}

	// 默认开放全部端口：自动获取「允许全部」防火墙组并挂到实例上
	client := s.newClient(keyID)
	fwGroupID, err := client.EnsureAllowAllFirewall()
	if err != nil {
		// 尽力而为：防火墙失败不阻塞创建（Vultr 默认仍只开 22）
		fwGroupID = ""
	}

	payload := map[string]any{
		"region":           str(body["region"]),
		"plan":             str(body["plan"]),
		"os_id":            numOr(body["os_id"]),
		"label":            strOr(body["label"], "vultr-panel"),
		"activation_email": false,
	}
	if fwGroupID != "" {
		payload["firewall_group_id"] = fwGroupID
	}
	if b := str(body["hostname"]); b != "" {
		payload["hostname"] = b
	}
	if pw := str(body["password"]); pw != "" {
		payload["default_password"] = pw
	}
	if ud := str(body["user_data"]); ud != "" {
		payload["user_data"] = base64.StdEncoding.EncodeToString([]byte(ensureShebang(ud)))
	}
	if tags, ok := body["tags"].([]any); ok && len(tags) > 0 {
		ts := make([]string, 0, len(tags))
		for _, item := range tags {
			if ks, ok := item.(string); ok {
				ts = append(ts, ks)
			}
		}
		if len(ts) > 0 {
			payload["tags"] = ts
		}
	}
	// IPv6 默认启用：只有显式传 enable_ipv6=false 才关闭
	enableIPv6 := true
	if b, ok := body["enable_ipv6"].(bool); ok && !b {
		enableIPv6 = false
	}
	if enableIPv6 {
		payload["enable_ipv6"] = true
	}
	if b := str(body["backups"]); b == "enabled" {
		payload["backups"] = "enabled"
	}
	if b, _ := body["ddos_protection"].(bool); b {
		payload["ddos_protection"] = true
	}
	if fid := str(body["firewall_group_id"]); fid != "" {
		payload["firewall_group_id"] = fid
	}

	saveScript := false
	if b, _ := body["saveScript"].(bool); b {
		saveScript = true
	}
	label := "创建 " + strOr(payload["label"], "vultr-panel")
	// 幂等：BeginCreate 原子地「查重 → 建任务 → 登记 requestId」，
	// 并发相同 requestId 的请求只创建一个任务，不重复开真机
	t, duplicate := s.tasks.BeginCreate(str(body["requestId"]), keyID, label, payload, saveScript)
	if duplicate {
		writeJSON(w, 200, map[string]any{"taskId": t.ID, "duplicate": true})
		return
	}
	writeJSON(w, 202, map[string]any{"taskId": t.ID})
}
func numOr(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case string:
		i, _ := strconv.Atoi(n)
		return i
	}
	return 0
}

func strOr(v any, fallback string) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return fallback
}

// ---------- 重建 ----------

func (s *Server) handleRebuild(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	keyID, inst, err := s.resolveInstance(user, r.PathValue("id"))
	if err != nil {
		failErr(w, err)
		return
	}
	label := "重建 "
	if inst.Label != "" {
		label += inst.Label
	} else {
		label += inst.ID
	}
	t := s.tasks.NewRebuildTask(keyID, label, inst.ID, nil)
	writeJSON(w, 202, map[string]string{"taskId": t.ID})
}

// ---------- 任务 handlers ----------

func (s *Server) handleListTasks(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.tasks.List())
}

func (s *Server) handleGetTask(w http.ResponseWriter, r *http.Request) {
	t := s.tasks.Get(r.PathValue("id"))
	if t == nil {
		fail(w, 404, "任务不存在")
		return
	}
	writeJSON(w, 200, t)
}

// ---------- 自愈 handlers ----------

func (s *Server) handleListSelfHeal(w http.ResponseWriter, r *http.Request) {
	// label 索引一次扫描所有账号缓存（原来每个自愈配置调 instanceLabel，
	// 复杂度 O(配置数×账号数×实例数)，配置多时列表接口平方级变慢）
	labelOf := map[string]string{}
	for _, k := range s.store.ListKeys("") {
		if c := s.store.GetCache(k.ID); c != nil {
			for _, x := range c.Instances {
				labelOf[x.ID] = x.Label
			}
		}
	}
	out := make([]map[string]any, 0)
	for _, c := range s.store.ListSelfHeal() {
		out = append(out, map[string]any{
			"instanceId": c.InstanceID, "keyId": c.KeyID, "enabled": c.Enabled,
			"port": c.Port, "intervalSec": c.IntervalSec, "failThreshold": c.FailThreshold,
			"maxRebuildPerDay": c.MaxRebuildPerDay,
			"failCount":        c.FailCount, "lastCheckAt": c.LastCheckAt, "lastStatus": c.LastStatus,
			"lastError": c.LastError, "lastActionAt": c.LastActionAt,
			"rebuildsToday": c.RebuildsToday, "rebuildDay": c.RebuildDay,
			"label": labelOf[c.InstanceID],
		})
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleGetSelfHeal(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	keyID, inst, err := s.resolveInstance(user, r.PathValue("id"))
	if err != nil {
		failErr(w, err)
		return
	}
	cfg := s.store.GetSelfHeal(inst.ID)
	if cfg == nil {
		cfg = &store.SelfHealConfig{
			InstanceID: inst.ID, KeyID: keyID, Enabled: false, Port: 22,
			IntervalSec: 300, FailThreshold: 3, MaxRebuildPerDay: 3,
			FailCount: 0, LastStatus: "未配置",
		}
	}
	cfg.KeyID = keyID
	writeJSON(w, 200, cfg)
}

func (s *Server) handlePutSelfHeal(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	keyID, inst, err := s.resolveInstance(user, r.PathValue("id"))
	if err != nil {
		failErr(w, err)
		return
	}
	body, err := readBody(r)
	if err != nil {
		failErr(w, err)
		return
	}
	patch := map[string]any{"keyId": keyID}
	for _, f := range []string{"enabled", "port", "intervalSec", "failThreshold", "maxRebuildPerDay"} {
		if v, ok := body[f]; ok {
			patch[f] = v
		}
	}
	// 数值钳制（端口/间隔/阈值/每日上限）在 store.mergeSelfHeal 内完成
	cfg, err := s.store.SetSelfHeal(inst.ID, patch)
	if err != nil {
		failErr(w, err)
		return
	}
	s.store.AddEvent("self-heal", "info", fmtMessage(inst.Label, inst.ID)+fmt.Sprintf("自愈配置已%s（端口 %d，阈值 %d 次，每日上限 %d 次）",
		boolZh(cfg.Enabled), cfg.Port, cfg.FailThreshold, cfg.MaxRebuildPerDay))
	writeJSON(w, 200, cfg)
}

func boolZh(b bool) string {
	if b {
		return "开启"
	}
	return "关闭"
}

func (s *Server) handleDeleteSelfHeal(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	_, inst, err := s.resolveInstance(user, r.PathValue("id"))
	if err != nil {
		failErr(w, err)
		return
	}
	s.store.DeleteSelfHeal(inst.ID)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleCheckSelfHeal(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	_, inst, err := s.resolveInstance(user, r.PathValue("id"))
	if err != nil {
		failErr(w, err)
		return
	}
	result, err := s.monitor.CheckInstanceNow(inst.ID)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"result": result, "config": s.store.GetSelfHeal(inst.ID)})
}

// ---------- DDNS handlers ----------

// handleGetDDNS 返回实例的 DDNS 配置（未配置时给默认空配置，前端直接渲染表单）。
func (s *Server) handleGetDDNS(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	_, inst, err := s.resolveInstance(user, r.PathValue("id"))
	if err != nil {
		failErr(w, err)
		return
	}
	cfg := s.store.GetDDNS(inst.ID)
	if cfg == nil {
		cfg = &store.DDNSConfig{InstanceID: inst.ID, TTL: 300}
	}
	writeJSON(w, 200, cfg)
}

// handlePutDDNS 保存 DDNS 配置（Cloudflare Zone ID + 主机名）。
func (s *Server) handlePutDDNS(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	_, inst, err := s.resolveInstance(user, r.PathValue("id"))
	if err != nil {
		failErr(w, err)
		return
	}
	body, err := readBody(r)
	if err != nil {
		failErr(w, err)
		return
	}
	if str(body["hostname"]) == "" {
		fail(w, 400, "主机名必填（Zone ID 留空则用全局默认 Zone）")
		return
	}
	enabled := true
	if v, ok := body["enabled"].(bool); ok {
		enabled = v
	}
	patch := map[string]any{
		"enabled":  enabled,
		"hostname": str(body["hostname"]),
	}
	// zoneId / zoneName 传了才覆盖（留空 = 清除实例 Zone，回退全局默认）
	if _, ok := body["zoneId"]; ok {
		patch["zoneId"] = str(body["zoneId"])
	}
	if _, ok := body["zoneName"]; ok {
		patch["zoneName"] = str(body["zoneName"])
	}
	if v, ok := body["ttl"].(float64); ok && v > 0 {
		patch["ttl"] = v
	}
	if v, ok := body["proxied"].(bool); ok {
		patch["proxied"] = v
	}
	cfg, err := s.store.SetDDNS(inst.ID, patch)
	if err != nil {
		failErr(w, err)
		return
	}
	s.store.AddEvent("ddns", "info", fmtMessage(inst.Label, inst.ID)+fmt.Sprintf(
		"DDNS 配置已%s（%s.%s → 实例 IP）", boolZh(cfg.Enabled), cfg.Hostname, cfg.ZoneName))
	writeJSON(w, 200, cfg)
}

// handleDeleteDDNS 删除 DDNS 配置（DNS 记录本身保留在 Cloudflare）。
func (s *Server) handleDeleteDDNS(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	_, inst, err := s.resolveInstance(user, r.PathValue("id"))
	if err != nil {
		failErr(w, err)
		return
	}
	s.store.DeleteDDNS(inst.ID)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleSyncDDNS 手动立即同步一次（调试 / 换 IP 后不想等周期时用）。
func (s *Server) handleSyncDDNS(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	_, inst, err := s.resolveInstance(user, r.PathValue("id"))
	if err != nil {
		failErr(w, err)
		return
	}
	s.monitor.SyncDDNSFor(inst.ID)
	cfg := s.store.GetDDNS(inst.ID)
	writeJSON(w, 200, cfg)
}

// ---------- Cloudflare handlers ----------

func (s *Server) handleGetCF(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.store.PublicCF())
}

func (s *Server) handlePutCF(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r)
	if err != nil {
		failErr(w, err)
		return
	}
	if str(body["email"]) == "" && str(body["apiKey"]) == "" {
		fail(w, 400, "邮箱与 API Key 至少填一项（Token 模式邮箱可空）")
		return
	}
	cfg, err := s.store.SetCF(body)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, 200, cfg)
}

// handleCFZones 列出 Cloudflare 账号下的域名区（DDNS 配置下拉用）。
func (s *Server) handleCFZones(w http.ResponseWriter, r *http.Request) {
	pub := s.store.PublicCF()
	if !pub.Configured {
		fail(w, 400, "尚未配置 Cloudflare 凭证，请先在 DDNS 设置里填写")
		return
	}
	key, err := s.store.CFKey()
	if err != nil {
		failErr(w, err)
		return
	}
	zones, err := cf.New(pub.Email, key).ListZones()
	if err != nil {
		failErr(w, err)
		return
	}
	out := make([]map[string]any, 0, len(zones))
	for _, z := range zones {
		out = append(out, map[string]any{"id": z.ID, "name": z.Name})
	}
	writeJSON(w, 200, out)
}

// ---------- Telegram handlers ----------

func (s *Server) handleGetTG(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.store.PublicTG())
}

func (s *Server) handlePutTG(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r)
	if err != nil {
		failErr(w, err)
		return
	}
	cfg, err := s.store.SetTG(body)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, 200, cfg)
}

// ---------- 账号替换 handlers ----------

// handleSetReplacement 为账号配置替代 Token（迁移目标账号的 API Key）。
func (s *Server) handleSetReplacement(w http.ResponseWriter, r *http.Request) {
	user := userFromCtx(r.Context())
	keyID := r.PathValue("keyId")
	var owned bool
	for _, k := range s.store.ListKeys(userIDOf(user)) {
		if k.ID == keyID {
			owned = true
			break
		}
	}
	if !owned {
		fail(w, 403, "只能配置自己账号的替代 Token")
		return
	}
	body, err := readBody(r)
	if err != nil {
		failErr(w, err)
		return
	}
	token := str(body["replacementToken"])
	if err := s.store.SetKeyReplacement(keyID, token); err != nil {
		failErr(w, err)
		return
	}
	// 账号已不可用（赠金耗尽/过期/API 失效）时：立即触发迁移，不等下一个监测周期
	if token != "" && s.monitor.UnavailableReason(keyID) != "" {
		s.monitor.ReplaceNow(keyID)
	}
	writeJSON(w, 200, map[string]any{"ok": true, "hasReplacement": token != ""})
}

// handleReplaceNow 手动触发迁移（账号确认不可用时立即执行，不等监测周期）。
func (s *Server) handleReplaceNow(w http.ResponseWriter, r *http.Request) {
	keyID := r.PathValue("keyId")
	result := s.monitor.ReplaceNow(keyID)
	writeJSON(w, 200, result)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			if n > 0 {
				limit = n
			}
		}
	}
	if limit > 300 {
		limit = 300
	}
	writeJSON(w, 200, s.store.ListEvents(limit))
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.store.ListUsers())
}

func (s *Server) handleListPermGroups(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.store.ListGroups())
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r)
	if err != nil {
		failErr(w, err)
		return
	}
	if str(body["username"]) == "" || str(body["password"]) == "" {
		fail(w, 400, "用户名和密码必填")
		return
	}
	u, err := s.store.CreateUser(str(body["username"]), str(body["password"]), str(body["groupId"]))
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, 201, u)
}

func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r)
	if err != nil {
		failErr(w, err)
		return
	}
	u, err := s.store.UpdateUser(r.PathValue("id"), body)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, 200, u)
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteUser(r.PathValue("id")); err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---------- 静态资源 ----------

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	staticHandler(w, r)
}
