// Package store 持久化层：
//   - 单文件 JSON（原子写 + 0600），结构为 version 2
//   - AES-256-GCM 加密 API Key / 开机脚本 / 初始 root 密码；scrypt 哈希密码
//   - 用户 / 权限组 / 多账号聚合 / 实例缓存 / 选项缓存 / 自愈 / 账号组 / 事件
//
// 与 Node 版 wire 格式保持兼容（AES-GCM 的 iv/tag/data base64、scrypt 参数、
// session 签名），state.json 可从 v1 迁移到 v2。
package store

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/scrypt"
)

// Perms 全部权限项。
var Perms = []string{"view", "power", "create", "script", "admin"}

var builtinGroups = []Group{
	{ID: "g1", Name: "管理员", Perms: []string{"view", "power", "create", "script", "admin"}},
	{ID: "g2", Name: "只读", Perms: []string{"view"}},
	{ID: "g3", Name: "运维", Perms: []string{"view", "power", "create", "script"}},
}

// Blob 是 AES-256-GCM 密文，与 Node 版字段一致（base64）。
type Blob struct {
	IV   string `json:"iv"`
	Tag  string `json:"tag"`
	Data string `json:"data"`
}

func newID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand 失败属于系统级故障
	}
	return hex.EncodeToString(b)
}

func randomPassword() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// ---------- 加密 ----------

func deriveKeys(secret string) (enc, session [32]byte) {
	enc = sha256.Sum256([]byte("vultr-panel:enc:" + secret))
	session = sha256.Sum256([]byte("vultr-panel:session:" + secret))
	return
}

func encrypt(text string, key [32]byte) Blob {
	iv := make([]byte, 12)
	if _, err := rand.Read(iv); err != nil {
		panic(err)
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		panic(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	data := gcm.Seal(nil, iv, []byte(text), nil)
	return Blob{
		IV:   base64.StdEncoding.EncodeToString(iv),
		Tag:  base64.StdEncoding.EncodeToString(data[len(data)-gcm.Overhead():]),
		Data: base64.StdEncoding.EncodeToString(data[:len(data)-gcm.Overhead()]),
	}
}

func decrypt(b Blob, key [32]byte) (string, error) {
	iv, err := base64.StdEncoding.DecodeString(b.IV)
	if err != nil {
		return "", err
	}
	tag, err := base64.StdEncoding.DecodeString(b.Tag)
	if err != nil {
		return "", err
	}
	data, err := base64.StdEncoding.DecodeString(b.Data)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(tag) != gcm.Overhead() {
		return "", errors.New("认证标签长度非法")
	}
	out, err := gcm.Open(nil, iv, append(data, tag...), nil)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// hashPassword 使用 scrypt 默认参数（N=16384, r=8, p=1），与 Node 版一致。
func hashPassword(password, salt string) string {
	dk, err := scrypt.Key([]byte(password), []byte(salt), 16384, 8, 1, 64)
	if err != nil {
		panic(err)
	}
	return hex.EncodeToString(dk)
}

func verifyPassword(password, salt, hash string) bool {
	actual, err := hex.DecodeString(hashPassword(password, salt))
	if err != nil {
		return false
	}
	expected, err := hex.DecodeString(hash)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

// ---------- 状态结构（version 2）----------

type Group struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	Perms []string `json:"perms"`
}

type User struct {
	ID        string `json:"id"`
	Username  string `json:"username"`
	Salt      string `json:"salt"`
	Hash      string `json:"hash"`
	GroupID   string `json:"groupId"`
	CreatedAt int64  `json:"createdAt"`
}

// Key 是一条云厂商 API Key（账号），Token 用 AES-256-GCM 加密落盘，只回显尾 4 位。
// Provider 指向所属的面板模块（vultr / linode / ...），旧数据默认 vultr。
type Key struct {
	ID        string `json:"id"`
	OwnerID   string `json:"ownerId"`
	Provider  string `json:"provider,omitempty"`
	Label     string `json:"label"`
	Enc       Blob   `json:"enc"`
	Tail      string `json:"tail"`
	CreatedAt int64  `json:"createdAt"`
	// PromoExpireAt 是赠金过期时间（UnixMilli，0 = 未设置）。
	// Vultr API 不返回赠金过期日，面板侧手动登记（试用赠金 30 天 / 匹配赠金 12 个月）。
	PromoExpireAt int64 `json:"promoExpireAt"`
	// PromoTotal 是赠金总额（如试用赠金 $100）；配合 PromoSpent 估算剩余赠金。
	// Vultr API 不返回赠金余额，只能按实例月费自估。
	PromoTotal float64 `json:"promoTotal"`
	// PromoSpent 是面板自估的已消耗赠金（按实例月费 × 时长累计）。
	PromoSpent float64 `json:"promoSpent"`
	// LastAccrueAt 是上次折算时间（每 1 小时折算一次预估消耗）。
	LastAccrueAt int64 `json:"lastAccrueAt"`
	// 告警节流：同一账号同一类告警每天最多发一次，避免监测循环每分钟刷屏。
	LastCreditAlertAt int64 `json:"lastCreditAlertAt"`
	LastExpireAlertAt int64 `json:"lastExpireAlertAt"`
	LastPromoAlertAt  int64 `json:"lastPromoAlertAt"`
	// ReplacementEnc 是替代 Token（密文）：原账号不可用时实例全部迁移到该 Token 账号。
	ReplacementEnc Blob `json:"replacementEnc"`
	// Invalidated 表示原 Token 已作废（迁移完成后加密清空，绝不再用）。
	Invalidated   bool  `json:"invalidated"`
	InvalidatedAt int64 `json:"invalidatedAt"`
	// PendingReplace：账号不可用但还没配替代 Token——实例配置已保存在本地缓存，
	// 之后配置替代 Token 即自动触发迁移。
	PendingReplace bool `json:"pendingReplace"`
}

type Instance struct {
	ID              string   `json:"id"`
	Label           string   `json:"label"`
	Hostname        string   `json:"hostname"`
	Status          string   `json:"status"`
	PowerStatus     string   `json:"powerStatus"`
	ServerStatus    string   `json:"serverStatus"`
	Region          string   `json:"region"`
	Plan            string   `json:"plan"`
	OS              string   `json:"os"`
	OsID            OSID     `json:"osId"`
	MainIP          string   `json:"mainIp"`
	V4              string   `json:"v4"`
	V6              string   `json:"v6"`
	DefaultPassword string   `json:"defaultPassword"`
	VcpuCount       int      `json:"vcpuCount"`
	Ram             int      `json:"ram"`
	Disk            int      `json:"disk"`
	Tags            []string `json:"tags"`
	DateCreated     string   `json:"dateCreated"`
	// SpentBase 是重建累计的已花费基数（估算口径）：重建时把旧实例当时的
	// 已花费结转到新实例，避免「已花费」在新实例上从零重算。
	SpentBase       float64  `json:"spentBase"`
	FirewallGroupID string   `json:"firewallGroupId"`
	Features        []string `json:"features"`
	// 以下字段仅用于 API 响应；缓存写入时保持零值。
	SSHCommand  string `json:"sshCommand,omitempty"`
	KeyID       string `json:"keyId,omitempty"`
	KeyLabel    string `json:"keyLabel,omitempty"`
	Provider    string `json:"provider,omitempty"`
	HasPassword bool   `json:"hasPassword,omitempty"`
}

// OSID 是厂商侧镜像/系统 ID 的统一表示：
// Vultr 是数字（"2625"），Linode/DigitalOcean 是字符串 slug
// （"linode/debian12"、"ubuntu-24-04-x64"）。统一存字符串，
// 数字 ID 的厂商在模块内自行转换。旧版缓存里是 JSON 数字，
// UnmarshalJSON 同时接受数字与字符串，升级后不用清缓存。
type OSID string

func (o *OSID) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		*o = ""
		return nil
	}
	if s[0] == '"' {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*o = OSID(v)
		return nil
	}
	*o = OSID(s) // 旧数据：JSON 数字，保留原文本
	return nil
}

type InstanceCache struct {
	KeyID     string     `json:"keyId"`
	Instances []Instance `json:"instances"`
	FetchedAt int64      `json:"fetchedAt"`
	Stale     bool       `json:"stale"`
}

type Options struct {
	Regions        []RegionOption        `json:"regions"`
	Plans          []PlanOption          `json:"plans"`
	OS             []OSOption            `json:"os"`
	SSHKeys        []SSHKeyOption        `json:"sshKeys"`
	StartupScripts []StartupScriptOption `json:"startupScripts"`
	FetchedAt      int64                 `json:"fetchedAt"`
}

// ProviderOptions 按厂商保存下拉选项缓存（vultr / linode / ...）。
// 兼容旧版单对象格式：读到 {regions,plans,os,...} 时自动归到 vultr。
type ProviderOptions map[string]*Options

func (m *ProviderOptions) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return err
	}
	out := ProviderOptions{}
	if _, oldFormat := raw["regions"]; oldFormat {
		var o Options
		if err := json.Unmarshal(trimmed, &o); err != nil {
			return err
		}
		out["vultr"] = &o
		*m = out
		return nil
	}
	if _, oldFormat := raw["plans"]; oldFormat {
		var o Options
		if err := json.Unmarshal(trimmed, &o); err != nil {
			return err
		}
		out["vultr"] = &o
		*m = out
		return nil
	}
	for k, v := range raw {
		var o Options
		if err := json.Unmarshal(v, &o); err != nil {
			return err
		}
		out[k] = &o
	}
	*m = out
	return nil
}

