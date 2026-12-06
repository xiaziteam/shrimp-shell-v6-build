package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSignRequestMatchesServerScheme：客户端签名必须与账号服务端 auth.Sign 逐字同构。
//
// sig = HMAC-SHA256(api_key, "METHOD|path|account_id|ts|sha256(raw_body)")
// 这条链路一旦对不上，服务端一律 401 ERR_BAD_SIGNATURE，激活后所有心跳/刷新全废。
func TestSignRequestMatchesServerScheme(t *testing.T) {
	body := []byte(`{"session_id":"acct-1"}`)
	req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:18443/v1/session/heartbeat", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	const apiKey = "secret-key"
	const acctID = "acct-1"
	signRequest(req, apiKey, acctID, body)

	gotTS := req.Header.Get("X-Sign-Timestamp")
	gotSig := req.Header.Get("X-Signature")
	gotKey := req.Header.Get("X-API-Key")
	gotAcct := req.Header.Get("X-Account-Id")

	if gotKey != apiKey {
		t.Errorf("X-API-Key 不对：%q", gotKey)
	}
	if gotAcct != acctID {
		t.Errorf("X-Account-Id 不对：%q", gotAcct)
	}
	if gotTS == "" {
		t.Fatal("X-Sign-Timestamp 为空")
	}
	if len(gotTS) != len("2006-01-02T15:04:05+00:00") {
		t.Errorf("时间戳格式长度不对（应为 25 字符的 +00:00 家族）：%q", gotTS)
	}

	// 独立复算一遍签名，确认客户端算的与服务端算法一致
	bh := sha256.Sum256(body)
	input := "POST" + "|" + "/v1/session/heartbeat" + "|" + acctID + "|" + gotTS + "|" + hex.EncodeToString(bh[:])
	mac := hmac.New(sha256.New, []byte(apiKey))
	mac.Write([]byte(input))
	want := hex.EncodeToString(mac.Sum(nil))
	if gotSig != want {
		t.Errorf("签名不一致\n got=%s\nwant=%s", gotSig, want)
	}
}

