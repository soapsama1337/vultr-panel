// Package store 持久化层：
//   - 单文件 JSON（原子写 + 0600），结构为 version 2
//   - AES-256-GCM 加密 API Key / 开机脚本 / 初始 root 密码；scrypt 哈希密码
//   - 用户 / 权限组 / 多账号聚合 / 实例缓存 / 选项缓存 / 自愈 / 账号组 / 事件
//
// 与 Node 版 wire 格式保持兼容（AES-GCM 的 iv/tag/data base64、scrypt 参数、
// session 签名），state.json 可从 v1 迁移到 v2。
package store

import (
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

// Key 是一条 Vultr API Key，Token 用 AES-256-GCM 加密落盘，只回显尾 4 位。
type Key struct {
	ID        string `json:"id"`
	OwnerID   string `json:"ownerId"`
	Label     string `json:"label"`
	Enc       Blob   `json:"enc"`
	Tail      string `json:"tail"`
	CreatedAt int64  `json:"createdAt"`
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
	OsID            int      `json:"osId"`
	MainIP          string   `json:"mainIp"`
	V4              string   `json:"v4"`
	V6              string   `json:"v6"`
	DefaultPassword string   `json:"defaultPassword"`
	VcpuCount       int      `json:"vcpuCount"`
	Ram             int      `json:"ram"`
	Disk            int      `json:"disk"`
	Tags            []string `json:"tags"`
	DateCreated     string   `json:"dateCreated"`
	FirewallGroupID string   `json:"firewallGroupId"`
	Features        []string `json:"features"`
	// 以下字段仅用于 API 响应；缓存写入时保持零值。
	SSHCommand  string `json:"sshCommand,omitempty"`
	KeyID       string `json:"keyId,omitempty"`
	KeyLabel    string `json:"keyLabel,omitempty"`
	HasPassword bool   `json:"hasPassword,omitempty"`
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

type RegionOption struct {
	ID        string `json:"id"`
	City      string `json:"city"`
	Country   string `json:"country"`
	Continent string `json:"continent"`
}

type PlanOption struct {
	ID        string   `json:"id"`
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

// Quarantine 记录账号组内被隔离（已替换）的故障账号。
type AccountGroup struct {
	ID               string           `json:"id"`
	Name             string           `json:"name"`
	KeyIDs           []string         `json:"keyIds"`
	Enabled          bool             `json:"enabled"`
	BalanceThreshold float64          `json:"balanceThreshold"`
	Target           map[string]any   `json:"target"`
	Quarantined      map[string]int64 `json:"quarantined"`
	LastCheckAt      int64            `json:"lastCheckAt"`
	LastStatus       string           `json:"lastStatus"`
}

type Event struct {
	ID      string `json:"id"`
	At      int64  `json:"at"`
	Type    string `json:"type"`
	Level   string `json:"level"`
	Message string `json:"message"`
}

type State struct {
	Version       int                        `json:"version"`
	Groups        []Group                    `json:"groups"`
	Users         []User                     `json:"users"`
	Keys          []Key                      `json:"keys"`
	Caches        map[string]*InstanceCache  `json:"caches"`
	Options       *Options                   `json:"options"`
	Scripts       map[string]string          `json:"scripts"`
	Passwords     map[string]Blob            `json:"passwords"`
	SelfHeal      map[string]*SelfHealConfig `json:"selfHeal"`
	AccountGroups []AccountGroup             `json:"accountGroups"`
	Events        []Event                    `json:"events"`
}

// v1 是 Node 版的 state.json 顶层字段（用于迁移）。
type v1State struct {
	Version       int                        `json:"version"`
	Groups        []Group                    `json:"groups"`
	Users         []User                     `json:"users"`
	Keys          []Key                      `json:"keys"`
	Cache         map[string]*InstanceCache  `json:"cache"`
	Caches        map[string]*InstanceCache  `json:"caches"`
	Options       *Options                   `json:"options"`
	Scripts       map[string]string          `json:"scripts"`
	Passwords     map[string]Blob            `json:"passwords"`
	SelfHeal      map[string]*SelfHealConfig `json:"selfHeal"`
	AccountGroups []AccountGroup             `json:"accountGroups"`
	Events        []Event                    `json:"events"`
}

func emptyState() *State {
	groups := make([]Group, len(builtinGroups))
	copy(groups, builtinGroups)
	return &State{
		Version:       2,
		Groups:        groups,
		Users:         []User{},
		Keys:          []Key{},
		Caches:        map[string]*InstanceCache{},
		Scripts:       map[string]string{},
		Passwords:     map[string]Blob{},
		SelfHeal:      map[string]*SelfHealConfig{},
		AccountGroups: []AccountGroup{},
		Events:        []Event{},
	}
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
	s.AccountGroups = old.AccountGroups
	if s.AccountGroups == nil {
		s.AccountGroups = []AccountGroup{}
	}
	s.Events = old.Events
	if s.Events == nil {
		s.Events = []Event{}
	}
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
			if st.Users == nil {
				st.Users = []User{}
			}
			if st.Keys == nil {
				st.Keys = []Key{}
			}
			if st.AccountGroups == nil {
				st.AccountGroups = []AccountGroup{}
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

func (s *Store) AddKey(ownerID, label, apiKey string) (map[string]any, error) {
	apiKey = trimSpace(apiKey)
	if apiKey == "" {
		return nil, errors.New("API Key 不能为空")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := Key{
		ID: newID(), OwnerID: ownerID, Label: trimSpace(label),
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
	s.state.Keys = append(s.state.Keys, k)
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return map[string]any{"id": k.ID, "label": k.Label, "tail": k.Tail, "ownerId": k.OwnerID}, nil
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

func (s *Store) GetOptions() *Options {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state.Options
}

func (s *Store) SetOptions(o *Options) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o.FetchedAt = time.Now().UnixMilli()
	s.state.Options = o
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
	if out.InstanceID == "" {
		out.InstanceID = id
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
		if cp.InstanceID == "" {
			cp.InstanceID = id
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
		cur = &SelfHealConfig{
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
		out.InstanceID = id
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
		s.state.SelfHeal[id] = &SelfHealConfig{InstanceID: id}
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
		out.InstanceID = id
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
		s.state.SelfHeal[newID] = c
		delete(s.state.SelfHeal, oldID)
		_ = s.saveLocked()
	}
}

// ---------- 账号组（故障替换）----------

func (s *Store) ListAccountGroups() []AccountGroup {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]AccountGroup, len(s.state.AccountGroups))
	copy(out, s.state.AccountGroups)
	return out
}

func (s *Store) GetAccountGroup(id string) *AccountGroup {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := range s.state.AccountGroups {
		if s.state.AccountGroups[i].ID == id {
			return &s.state.AccountGroups[i]
		}
	}
	return nil
}

func (s *Store) CreateAccountGroup(data map[string]any) (*AccountGroup, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := AccountGroup{
		ID:               newID(),
		Name:             "未命名组",
		Enabled:          true,
		BalanceThreshold: 5,
		Target:           map[string]any{},
		Quarantined:      map[string]int64{},
		LastStatus:       "未检测",
	}
	if v, ok := data["name"].(string); ok && v != "" {
		g.Name = v
	}
	if v, ok := data["keyIds"].([]any); ok {
		g.KeyIDs = make([]string, 0, len(v))
		for _, kid := range v {
			if ks, ok := kid.(string); ok {
				g.KeyIDs = append(g.KeyIDs, ks)
			}
		}
	}
	if v, ok := data["enabled"].(bool); ok {
		g.Enabled = v
	}
	if v, ok := data["balanceThreshold"].(float64); ok {
		g.BalanceThreshold = v
	}
	if v, ok := data["target"].(map[string]any); ok {
		g.Target = v
	}
	s.state.AccountGroups = append(s.state.AccountGroups, g)
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	out := g
	return &out, nil
}

func (s *Store) UpdateAccountGroup(id string, data map[string]any) (*AccountGroup, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.AccountGroups {
		if s.state.AccountGroups[i].ID != id {
			continue
		}
		g := &s.state.AccountGroups[i]
		for _, k := range []string{"name", "keyIds", "enabled", "balanceThreshold", "target"} {
			if v, ok := data[k]; ok {
				switch k {
				case "name":
					if vs, ok := v.(string); ok {
						g.Name = vs
					}
				case "keyIds":
					if vs, ok := v.([]any); ok {
						g.KeyIDs = g.KeyIDs[:0]
						for _, kid := range vs {
							if ks, ok := kid.(string); ok {
								g.KeyIDs = append(g.KeyIDs, ks)
							}
						}
					}
				case "enabled":
					if vs, ok := v.(bool); ok {
						g.Enabled = vs
					}
				case "balanceThreshold":
					if vs, ok := v.(float64); ok {
						g.BalanceThreshold = vs
					}
				case "target":
					if vs, ok := v.(map[string]any); ok {
						g.Target = vs
					}
				}
			}
		}
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
		out := *g
		return &out, nil
	}
	return nil, errors.New("账号组不存在")
}

// PatchAccountGroup 在锁内读-改-写账号组（监测循环等路径禁止拿
// GetAccountGroup 指针在锁外修改再 Save，那会与 HTTP handler 并发竞争）。
// patch 支持：lastCheckAt(float64)、lastStatus(string)、quarantineAdd(map[string]int64 合并)。
func (s *Store) PatchAccountGroup(id string, patch map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.AccountGroups {
		if s.state.AccountGroups[i].ID != id {
			continue
		}
		g := &s.state.AccountGroups[i]
		if v, ok := patch["lastCheckAt"].(float64); ok {
			g.LastCheckAt = int64(v)
		}
		if v, ok := patch["lastStatus"].(string); ok {
			g.LastStatus = v
		}
		if add, ok := patch["quarantineAdd"].(map[string]int64); ok && len(add) > 0 {
			if g.Quarantined == nil {
				g.Quarantined = map[string]int64{}
			}
			for kid, at := range add {
				g.Quarantined[kid] = at
			}
		}
		return s.saveLocked()
	}
	return errors.New("账号组不存在")
}

func (s *Store) DeleteAccountGroup(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := -1
	for j := range s.state.AccountGroups {
		if s.state.AccountGroups[j].ID == id {
			i = j
			break
		}
	}
	if i < 0 {
		return errors.New("账号组不存在")
	}
	s.state.AccountGroups = append(s.state.AccountGroups[:i], s.state.AccountGroups[i+1:]...)
	return s.saveLocked()
}

func (s *Store) ResetQuarantine(id, keyID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.AccountGroups {
		if s.state.AccountGroups[i].ID != id {
			continue
		}
		g := &s.state.AccountGroups[i]
		if keyID != "" {
			delete(g.Quarantined, keyID)
		} else {
			g.Quarantined = map[string]int64{}
		}
		return s.saveLocked()
	}
	return errors.New("账号组不存在")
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