type RegionOption struct {
	ID        string `json:"id"`
	City      string `json:"city"`
	Country   string `json:"country"`
	Continent string `json:"continent"`
}

type PlanOption struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Vcpu      int      `json:"vcpu"`
	Ram       int      `json:"ram"`
	Disk      int      `json:"disk"`
	Bandwidth int      `json:"bandwidth"`
	Price     float64  `json:"price"`
	Locations []string `json:"locations"`
}

type OSOption struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Family string `json:"family"`
	Arch   string `json:"arch"`
}

type SSHKeyOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type StartupScriptOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// SelfHealConfig 是单实例被墙自愈配置 + 运行时状态。
type SelfHealConfig struct {
	InstanceID       string `json:"instanceId"`
	Provider         string `json:"provider,omitempty"`
	KeyID            string `json:"keyId,omitempty"`
	Enabled          bool   `json:"enabled"`
	Port             int    `json:"port"`
	IntervalSec      int    `json:"intervalSec"`
	FailThreshold    int    `json:"failThreshold"`
	MaxRebuildPerDay int    `json:"maxRebuildPerDay"`

	FailCount     int    `json:"failCount"`
	LastCheckAt   int64  `json:"lastCheckAt"`
	LastStatus    string `json:"lastStatus"`
	LastError     string `json:"lastError"`
	LastActionAt  int64  `json:"lastActionAt"`
	RebuildsToday int    `json:"rebuildsToday"`
	RebuildDay    string `json:"rebuildDay"`
}

// DDNSConfig 是单实例的 DDNS 配置：Cloudflare DNS 的 A 记录跟随实例 IP。
// 重建 / 账号组替换换 IP 后自动同步；监测循环周期性兜底同步。
type DDNSConfig struct {
	InstanceID string `json:"instanceId"`
	Provider   string `json:"provider,omitempty"`
	Enabled    bool   `json:"enabled"`
	ZoneID     string `json:"zoneId"`
	ZoneName   string `json:"zoneName"`
	Hostname   string `json:"hostname"`
	TTL        int    `json:"ttl"`
	Proxied    bool   `json:"proxied"` // 橙云代理

	LastSyncAt int64  `json:"lastSyncAt"`
	LastStatus string `json:"lastStatus"`
	LastError  string `json:"lastError"`
	// LastIP 是上次成功同步时实例的公网 IP：周期同步比对，一致则跳过 Cloudflare API。
	LastIP string `json:"lastIp,omitempty"`
}

// CFConfig 是 Cloudflare 全局凭证（Global API Key 或 scoped Token，加密落盘）。
// Cloudflare 的鉴权二选一：邮箱 + Global API Key，或直接填 Token（Bearer）。
type CFConfig struct {
	Email string `json:"email"`
	Enc   Blob   `json:"enc"` // API Key / Token（AES-256-GCM）
	// Configured 表示已配置过 Key（公开视图用，Key 本身不回显）。
	Configured bool `json:"configured,omitempty"`
	// ZoneID/ZoneName 是全局默认 Zone：实例 DDNS 未单独设置 zoneId 时回退到全局。
	ZoneID   string `json:"zoneId,omitempty"`
	ZoneName string `json:"zoneName,omitempty"`
}

// TGConfig 是 Telegram 通知配置（Bot Token 加密落盘，绝不回显）。
type TGConfig struct {
	Enc            Blob    `json:"enc"`
	ChatID         string  `json:"chatId"`
	LowCredit      float64 `json:"lowCredit"`
	ExpireWarnDays int     `json:"expireWarnDays"`
	// PromoRemainPercent：预估赠金剩余低于总额此百分比时告警（默认 10%）。
	PromoRemainPercent float64 `json:"promoRemainPercent"`
	// PromoRunwayDays：按当前消耗速度赠金还能撑的天数低于此值时告警（默认 5 天）。
	PromoRunwayDays int  `json:"promoRunwayDays"`
	Enabled         bool `json:"enabled"`
	// Configured 表示已配置过 Bot Token（公开视图用，Token 本身不回显）。
	Configured bool `json:"configured,omitempty"`
}

type Event struct {
	ID      string `json:"id"`
	At      int64  `json:"at"`
	Type    string `json:"type"`
	Level   string `json:"level"`
	Message string `json:"message"`
}

type State struct {
	Version   int                        `json:"version"`
	Groups    []Group                    `json:"groups"`
	Users     []User                     `json:"users"`
	Keys      []Key                      `json:"keys"`
	Caches    map[string]*InstanceCache  `json:"caches"`
	Options   ProviderOptions            `json:"options"`
	Scripts   map[string]string          `json:"scripts"`
	Passwords map[string]Blob            `json:"passwords"`
	SelfHeal  map[string]*SelfHealConfig `json:"selfHeal"`
	// Rebuilds 按实例命名空间 key 记录重建时间戳（毫秒），供每日/每周/每月统计。
	Rebuilds map[string][]int64     `json:"rebuilds"`
	DDNS     map[string]*DDNSConfig `json:"ddns"`
	TG       *TGConfig              `json:"tg"`
	CF       *CFConfig              `json:"cf"`
	Events   []Event                `json:"events"`
}