// TestActivateWritesLocalStateWithoutLeakingCode：激活必须把激活态落到本机 0600 文件，
// 且激活码本身不落盘（用完即弃，避免码长期留存在磁盘上）。
func TestActivateWritesLocalStateWithoutLeakingCode(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XIEKE_DIR", dir)

	const code = "XE-T4-TEST-0001"
	const uuid = "11111111-2222-3333-4444-555555555555"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/code/activate" {
			t.Errorf("请求路径不对：%s", r.URL.Path)
		}
		var req struct {
			Code          string `json:"code"`
			DeviceID      string `json:"device_id"`
			ClientVersion string `json:"client_version"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Code != code {
			t.Errorf("服务端收到的激活码不对：%q", req.Code)
		}
		if req.DeviceID == "" {
			t.Error("device_id 为空，服务端无法做设备绑定")
		}
		if !strings.HasPrefix(req.DeviceID, "xieke-") {
			t.Errorf("device_id 前缀不对：%q", req.DeviceID)
		}
		w.Header().Set("Content-Type", "application/json")
		// 必须用账号服务真实的外壳 {"ok":true,"data":{...}}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"data": map[string]any{
				"account_id":    "acct-x",
				"api_key":       "api-key-secret",
				"expires_at":    "2030-01-01T00:00:00Z",
				"device_branch": "bind",
				"tunnel_config": map[string]any{
					"server": "154.36.187.208:20443",
					"uuid":   uuid,
				},
			},
		})
	}))
	defer srv.Close()

	if err := cmdActivate([]string{code, "--server", srv.URL}); err != nil {
		t.Fatalf("激活失败：%v", err)
	}

	// 激活态文件存在、权限 0600
	af := filepath.Join(dir, "account.json")
	st, err := os.Stat(af)
	if err != nil {
		t.Fatalf("激活态文件没落盘：%v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("激活态文件权限应为 0600，实际 %v", st.Mode().Perm())
	}

	b, err := os.ReadFile(af)
	if err != nil {
		t.Fatal(err)
	}
	var got accountFile
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.APIKey != "api-key-secret" {
		t.Errorf("api_key 没落盘：%q", got.APIKey)
	}
	if got.UUID != uuid {
		t.Errorf("uuid 不对：%q", got.UUID)
	}
	if got.AccountID != "acct-x" {
		t.Errorf("account_id 不对：%q", got.AccountID)
	}
	// 激活码用完即弃：不得留在磁盘上
	if strings.Contains(string(b), code) {
		t.Errorf("激活码不该落盘到 %s（用完即弃）", af)
	}

	// 线路库与配置已写好，能直接起
	if _, err := os.Stat(filepath.Join(dir, "shrimp-lines.json")); err != nil {
		t.Errorf("线路库没落盘：%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); err != nil {
		t.Errorf("config.json 没落盘：%v", err)
	}
}

// TestActivateServerErrorSurfacesCode：服务端报错时必须把错误码带出来，
// 且不能把请求里的凭证回显。
func TestActivateServerErrorSurfacesCode(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XIEKE_DIR", dir)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":      false,
			"error":   "ERR_CODE_REVOKED",
			"message": "激活码已吊销",
		})
	}))
	defer srv.Close()

	err := cmdActivate([]string{"XE-T4-REVOKED", "--server", srv.URL})
	if err == nil {
		t.Fatal("服务端 403 时应报错")
	}
	if !strings.Contains(err.Error(), "ERR_CODE_REVOKED") {
		t.Errorf("错误信息里应带服务端错误码，实际：%v", err)
	}
	// 失败时不该留下激活态文件
	if _, statErr := os.Stat(filepath.Join(dir, "account.json")); statErr == nil {
		t.Error("激活失败却落了 account.json")
	}
}

// TestMaskUUIDDoesNotLeakFull：回显 uuid 必须打码。
func TestMaskUUIDDoesNotLeakFull(t *testing.T) {
	u := "841bb419-9a76-552a-5fe6-3e9b116a7b98"
	m := maskUUID(u)
	if strings.Contains(m, u) {
		t.Errorf("打码后仍含完整 uuid：%q", m)
	}
	if !strings.HasPrefix(m, "841bb4") {
		t.Errorf("打码应保留头部：%q", m)
	}
	if !strings.HasSuffix(m, "7b98") {
		t.Errorf("打码应保留尾部：%q", m)
	}
}

// TestSplitHostPort：节点地址解析，含 IPv6 方括号。
func TestSplitHostPort(t *testing.T) {
	cases := []struct {
		in      string
		host    string
		port    int
		wantErr bool
	}{
		{"154.36.187.208:20443", "154.36.187.208", 20443, false},
		{"[2001:db8::1]:443", "2001:db8::1", 443, false},
		{"154.36.187.208", "", 0, true},
		{"154.36.187.208:0", "", 0, true},
		{"154.36.187.208:abc", "", 0, true},
	}
	for _, c := range cases {
		h, p, err := splitHostPort(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("%q 应报错，实际得到 %s:%d", c.in, h, p)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q 解析失败：%v", c.in, err)
			continue
		}
		if h != c.host || p != c.port {
			t.Errorf("%q → %s:%d，期望 %s:%d", c.in, h, p, c.host, c.port)
		}
	}
}

// TestHeartbeatRequiresActivation：没激活过就报明确错误，不发请求。
func TestHeartbeatRequiresActivation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XIEKE_DIR", dir)
	err := cmdHeartbeat(nil)
	if err == nil {
		t.Fatal("未激活时心跳应报错")
	}
	if !strings.Contains(err.Error(), "激活") {
		t.Errorf("错误信息应提示先激活，实际：%v", err)
	}
}

// TestApplyTunnelPlainVLESSDowngradesReality：服务端下发纯 VLESS 节点（无 Reality 公钥）时，
// 生成的配置必须把 security 降回 none 并去掉 realitySettings。
//
// 真实故障（2026-12-06 部署手册逐字验证时发现）：RenderConfig 默认按 Reality 渲染，
// 于是 activate 产出「reality + 空 publicKey + serverName=example.invalid」的坏配置 ——
// xray 起不来或连不上。这条守住降级逻辑。
func TestApplyTunnelPlainVLESSDowngradesReality(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XIEKE_DIR", dir)

	tunnel := tunnelConfig{Server: "154.36.187.208:20443", UUID: "11111111-2222-3333-4444-555555555555"}
	if err := applyTunnelToLocal(tunnel); err != nil {
		t.Fatalf("applyTunnelToLocal 失败：%v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Outbounds []struct {
			Tag            string         `json:"tag"`
			StreamSettings map[string]any `json:"streamSettings"`
		} `json:"outbounds"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, o := range doc.Outbounds {
		if o.Tag != "proxy" {
			continue
		}
		found = true
		if o.StreamSettings["security"] != "none" {
			t.Errorf("纯 VLESS 节点 security 应为 none，实际 %v", o.StreamSettings["security"])
		}
		if _, ok := o.StreamSettings["realitySettings"]; ok {
			t.Errorf("纯 VLESS 节点不该带 realitySettings：%v", o.StreamSettings)
		}
	}
	if !found {
		t.Fatal("config.json 里没有 proxy 出口")
	}
}

// TestApplyTunnelRealityKeepsReality：有 Reality 公钥时必须保持 reality。
func TestApplyTunnelRealityKeepsReality(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XIEKE_DIR", dir)
	tunnel := tunnelConfig{
		Server:    "tokyo.locatenotify.online:443",
		UUID:      "11111111-2222-3333-4444-555555555555",
		SNI:       "www.cloudflare.com",
		PublicKey: "hYf-sjRqrxll8SK-lxKuKHM7kwax2Ykzq7R4HPXHJDk",
		ShortID:   "6ba85179e30d4fc2",
	}
	if err := applyTunnelToLocal(tunnel); err != nil {
		t.Fatalf("applyTunnelToLocal 失败：%v", err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "config.json"))
	var doc struct {
		Outbounds []struct {
			Tag            string         `json:"tag"`
			StreamSettings map[string]any `json:"streamSettings"`
		} `json:"outbounds"`
	}
	_ = json.Unmarshal(b, &doc)
	for _, o := range doc.Outbounds {
		if o.Tag == "proxy" {
			if o.StreamSettings["security"] != "reality" {
				t.Errorf("有公钥时 security 应为 reality，实际 %v", o.StreamSettings["security"])
			}
			if _, ok := o.StreamSettings["realitySettings"]; !ok {
				t.Error("有公钥时必须保留 realitySettings")
			}
		}
	}
}
