package tests

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
)

// MockCloudflare 是极简 Cloudflare API mock（DDNS 同步测试用）。
// 记录 DNS 记录查询/写入次数，供断言「IP 未变时跳过同步」。
type MockCloudflare struct {
	srv      *http.Server
	baseURL  string
	mu       sync.Mutex
	records  map[string]map[string]map[string]any // zoneID → name → record
	gets     atomic.Int64
	writes   atomic.Int64
	lastZone atomic.Value // 最近操作的 Zone ID（string）
}

func NewMockCloudflare() *MockCloudflare {
	return &MockCloudflare{records: map[string]map[string]map[string]any{}}
}

func (m *MockCloudflare) Start() string {
	mux := http.NewServeMux()
	mux.HandleFunc("/client/v4/zones", m.handleZones)
	mux.HandleFunc("/client/v4/zones/", m.handleRecords)
	m.srv = &http.Server{Handler: mux}
	ln, err := netListen("127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	m.baseURL = "http://" + ln.Addr().String() + "/client/v4"
	go m.srv.Serve(ln)
	return m.baseURL
}

func (m *MockCloudflare) Close() {
	if m.srv != nil {
		m.srv.Close()
	}
}

// Gets 返回 DNS 记录查询次数；Writes 返回写入（PUT/POST）次数。
func (m *MockCloudflare) Gets() int64   { return m.gets.Load() }
func (m *MockCloudflare) Writes() int64 { return m.writes.Load() }

// LastZone 返回最近一次 DNS 记录操作的 Zone ID（断言「用了哪个 Zone」）。
func (m *MockCloudflare) LastZone() string {
	if s, ok := m.lastZone.Load().(string); ok {
		return s
	}
	return ""
}

func (m *MockCloudflare) handleZones(w http.ResponseWriter, r *http.Request) {
	writeJSON2(w, 200, map[string]any{"success": true, "result": []map[string]any{
		{"id": "zone-1", "name": "example.com"},
	}})
}

func (m *MockCloudflare) handleRecords(w http.ResponseWriter, r *http.Request) {
	// /zones/{zone}/dns_records
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/client/v4/zones/"), "/")
	if len(parts) != 2 || parts[1] != "dns_records" {
		writeJSON2(w, 404, map[string]string{"error": "Not found"})
		return
	}
	zoneID, name := parts[0], r.URL.Query().Get("name")
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastZone.Store(zoneID)
	switch r.Method {
	case "GET":
		m.gets.Add(1)
		rec, ok := m.records[zoneID][name]
		if !ok {
			writeJSON2(w, 200, map[string]any{"success": true, "result": []any{}})
			return
		}
		writeJSON2(w, 200, map[string]any{"success": true, "result": []any{rec}})
	case "PUT", "POST":
		m.writes.Add(1)
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		if m.records[zoneID] == nil {
			m.records[zoneID] = map[string]map[string]any{}
		}
		if id, _ := b["id"].(string); id == "" {
			b["id"] = "rec-" + itoa(int(m.writes.Load()))
		}
		m.records[zoneID][name] = b
		writeJSON2(w, 200, map[string]any{"success": true, "result": b})
	default:
		writeJSON2(w, 405, map[string]string{"error": "Method not allowed"})
	}
}