// v1 是 Node 版的 state.json 顶层字段（用于迁移）。
type v1State struct {
	Version   int                        `json:"version"`
	Groups    []Group                    `json:"groups"`
	Users     []User                     `json:"users"`
	Keys      []Key                      `json:"keys"`
	Cache     map[string]*InstanceCache  `json:"cache"`
	Caches    map[string]*InstanceCache  `json:"caches"`
	Options   ProviderOptions            `json:"options"`
	Scripts   map[string]string          `json:"scripts"`
	Passwords map[string]Blob            `json:"passwords"`
	SelfHeal  map[string]*SelfHealConfig `json:"selfHeal"`
	DDNS      map[string]*DDNSConfig     `json:"ddns"`
	TG        *TGConfig                  `json:"tg"`
	CF        *CFConfig                  `json:"cf"`
	Events    []Event                    `json:"events"`
}

func emptyState() *State {
	groups := make([]Group, len(builtinGroups))
	copy(groups, builtinGroups)
	return &State{
		Version:   2,
		Groups:    groups,
		Users:     []User{},
		Keys:      []Key{},
		Caches:    map[string]*InstanceCache{},
		Options:   ProviderOptions{},
		Scripts:   map[string]string{},
		Passwords: map[string]Blob{},
		SelfHeal:  map[string]*SelfHealConfig{},
		Rebuilds:  map[string][]int64{},
		DDNS:      map[string]*DDNSConfig{},
		TG:        &TGConfig{LowCredit: 10, ExpireWarnDays: 3, PromoRemainPercent: 10, PromoRunwayDays: 5},
		CF:        &CFConfig{},

		Events: []Event{},
	}
}

// InstanceKey 返回实例级配置（脚本/密码/自愈/DDNS）在 store 里的命名空间 key：
// provider:instanceID。不同厂商的数字 ID 可能撞车，必须带厂商前缀。
func InstanceKey(providerID, instanceID string) string {
	if providerID == "" {
		providerID = "vultr"
	}
	return providerID + ":" + instanceID
}

// splitInstanceKey 拆命名空间 key；旧数据没有前缀时按 vultr 处理。
func splitInstanceKey(ik string) (providerID, instanceID string) {
	if p, rest, ok := strings.Cut(ik, ":"); ok {
		return p, rest
	}
	return "vultr", ik
}

// normalizeProviders 把旧版（单厂商）状态补齐为多厂商结构：
// Key/缓存实例补 provider，实例级配置键加厂商前缀，选项缓存归到 vultr。
func normalizeProviders(st *State) {
	providerOf := map[string]string{}
	for i := range st.Keys {
		if st.Keys[i].Provider == "" {
			st.Keys[i].Provider = "vultr"
		}
		providerOf[st.Keys[i].ID] = st.Keys[i].Provider
	}
	for _, c := range st.Caches {
		if c == nil {
			continue
		}
		p := providerOf[c.KeyID]
		if p == "" {
			p = "vultr"
		}
		for j := range c.Instances {
			if c.Instances[j].Provider == "" {
				c.Instances[j].Provider = p
			}
		}
	}
	if st.Options == nil {
		st.Options = ProviderOptions{}
	}

	scripts := make(map[string]string, len(st.Scripts))
	for k, v := range st.Scripts {
		p, id := splitInstanceKey(k)
		scripts[InstanceKey(p, id)] = v
	}
	st.Scripts = scripts

	passwords := make(map[string]Blob, len(st.Passwords))
	for k, v := range st.Passwords {
		p, id := splitInstanceKey(k)
		passwords[InstanceKey(p, id)] = v
	}
	st.Passwords = passwords

	selfHeal := make(map[string]*SelfHealConfig, len(st.SelfHeal))
	for k, c := range st.SelfHeal {
		p, id := splitInstanceKey(k)
		if c.Provider == "" {
			c.Provider = p
		}
		if c.InstanceID == "" {
			c.InstanceID = id
		}
		selfHeal[InstanceKey(c.Provider, c.InstanceID)] = c
	}
	st.SelfHeal = selfHeal

	ddns := make(map[string]*DDNSConfig, len(st.DDNS))
	for k, c := range st.DDNS {
		p, id := splitInstanceKey(k)
		if c.Provider == "" {
			c.Provider = p
		}
		if c.InstanceID == "" {
			c.InstanceID = id
		}
		ddns[InstanceKey(c.Provider, c.InstanceID)] = c
	}
	st.DDNS = ddns
}

// migrateV1 把 Node 版 state.json 迁移到 v2 结构。
func migrateV1(raw []byte) (*State, error) {
	var old v1State
	if err := json.Unmarshal(raw, &old); err != nil {
		return nil, err
	}
	s := emptyState()
	if len(old.Groups) > 0 {
		s.Groups = old.Groups
	}
	s.Users = old.Users
	if s.Users == nil {
		s.Users = []User{}
	}
	s.Keys = old.Keys
	if s.Keys == nil {
		s.Keys = []Key{}
	}
	if old.Cache != nil {
		s.Caches = old.Cache
	}
	if len(old.Caches) > 0 {
		s.Caches = old.Caches
	}
	s.Options = old.Options
	s.Scripts = old.Scripts
	if s.Scripts == nil {
		s.Scripts = map[string]string{}
	}
	s.Passwords = old.Passwords
	if s.Passwords == nil {
		s.Passwords = map[string]Blob{}
	}
	s.SelfHeal = old.SelfHeal
	if s.SelfHeal == nil {
		s.SelfHeal = map[string]*SelfHealConfig{}
	}
	// DDNS/CF/TG 必须迁移：Open 对所有状态文件（含 v2）都走 migrateV1，
	// 漏拷这些字段会导致每次重启面板对应配置全部丢失。
	s.DDNS = old.DDNS
	if s.DDNS == nil {
		s.DDNS = map[string]*DDNSConfig{}
	}
	if old.CF != nil {
		s.CF = old.CF
	}
	if old.TG != nil {
		s.TG = old.TG
	}
	s.Events = old.Events
	if s.Events == nil {
		s.Events = []Event{}
	}
	normalizeProviders(s)
	return s, nil
}

func loadSecret(secretPath, envSecret string) (string, error) {
	if envSecret = trimSpace(envSecret); envSecret != "" {
		return envSecret, nil
	}
	if b, err := os.ReadFile(secretPath); err == nil {
		if v := trimSpace(string(b)); v != "" {
			return v, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return "", err
	}
	v := hex.EncodeToString(secret)
	if err := os.MkdirAll(filepath.Dir(secretPath), 0o700); err != nil {
		return "", err
	}
	if err := writeFileAtomic(secretPath, []byte(v), 0o600); err != nil {
		return "", err
	}
	return v, nil
}

func trimSpace(s string) string {
	start, end := 0, len(s)
	for start < end && (s[start] == ' ' || s[start] == '\n' || s[start] == '\r' || s[start] == '\t') {
		start++
	}
	for end > start && (s[end-1] == ' ' || s[end-1] == '\n' || s[end-1] == '\r' || s[end-1] == '\t') {
		end--
	}
	return s[start:end]
}

// writeFileAtomic 先写临时文件再 rename，保证状态文件不会写一半损坏。
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Store 是并发安全的持久化句柄。Node 版靠单线程事件循环避免竞争，
// Go 版必须显式加锁：所有读写都在 mu 保护下进行。
type Store struct {
	mu                   sync.RWMutex
	state                *State
	path                 string
	encKey, sessionKey   [32]byte
	initialAdminPassword string
}

func Open(statePath, secretPath, envSecret string) (*Store, error) {
	secret, err := loadSecret(secretPath, envSecret)
	if err != nil {
		return nil, fmt.Errorf("加载加密主密钥失败: %w", err)
	}
	encKey, sessionKey := deriveKeys(secret)

	var st *State
	raw, err := os.ReadFile(statePath)
	switch {
	case err == nil:
		st, err = migrateV1(raw)
		if err != nil {
			return nil, fmt.Errorf("解析状态文件失败: %w", err)
		}
		if st.Version == 2 {
			// v2：补齐缺失字段
			if st.Caches == nil {
				st.Caches = map[string]*InstanceCache{}
			}
			if st.Scripts == nil {
				st.Scripts = map[string]string{}
			}
			if st.Passwords == nil {
				st.Passwords = map[string]Blob{}
			}
			if st.SelfHeal == nil {
				st.SelfHeal = map[string]*SelfHealConfig{}
			}
			if st.DDNS == nil {
				st.DDNS = map[string]*DDNSConfig{}
			}
			if st.TG == nil {
				st.TG = &TGConfig{LowCredit: 10, ExpireWarnDays: 3, PromoRemainPercent: 10, PromoRunwayDays: 5}
			}
			if st.CF == nil {
				st.CF = &CFConfig{}
			}
			if st.Users == nil {
				st.Users = []User{}
			}
			if st.Keys == nil {
				st.Keys = []Key{}
			}
			if st.Events == nil {
				st.Events = []Event{}
			}
		}
	case errors.Is(err, os.ErrNotExist):
		st = emptyState()
	default:
		return nil, fmt.Errorf("读取状态文件失败: %w", err)
	}
	normalizeProviders(st)

	s := &Store{state: st, path: statePath, encKey: encKey, sessionKey: sessionKey}
	if len(st.Users) == 0 {
		pw := randomPassword()
		salt := newHex(16)
		st.Users = append(st.Users, User{
			ID: newID(), Username: "admin", Salt: salt,
			Hash: hashPassword(pw, salt), GroupID: st.Groups[0].ID,
			CreatedAt: time.Now().UnixMilli(),
		})
		s.initialAdminPassword = pw
	}
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return s, nil
}

func newHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// InitialAdminPassword 首次启动时生成的随机管理员密码（空串表示非首次）。
func (s *Store) InitialAdminPassword() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.initialAdminPassword
}

// Save 立即落盘；监测循环等高频路径用 PatchSelfHeal(persist=false) 只改内存。
func (s *Store) Save() {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.saveLocked()
}

func (s *Store) saveLocked() error {
	// 紧凑 JSON（无缩进）：state.json 是内部文件（0600），缩进只让文件
	// 大一倍、序列化更慢；Node 版 JSON.parse 同样能读紧凑格式
	data, err := json.Marshal(s.state)
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path, data, 0o600)
}

// ---------- 用户 / 权限组 ----------

func (s *Store) PublicUser(u *User) map[string]any {
	out := map[string]any{
		"id":        u.ID,
		"username":  u.Username,
		"groupId":   u.GroupID,
		"createdAt": u.CreatedAt,
	}
	for _, g := range s.state.Groups {
		if g.ID == u.GroupID {
			out["groupName"] = g.Name
			out["perms"] = g.Perms
			break
		}
	}
	return out
}

func (s *Store) FindUser(username string) *User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.findUserLocked(username)
}

func (s *Store) findUserLocked(username string) *User {
	for i := range s.state.Users {
		if s.state.Users[i].Username == username {
			return &s.state.Users[i]
		}
	}
	return nil
}

func (s *Store) findUserByIDLocked(id string) *User {
	for i := range s.state.Users {
		if s.state.Users[i].ID == id {
			return &s.state.Users[i]
		}
	}
	return nil
}

func (s *Store) FindUserByID(id string) *User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := range s.state.Users {
		if s.state.Users[i].ID == id {
			return &s.state.Users[i]
		}
	}
	return nil
}

func (s *Store) Authenticate(username, password string) map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u := s.findUserLocked(username)
	if u == nil {
		return nil
	}
	if !verifyPassword(password, u.Salt, u.Hash) {
		return nil
	}
	return s.publicUserLocked(u)
}

func (s *Store) publicUserLocked(u *User) map[string]any {
	out := map[string]any{
		"id":        u.ID,
		"username":  u.Username,
		"groupId":   u.GroupID,
		"createdAt": u.CreatedAt,
	}
	for _, g := range s.state.Groups {
		if g.ID == u.GroupID {
			out["groupName"] = g.Name
			out["perms"] = g.Perms
			break
		}
	}
	return out
}

func (s *Store) ChangePassword(userID, oldPassword, newPassword string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.findUserByIDLocked(userID)
	if u == nil || !verifyPassword(oldPassword, u.Salt, u.Hash) {
		return false
	}
	u.Salt = newHex(16)
	u.Hash = hashPassword(newPassword, u.Salt)
	return s.saveLocked() == nil
}

func (s *Store) CreateUser(username, password, groupID string) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.findUserLocked(username) != nil {
		return nil, errors.New("用户名已存在")
	}
	if !s.groupExistsLocked(groupID) {
		return nil, errors.New("权限组不存在")
	}
	u := User{
		ID: newID(), Username: username, Salt: newHex(16),
		Hash: hashPassword(password, newHex(16)), GroupID: groupID,
		CreatedAt: time.Now().UnixMilli(),
	}
	u.Hash = hashPassword(password, u.Salt)
	s.state.Users = append(s.state.Users, u)
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return s.publicUserLocked(&u), nil
}

func (s *Store) groupExistsLocked(groupID string) bool {
	for _, g := range s.state.Groups {
		if g.ID == groupID {
			return true
		}
	}
	return false
}

func (s *Store) UpdateUser(id string, data map[string]any) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.findUserByIDLocked(id)
	if u == nil {
		return nil, errors.New("用户不存在")
	}
	if v, ok := data["groupId"].(string); ok && v != "" {
		if !s.groupExistsLocked(v) {
			return nil, errors.New("权限组不存在")
		}
		u.GroupID = v
	}
	if v, ok := data["password"].(string); ok && v != "" {
		u.Salt = newHex(16)
		u.Hash = hashPassword(v, u.Salt)
	}
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return s.publicUserLocked(u), nil
}

func (s *Store) DeleteUser(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := -1
	for j := range s.state.Users {
		if s.state.Users[j].ID == id {
			i = j
			break
		}
	}
	if i < 0 {
		return errors.New("用户不存在")
	}
	if len(s.state.Users) == 1 {
		return errors.New("不能删除最后一个用户")
	}
	s.state.Users = append(s.state.Users[:i], s.state.Users[i+1:]...)
	// 连带删除该用户的 API Key 及其缓存
	kept := s.state.Keys[:0]
	for _, k := range s.state.Keys {
		if k.OwnerID != id {
			kept = append(kept, k)
		}
	}
	s.state.Keys = kept
	for kid := range s.state.Caches {
		if !s.keyExistsLocked(kid) {
			delete(s.state.Caches, kid)
		}
	}
	return s.saveLocked()
}

func (s *Store) keyExistsLocked(keyID string) bool {
	for _, k := range s.state.Keys {
		if k.ID == keyID {
			return true
		}
	}
	return false
}

func (s *Store) ListUsers() []map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]map[string]any, 0, len(s.state.Users))
	for i := range s.state.Users {
		out = append(out, s.publicUserLocked(&s.state.Users[i]))
	}
	return out
}

func (s *Store) ListGroups() []Group {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Group, len(s.state.Groups))
	copy(out, s.state.Groups)
	return out
}

// ---------- API Key（加密存储，只回显尾 4 位）----------

func (s *Store) ListKeys(ownerID string) []Key {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Key
	for _, k := range s.state.Keys {
		if ownerID == "" || k.OwnerID == ownerID {
			out = append(out, k)
		}
	}
	return out
}

func (s *Store) AddKey(ownerID, providerID, label, apiKey string, promoExpireAt int64, promoTotal float64) (map[string]any, error) {
	apiKey = trimSpace(apiKey)
	if apiKey == "" {
		return nil, errors.New("API Key 不能为空")
	}
	if providerID == "" {
		providerID = "vultr"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := Key{
		ID: newID(), OwnerID: ownerID, Provider: providerID, Label: trimSpace(label),
		Enc:       encrypt(apiKey, s.encKey),
		CreatedAt: time.Now().UnixMilli(),
	}
	if k.Label == "" {
		k.Label = "未命名账号"
	}
	// 尾 4 位：短 Key 不 panic（Node 的 slice(-4) 安全语义）
	if len(apiKey) >= 4 {
		k.Tail = apiKey[len(apiKey)-4:]
	} else {
		k.Tail = apiKey
	}
	k.PromoExpireAt = promoExpireAt
	k.PromoTotal = promoTotal
	s.state.Keys = append(s.state.Keys, k)
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return s.publicKeyLocked(&k), nil
}

// publicKeyLocked 返回 Key 的公开投影（不含加密密文）。
func (s *Store) publicKeyLocked(k *Key) map[string]any {
	return map[string]any{
		"id": k.ID, "label": k.Label, "tail": k.Tail, "provider": k.Provider,
		"ownerId": k.OwnerID, "createdAt": k.CreatedAt,
		"promoExpireAt": k.PromoExpireAt,
		"promoTotal":    k.PromoTotal, "promoSpent": k.PromoSpent,
		"hasReplacement": k.ReplacementEnc.IV != "",
		"invalidated":    k.Invalidated,
		"invalidatedAt":  k.InvalidatedAt,
		"pendingReplace": k.PendingReplace,
	}
}

// UpdateKey 更新账号的名称 / 赠金过期时间 / 赠金总额。
func (s *Store) UpdateKey(keyID string, data map[string]any) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Keys {
		if s.state.Keys[i].ID != keyID {
			continue
		}
		k := &s.state.Keys[i]
		if v, ok := data["label"].(string); ok && v != "" {
			k.Label = v
		}
		if v, ok := data["promoExpireAt"]; ok {
			switch n := v.(type) {
			case float64:
				k.PromoExpireAt = int64(n)
			case string:
				if ms, err := strconv.ParseInt(n, 10, 64); err == nil {
					k.PromoExpireAt = ms
				}
			}
		}
		if v, ok := data["promoTotal"]; ok {
			switch n := v.(type) {
			case float64:
				k.PromoTotal = n
			case string:
				if f, err := strconv.ParseFloat(n, 64); err == nil {
					k.PromoTotal = f
				}
			}
		}
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
		return s.publicKeyLocked(k), nil
	}
	return nil, errors.New("账号不存在")
}

// PatchKeyPromo 更新赠金自估消耗与折算时间（监测循环每小时折算一次）。
// 返回更新后的预估剩余赠金（PromoTotal - PromoSpent）。
func (s *Store) PatchKeyPromo(keyID string, spent float64, lastAccrueAt int64) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Keys {
		if s.state.Keys[i].ID != keyID {
			continue
		}
		s.state.Keys[i].PromoSpent += spent
		s.state.Keys[i].LastAccrueAt = lastAccrueAt
		_ = s.saveLocked()
		remaining := s.state.Keys[i].PromoTotal - s.state.Keys[i].PromoSpent
		if remaining < 0 {
			remaining = 0
		}
		return remaining
	}
	return -1
}

// KeyToken 解密出 API Key 明文（仅在内存中使用，绝不落盘/进日志）。
func (s *Store) KeyToken(keyID string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, k := range s.state.Keys {
		if k.ID == keyID {
			return decrypt(k.Enc, s.encKey)
		}
	}
	return "", errors.New("账号不存在")
}

func (s *Store) KeysForUser(userID string) []Key {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Key
	for _, k := range s.state.Keys {
		if k.OwnerID == userID {
			out = append(out, k)
		}
	}
	return out
}

func (s *Store) DeleteKey(keyID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := -1
	for j := range s.state.Keys {
		if s.state.Keys[j].ID == keyID {
			i = j
			break
		}
	}
	if i < 0 {
		return errors.New("账号不存在")
	}
	s.state.Keys = append(s.state.Keys[:i], s.state.Keys[i+1:]...)
	delete(s.state.Caches, keyID)
	return s.saveLocked()
}

// ---------- 实例缓存 / 选项缓存 ----------

func (s *Store) GetCache(keyID string) *InstanceCache {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c := s.state.Caches[keyID]
	if c == nil {
		return nil
	}
	// 返回副本：调用方在锁外读取切片元素，任务 goroutine 并发写缓存时不会数据竞争
	cp := *c
	cp.Instances = append([]Instance(nil), c.Instances...)
	return &cp
}

// FindInstance 在指定账号缓存里查单个实例，返回拷贝（找不到为 nil）。
// 与 GetCache 的区别：只拷贝命中的一个实例，而不是整个实例列表——
// resolveInstance 每次开关机请求都要走这条路径。
func (s *Store) FindInstance(keyID, instanceID string) *Instance {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c := s.state.Caches[keyID]
	if c == nil {
		return nil
	}
	for i := range c.Instances {
		if c.Instances[i].ID == instanceID {
			inst := c.Instances[i]
			return &inst
		}
	}
	return nil
}

// UpdateCachedInstance 在锁内更新缓存中的单个实例并落盘。
func (s *Store) UpdateCachedInstance(keyID, instanceID string, fn func(*Instance)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.state.Caches[keyID]
	if c == nil {
		return
	}
	for i := range c.Instances {
		if c.Instances[i].ID == instanceID {
			fn(&c.Instances[i])
			_ = s.saveLocked()
			return
		}
	}
}

func (s *Store) SetCache(keyID string, instances []Instance) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.Caches[keyID] = &InstanceCache{
		KeyID: keyID, Instances: instances,
		FetchedAt: time.Now().UnixMilli(), Stale: false,
	}
	_ = s.saveLocked()
}

// SetCaches 批量写入多个账号的实例缓存并只落盘一次：
// 刷新全部账号时逐个 SetCache 会写 N 次全量 state（N×3MB 序列化+IO），
// 合并成一次写盘。返回的 map 供调用方按 keyId 组装响应。
func (s *Store) SetCaches(caches map[string][]Instance) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UnixMilli()
	for keyID, instances := range caches {
		s.state.Caches[keyID] = &InstanceCache{
			KeyID: keyID, Instances: instances,
			FetchedAt: now, Stale: false,
		}
	}
	_ = s.saveLocked()
}

func (s *Store) MarkStale(keyID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.state.Caches[keyID]; c != nil {
		c.Stale = true
		_ = s.saveLocked()
	}
}

func (s *Store) GetOptions(providerID string) *Options {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state.Options[providerID]
}

func (s *Store) SetOptions(providerID string, o *Options) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o.FetchedAt = time.Now().UnixMilli()
	if s.state.Options == nil {
		s.state.Options = ProviderOptions{}
	}
	s.state.Options[providerID] = o
	_ = s.saveLocked()
}

// ---------- 开机脚本（user_data）----------

func (s *Store) GetScript(instanceID string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state.Scripts[instanceID]
}

func (s *Store) SetScript(instanceID, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if text != "" {
		s.state.Scripts[instanceID] = text
	} else {
		delete(s.state.Scripts, instanceID)
	}
	_ = s.saveLocked()
}

func (s *Store) MoveScript(oldID, newID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if text, ok := s.state.Scripts[oldID]; ok {
		s.state.Scripts[newID] = text
		delete(s.state.Scripts, oldID)
		_ = s.saveLocked()
	}
}

// ---------- 初始 root 密码（Vultr 创建时一次性返回，加密保存）----------

func (s *Store) GetPassword(instanceID string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	blob, ok := s.state.Passwords[instanceID]
	if !ok {
		return ""
	}
	pw, err := decrypt(blob, s.encKey)
	if err != nil {
		return ""
	}
	return pw
}

func (s *Store) SetPassword(instanceID, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if text != "" {
		s.state.Passwords[instanceID] = encrypt(text, s.encKey)
	} else {
		delete(s.state.Passwords, instanceID)
	}
	_ = s.saveLocked()
}

func (s *Store) MovePassword(oldID, newID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if blob, ok := s.state.Passwords[oldID]; ok {
		s.state.Passwords[newID] = blob
		delete(s.state.Passwords, oldID)
		_ = s.saveLocked()
	}
}

// ---------- 被墙自愈（按实例）----------

var selfHealDefaults = SelfHealConfig{
	Enabled: false, Port: 22, IntervalSec: 300, FailThreshold: 3,
	MaxRebuildPerDay: 3,
	FailCount:        0, LastStatus: "unknown", LastError: "",
}

// fillSelfHealDefaults 对旧数据/部分写入的零值字段补默认值（与 Node 版 spread defaults 一致）。
// MaxRebuildPerDay=0 是合法值（禁用自动重建），不补。
func fillSelfHealDefaults(c *SelfHealConfig) {
	if c.Port == 0 {
		c.Port = 22
	}
	if c.IntervalSec == 0 {
		c.IntervalSec = 300
	}
	if c.FailThreshold == 0 {
		c.FailThreshold = 3
	}
	if c.LastStatus == "" {
		c.LastStatus = "unknown"
	}
}

func (s *Store) GetSelfHeal(id string) *SelfHealConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c := s.state.SelfHeal[id]
	if c == nil {
		return nil
	}
	out := *c
	p, raw := splitInstanceKey(id)
	if out.Provider == "" {
		out.Provider = p
	}
	if out.InstanceID == "" {
		out.InstanceID = raw
	}
	fillSelfHealDefaults(&out)
	return &out
}

func (s *Store) ListSelfHeal() []*SelfHealConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*SelfHealConfig, 0, len(s.state.SelfHeal))
	for id, c := range s.state.SelfHeal {
		cp := *c
		p, raw := splitInstanceKey(id)
		if cp.Provider == "" {
			cp.Provider = p
		}
		if cp.InstanceID == "" {
			cp.InstanceID = raw
		}
		fillSelfHealDefaults(&cp)
		out = append(out, &cp)
	}
	return out
}

func (s *Store) SetSelfHeal(id string, cfg map[string]any) (*SelfHealConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.state.SelfHeal[id]
	if cur == nil {
		// 新建时以默认值打底，避免只 PUT enabled:true 落库零值配置
		p, raw := splitInstanceKey(id)
		cur = &SelfHealConfig{
			Provider: p, InstanceID: raw,
			Enabled: false, Port: 22, IntervalSec: 300, FailThreshold: 3,
			MaxRebuildPerDay: 3,
			FailCount:        0, LastStatus: "unknown", LastError: "",
		}
		s.state.SelfHeal[id] = cur
	}
	mergeSelfHeal(cur, cfg)
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	out := *cur
	if out.InstanceID == "" {
		_, out.InstanceID = splitInstanceKey(id)
	}
	return &out, nil
}

func mergeSelfHeal(dst *SelfHealConfig, src map[string]any) {
	if v, ok := src["keyId"].(string); ok && v != "" {
		dst.KeyID = v
	}
	if v, ok := src["enabled"].(bool); ok {
		dst.Enabled = v
	}
	if v, ok := src["port"].(float64); ok && v > 0 {
		dst.Port = int(v)
	}
	if v, ok := src["intervalSec"].(float64); ok && v >= 30 {
		dst.IntervalSec = int(v)
	}
	if v, ok := src["failThreshold"].(float64); ok {
		n := int(v)
		if n < 1 {
			n = 1
		}
		if n > 20 {
			n = 20
		}
		dst.FailThreshold = n
	}
	if v, ok := src["maxRebuildPerDay"].(float64); ok {
		n := int(v)
		if n < 0 {
			n = 0
		}
		if n > 20 {
			n = 20
		}
		dst.MaxRebuildPerDay = n
	}
}

// PatchSelfHeal 更新运行时状态：persist=false 只改内存，由监测循环批量落盘，
// 避免每分钟多次写文件。
func (s *Store) PatchSelfHeal(id string, patch map[string]any, persist bool) *SelfHealConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.SelfHeal[id] == nil {
		p, raw := splitInstanceKey(id)
		s.state.SelfHeal[id] = &SelfHealConfig{Provider: p, InstanceID: raw}
	}
	c := s.state.SelfHeal[id]
	if v, ok := patch["failCount"].(float64); ok {
		c.FailCount = int(v)
	}
	if v, ok := patch["lastCheckAt"].(float64); ok {
		c.LastCheckAt = int64(v)
	}
	if v, ok := patch["lastStatus"].(string); ok {
		c.LastStatus = v
	}
	if v, ok := patch["lastError"].(string); ok {
		c.LastError = v
	}
	if v, ok := patch["lastActionAt"].(float64); ok {
		c.LastActionAt = int64(v)
	}
	if v, ok := patch["rebuildsToday"].(float64); ok {
		c.RebuildsToday = int(v)
	}
	if v, ok := patch["rebuildDay"].(string); ok {
		c.RebuildDay = v
	}
	if persist {
		_ = s.saveLocked()
	}
	out := *c
	if out.InstanceID == "" {
		_, out.InstanceID = splitInstanceKey(id)
	}
	return &out
}

func (s *Store) DeleteSelfHeal(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.state.SelfHeal, id)
	_ = s.saveLocked()
}

func (s *Store) MoveSelfHeal(oldID, newID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.state.SelfHeal[oldID]; ok {
		_, raw := splitInstanceKey(newID)
		c.InstanceID = raw
		s.state.SelfHeal[newID] = c
		delete(s.state.SelfHeal, oldID)
		_ = s.saveLocked()
	}
}

// ---------- 重建记录（按实例）----------

// rebuildHistoryKeep 保留窗口：月度统计需要 30 天，多留 2 天余量。
const rebuildHistoryKeep = 32 * 24 * time.Hour

// RecordRebuild 记录一次成功重建（key 为实例命名空间 key），并裁剪过期记录。
func (s *Store) RecordRebuild(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Rebuilds == nil {
		s.state.Rebuilds = map[string][]int64{}
	}
	now := time.Now().UnixMilli()
	h := append(s.state.Rebuilds[key], now)
	cut := now - rebuildHistoryKeep.Milliseconds()
	i := 0
	for i < len(h) && h[i] < cut {
		i++
	}
	h = h[i:]
	if len(h) > 200 { // 防御性上限：正常远达不到
		h = h[len(h)-200:]
	}
	s.state.Rebuilds[key] = h
	_ = s.saveLocked()
}

// RebuildStats 返回实例近一天 / 七天 / 三十天的重建次数。
func (s *Store) RebuildStats(key string) (day, week, month int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := time.Now().UnixMilli()
	for _, ts := range s.state.Rebuilds[key] {
		age := now - ts
		if age < 24*time.Hour.Milliseconds() {
			day++
		}
		if age < 7*24*time.Hour.Milliseconds() {
			week++
		}
		if age < 30*24*time.Hour.Milliseconds() {
			month++
		}
	}
	return day, week, month
}

// MoveRebuilds 重建后把历史迁到新实例 ID（与 MoveSelfHeal 同口径）。
func (s *Store) MoveRebuilds(oldID, newID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h, ok := s.state.Rebuilds[oldID]; ok {
		s.state.Rebuilds[newID] = h
		delete(s.state.Rebuilds, oldID)
		_ = s.saveLocked()
	}
}

// ---------- DDNS（按实例）----------

var ddnsDefaults = DDNSConfig{TTL: 300}

func fillDDNSDefaults(c *DDNSConfig) {
	if c.TTL == 0 {
		c.TTL = 300
	}
}

func (s *Store) GetDDNS(id string) *DDNSConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c := s.state.DDNS[id]
	if c == nil {
		return nil
	}
	out := *c
	p, raw := splitInstanceKey(id)
	if out.Provider == "" {
		out.Provider = p
	}
	if out.InstanceID == "" {
		out.InstanceID = raw
	}
	fillDDNSDefaults(&out)
	return &out
}

func (s *Store) ListDDNS() []*DDNSConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*DDNSConfig, 0, len(s.state.DDNS))
	for id, c := range s.state.DDNS {
		cp := *c
		p, raw := splitInstanceKey(id)
		if cp.Provider == "" {
			cp.Provider = p
		}
		if cp.InstanceID == "" {
			cp.InstanceID = raw
		}
		fillDDNSDefaults(&cp)
		out = append(out, &cp)
	}
	return out
}

func (s *Store) SetDDNS(id string, cfg map[string]any) (*DDNSConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.state.DDNS[id]
	if cur == nil {
		p, raw := splitInstanceKey(id)
		cur = &DDNSConfig{Provider: p, InstanceID: raw, TTL: 300}
		s.state.DDNS[id] = cur
	}
	if v, ok := cfg["enabled"].(bool); ok {
		cur.Enabled = v
	}
	if v, ok := cfg["zoneId"].(string); ok {
		cur.ZoneID = v
	}
	if v, ok := cfg["zoneName"].(string); ok {
		cur.ZoneName = v
	}
	if v, ok := cfg["hostname"].(string); ok {
		cur.Hostname = v
	}
	if v, ok := cfg["ttl"].(float64); ok && v > 0 {
		cur.TTL = int(v)
	}
	if v, ok := cfg["proxied"].(bool); ok {
		cur.Proxied = v
	}
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	out := *cur
	if out.InstanceID == "" {
		_, out.InstanceID = splitInstanceKey(id)
	}
	return &out, nil
}

// PatchDDNS 更新 DDNS 运行时状态（同步结果）。
func (s *Store) PatchDDNS(id string, patch map[string]any, persist bool) *DDNSConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.DDNS[id] == nil {
		p, raw := splitInstanceKey(id)
		s.state.DDNS[id] = &DDNSConfig{Provider: p, InstanceID: raw, TTL: 300}
	}
	c := s.state.DDNS[id]
	if v, ok := patch["lastSyncAt"].(float64); ok {
		c.LastSyncAt = int64(v)
	}
	if v, ok := patch["lastStatus"].(string); ok {
		c.LastStatus = v
	}
	if v, ok := patch["lastError"].(string); ok {
		c.LastError = v
	}
	if v, ok := patch["lastIp"].(string); ok {
		c.LastIP = v
	}
	if v, ok := patch["enabled"].(bool); ok {
		c.Enabled = v
	}
	if persist {
		_ = s.saveLocked()
	}
	out := *c
	if out.InstanceID == "" {
		_, out.InstanceID = splitInstanceKey(id)
	}
	return &out
}

func (s *Store) DeleteDDNS(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.state.DDNS, id)
	_ = s.saveLocked()
}

func (s *Store) MoveDDNS(oldID, newID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.state.DDNS[oldID]; ok {
		_, raw := splitInstanceKey(newID)
		c.InstanceID = raw
		s.state.DDNS[newID] = c
		delete(s.state.DDNS, oldID)
		_ = s.saveLocked()
	}
}

// ---------- Cloudflare（全局凭证）----------

// PublicCF 返回不含 API Key 的 Cloudflare 配置视图。
func (s *Store) PublicCF() *CFConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.state.CF == nil {
		return &CFConfig{}
	}
	out := *s.state.CF
	out.Enc = Blob{}
	out.Configured = s.state.CF.Enc.IV != ""
	return &out
}

// SetCF 更新 Cloudflare 凭证；apiKey 留空 = 保留原 Key。
func (s *Store) SetCF(cfg map[string]any) (*CFConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.state.CF
	if cur == nil {
		cur = &CFConfig{}
		s.state.CF = cur
	}
	if v, ok := cfg["email"].(string); ok {
		cur.Email = v
	}
	if v, ok := cfg["zoneId"].(string); ok {
		cur.ZoneID = v
	}
	if v, ok := cfg["zoneName"].(string); ok {
		cur.ZoneName = v
	}
	if v, ok := cfg["apiKey"].(string); ok && v != "" {
		cur.Enc = encrypt(v, s.encKey)
	}
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	out := *cur
	out.Configured = cur.Enc.IV != ""
	out.Enc = Blob{}
	return &out, nil
}

// CFKey 解密 Cloudflare API Key / Token（仅在内存中使用）。
func (s *Store) CFKey() (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.state.CF == nil || s.state.CF.Enc.IV == "" {
		return "", errors.New("未配置 Cloudflare API Key")
	}
	return decrypt(s.state.CF.Enc, s.encKey)
}

// ---------- Telegram 通知（全局单例）----------

// PublicTG 返回不含 Bot Token 的通知配置视图。
func (s *Store) PublicTG() *TGConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.state.TG == nil {
		return &TGConfig{LowCredit: 10, ExpireWarnDays: 3, PromoRemainPercent: 10, PromoRunwayDays: 5}
	}
	out := *s.state.TG
	out.Configured = s.state.TG.Enc.IV != ""
	out.Enc = Blob{}
	return &out
}

// SetTG 更新通知配置；botToken 留空 = 保留原 Token（只改其他字段）。
func (s *Store) SetTG(cfg map[string]any) (*TGConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.state.TG
	if cur == nil {
		cur = &TGConfig{LowCredit: 10, ExpireWarnDays: 3, PromoRemainPercent: 10, PromoRunwayDays: 5}
		s.state.TG = cur
	}
	if v, ok := cfg["chatId"].(string); ok {
		cur.ChatID = v
	}
	if v, ok := cfg["enabled"].(bool); ok {
		cur.Enabled = v
	}
	if v, ok := cfg["lowCredit"].(float64); ok && v >= 0 {
		cur.LowCredit = v
	}
	if v, ok := cfg["expireWarnDays"].(float64); ok {
		n := int(v)
		if n < 1 {
			n = 1
		}
		if n > 30 {
			n = 30
		}
		cur.ExpireWarnDays = n
	}
	if v, ok := cfg["promoRemainPercent"].(float64); ok && v > 0 {
		if v > 100 {
			v = 100
		}
		cur.PromoRemainPercent = v
	}
	if v, ok := cfg["promoRunwayDays"].(float64); ok {
		n := int(v)
		if n < 1 {
			n = 1
		}
		if n > 90 {
			n = 90
		}
		cur.PromoRunwayDays = n
	}
	if v, ok := cfg["botToken"].(string); ok && v != "" {
		cur.Enc = encrypt(v, s.encKey)
	}
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	out := *cur
	out.Configured = cur.Enc.IV != ""
	out.Enc = Blob{}
	return &out, nil
}

// TGToken 解密 Bot Token（仅在内存中使用）。
func (s *Store) TGToken() (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.state.TG == nil || s.state.TG.Enc.IV == "" {
		return "", errors.New("未配置 Telegram Bot Token")
	}
	return decrypt(s.state.TG.Enc, s.encKey)
}

// PatchKeyAlert 更新账号的告警节流时间戳（creditTick 专用，锁内读改写）。
func (s *Store) PatchKeyAlert(keyID, field string, at int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Keys {
		if s.state.Keys[i].ID != keyID {
			continue
		}
		switch field {
		case "lastCreditAlertAt":
			s.state.Keys[i].LastCreditAlertAt = at
		case "lastExpireAlertAt":
			s.state.Keys[i].LastExpireAlertAt = at
		case "lastPromoAlertAt":
			s.state.Keys[i].LastPromoAlertAt = at
		}
		_ = s.saveLocked()
		return
	}
}

// ---------- 账号替换（替代 Token）----------

// SetKeyReplacement 为账号配置替代 Token（加密落盘）。token 留空 = 清除。
func (s *Store) SetKeyReplacement(keyID, token string) error {
	token = strings.TrimSpace(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Keys {
		if s.state.Keys[i].ID != keyID {
			continue
		}
		k := &s.state.Keys[i]
		if token == "" {
			k.ReplacementEnc = Blob{}
		} else {
			k.ReplacementEnc = encrypt(token, s.encKey)
		}
		k.PendingReplace = false
		return s.saveLocked()
	}
	return errors.New("账号不存在")
}

// SetKeyPendingReplace 设置/清除挂起迁移标记（账号不可用但暂无替代 Token）。
func (s *Store) SetKeyPendingReplace(keyID string, pending bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Keys {
		if s.state.Keys[i].ID != keyID {
			continue
		}
		s.state.Keys[i].PendingReplace = pending
		return s.saveLocked()
	}
	return errors.New("账号不存在")
}

// GetKey 取账号（副本）。找不到返回错误。
func (s *Store) GetKey(keyID string) (*Key, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := range s.state.Keys {
		if s.state.Keys[i].ID == keyID {
			k := s.state.Keys[i]
			return &k, nil
		}
	}
	return nil, errors.New("账号不存在")
}

// SetKeyPromoExpire 设置赠金到期时间（UnixMilli）。
// 调用方负责保证不覆盖手登记值（monitor 推算仅在未登记时写入）。
func (s *Store) SetKeyPromoExpire(keyID string, ts int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Keys {
		if s.state.Keys[i].ID != keyID {
			continue
		}
		s.state.Keys[i].PromoExpireAt = ts
		return s.saveLocked()
	}
	return errors.New("账号不存在")
}

// SetKeyPromoTotal 设置赠金总额（美元）。
// 调用方负责保证不覆盖手登记值（monitor 推算仅在未登记时写入）。
func (s *Store) SetKeyPromoTotal(keyID string, total float64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Keys {
		if s.state.Keys[i].ID != keyID {
			continue
		}
		s.state.Keys[i].PromoTotal = total
		return s.saveLocked()
	}
	return errors.New("账号不存在")
}

// GetKeyReplacement 解密替代 Token（仅在内存中使用）。
func (s *Store) GetKeyReplacement(keyID string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, k := range s.state.Keys {
		if k.ID == keyID {
			if k.ReplacementEnc.IV == "" {
				return "", errors.New("该账号未配置替代 Token")
			}
			return decrypt(k.ReplacementEnc, s.encKey)
		}
	}
	return "", errors.New("账号不存在")
}

// AdoptReplacementAsKey 把替代 Token 提升为正式 Key（迁移完成后调用）：
// 新实例由此账号管理，实例列表/健康检测都能覆盖到。返回新 Key 的公开投影。
func (s *Store) AdoptReplacementAsKey(keyID string) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Keys {
		if s.state.Keys[i].ID != keyID {
			continue
		}
		k := &s.state.Keys[i]
		if k.ReplacementEnc.IV == "" {
			return nil, errors.New("该账号未配置替代 Token")
		}
		token, err := decrypt(k.ReplacementEnc, s.encKey)
		if err != nil {
			return nil, err
		}
		label := k.Label
		if label == "" {
			label = "****" + k.Tail
		}
		if !strings.Contains(label, "替代") {
			label += "（替代）"
		}
		nk := Key{
			ID: newID(), OwnerID: k.OwnerID, Provider: k.Provider, Label: label,
			Enc:       encrypt(token, s.encKey),
			CreatedAt: time.Now().UnixMilli(),
		}
		if len(token) >= 4 {
			nk.Tail = token[len(token)-4:]
		} else {
			nk.Tail = token
		}
		s.state.Keys = append(s.state.Keys, nk)
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
		return s.publicKeyLocked(&nk), nil
	}
	return nil, errors.New("账号不存在")
}

// InvalidateKey 作废账号：清空主 Token 与替代 Token 密文，标记作废时间。
func (s *Store) InvalidateKey(keyID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Keys {
		if s.state.Keys[i].ID != keyID {
			continue
		}
		k := &s.state.Keys[i]
		k.Enc = Blob{}
		k.ReplacementEnc = Blob{}
		k.Invalidated = true
		k.InvalidatedAt = time.Now().UnixMilli()
		k.PendingReplace = false
		// 清空该账号的实例缓存：实例已迁走，留着会让实例列表继续显示旧账号下的机
		delete(s.state.Caches, keyID)
		_ = s.saveLocked()
		return
	}
}

// ---------- 事件日志 ----------

func (s *Store) AddEvent(eventType, level, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.Events = append([]Event{{
		ID: newID(), At: time.Now().UnixMilli(),
		Type: eventType, Level: level, Message: message,
	}}, s.state.Events...)
	if len(s.state.Events) > 300 {
		s.state.Events = s.state.Events[:300]
	}
	_ = s.saveLocked()
}

func (s *Store) ListEvents(limit int) []Event {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if limit <= 0 || limit > len(s.state.Events) {
		limit = len(s.state.Events)
	}
	out := make([]Event, limit)
	copy(out, s.state.Events[:limit])
	return out
}

// ---------- Session 签名 ----------

func (s *Store) SignSession(payload map[string]any) string {
	body, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	bodyB64 := base64.RawURLEncoding.EncodeToString(body)
	mac := hmac.New(sha256.New, s.sessionKey[:])
	mac.Write([]byte(bodyB64))
	return bodyB64 + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Store) VerifySession(token string) map[string]any {
	if token == "" {
		return nil
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return nil
	}
	body, mac := parts[0], parts[1]
	expected := hmac.New(sha256.New, s.sessionKey[:])
	expected.Write([]byte(body))
	expectB64 := base64.RawURLEncoding.EncodeToString(expected.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(mac), []byte(expectB64)) != 1 {
		return nil
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return nil
	}
	var payload struct {
		UID string `json:"uid"`
		Exp int64  `json:"exp"`
	}
	if err := json.Unmarshal(payloadBytes, &payload); err != nil {
		return nil
	}
	if payload.Exp == 0 || payload.Exp < time.Now().UnixMilli() {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := range s.state.Users {
		if s.state.Users[i].ID == payload.UID {
			return s.publicUserLocked(&s.state.Users[i])
		}
	}
	return nil
}
