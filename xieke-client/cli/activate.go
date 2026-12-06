// 激活流程客户端（T4：把 account-client 的能力内联到各端 xieke）。
//
// 为什么内联而不是引 Rust account-client：V6 架构已收敛为「单一 Go 内核 + 各端薄入口」，
// 激活是每个端都要跑的能力，不能让 Windows/Linux/安卓为了激活再多带一门 Rust。
// 签名算法与 account-client 逐字一致（见 xieke-account-srv/internal/auth/auth.go）：
//
//	sig = HMAC-SHA256(api_key, "METHOD|path|account_id|ts|sha256(raw_body)")
//	ts  = RFC3339 家族，服务端接受 "2006-01-02T15:04:05+00:00" 与 RFC3339
//	头  = X-API-Key / X-Account-Id / X-Sign-Timestamp / X-Signature
//
// 凭证边界（三条硬线）：
//  1. api_key 只在激活那一次由服务端返回，服务端只存 sha256；
//     客户端落盘到 ~/.xieke/account.json（0600），**永不进包、永不进 git、永不上报**。
//  2. 激活码本身不落盘（只用来换 uuid），用完即弃。
//  3. uuid 落到 ~/.xieke/config.json（0600），本机自用。

package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// accountFile 是本机激活态文件（api_key + account_id + uuid）。
// 只存本机，权限 0600。
type accountFile struct {
	AccountID string `json:"account_id"`
	APIKey    string `json:"api_key"`
	UUID      string `json:"uuid"`
	Server    string `json:"server"`
	ExpiresAt string `json:"expires_at"`
	DeviceID  string `json:"device_id"`
	UpdatedAt string `json:"updated_at"`
}

// tunnelConfig 是服务端下发的节点信息（对应 account-srv 的 api.TunnelConfig）。
type tunnelConfig struct {
	Server    string `json:"server"`
	UUID      string `json:"uuid"`
	SNI       string `json:"sni"`
	PublicKey string `json:"public_key"`
	ShortID   string `json:"short_id"`
}

// apiEnvelope 是账号服务统一的响应外壳：{"ok":true,"data":{...}} 或
// {"ok":false,"error":"ERR_xxx","message":"..."}。
type apiEnvelope struct {
	OK      bool            `json:"ok"`
	Data    json.RawMessage `json:"data"`
	Error   string          `json:"error"`
	Message string          `json:"message"`
}

type activateResponse struct {
	AccountID string       `json:"account_id"`
	APIKey    string       `json:"api_key"`
	ExpiresAt string       `json:"expires_at"`
	Tunnel    tunnelConfig `json:"tunnel_config"`
	Branch    string       `json:"device_branch"`
}

// accountEndpoint 默认指向本机账号服务；跨机部署可用 --server 或 XIEKE_ACCOUNT_SERVER 覆盖。
func accountEndpoint() string {
	if s := strings.TrimSpace(os.Getenv("XIEKE_ACCOUNT_SERVER")); s != "" {
		return strings.TrimRight(s, "/")
	}
	return "http://127.0.0.1:18443"
}

// accountPath 是本机激活态文件路径。
func accountPath() string { return pathOf("account.json") }

// deviceID 是本机稳定标识：用既有的 fingerprint()（各端实现同构），
// 保证「同一台机器 = 同一个 device_id」，服务端据此做 device 绑定。
func deviceID() string { return "xieke-" + fingerprint() }

// signRequest 给带签名的请求加头（与 account-client / 服务端 auth 逐字同构）。
func signRequest(req *http.Request, apiKey, accountID string, body []byte) {
	bh := sha256.Sum256(body)
	ts := time.Now().UTC().Format("2006-01-02T15:04:05+00:00")
	input := strings.ToUpper(req.Method) + "|" + req.URL.Path + "|" + accountID + "|" +
		ts + "|" + hex.EncodeToString(bh[:])
	mac := hmac.New(sha256.New, []byte(apiKey))
	mac.Write([]byte(input))
	req.Header.Set("X-API-Key", apiKey)
	req.Header.Set("X-Account-Id", accountID)
	req.Header.Set("X-Sign-Timestamp", ts)
	req.Header.Set("X-Signature", hex.EncodeToString(mac.Sum(nil)))
}

// cmdActivate 执行激活：激活码 → 服务端换 uuid + api_key → 落到本机。
// 用法：
//
//	xieke activate <激活码>                 用默认账号服务地址
//	xieke activate <激活码> --server URL    指定账号服务地址
//
// 幂等：同机重复激活走服务端 reentry 分支，uuid 不变，api_key 轮换（旧 key 立即失效）。
func cmdActivate(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("用法：xieke activate <激活码> [--server URL]")
	}
	code := strings.TrimSpace(args[0])
	if code == "" {
		return fmt.Errorf("激活码为空")
	}
	base := accountEndpoint()
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--server":
			if i+1 >= len(args) {
				return fmt.Errorf("--server 后面要跟地址")
			}
			base = strings.TrimRight(args[i+1], "/")
			i++
		}
	}

	// 激活码不落盘、不进日志、不进 shell 历史回显
	body, err := json.Marshal(map[string]string{
		"code":           code,
		"device_id":      deviceID(),
		"client_version": Version,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, base+"/v1/code/activate", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("连账号服务失败（%s）：%w", base, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("激活失败（HTTP %d）：%s", resp.StatusCode, summarizeAPIError(raw))
	}
	var env apiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("账号服务返回体解析失败：%w", err)
	}
	if !env.OK {
		return fmt.Errorf("激活失败：%s %s", env.Error, env.Message)
	}
	var out activateResponse
	if err := json.Unmarshal(env.Data, &out); err != nil {
		return fmt.Errorf("账号服务返回体解析失败：%w", err)
	}
	if out.Tunnel.UUID == "" {
		return fmt.Errorf("账号服务没下发 uuid，激活未完成")
	}

	// 落盘本机激活态（0600）
	af := accountFile{
		AccountID: out.AccountID,
		APIKey:    out.APIKey,
		UUID:      out.Tunnel.UUID,
		Server:    base,
		ExpiresAt: out.ExpiresAt,
		DeviceID:  deviceID(),
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if err := writeAccountFile(af); err != nil {
		return err
	}

	fmt.Printf("✅ 激活成功（分支：%s）\n", out.Branch)
	fmt.Printf("   账号      %s\n", out.AccountID)
	fmt.Printf("   节点      %s\n", out.Tunnel.Server)
	fmt.Printf("   uuid      %s（已写入 %s，权限 0600）\n", maskUUID(out.Tunnel.UUID), accountPath())
	if out.ExpiresAt != "" {
		fmt.Printf("   到期      %s\n", out.ExpiresAt)
	}
	fmt.Printf("   激活态    %s（api_key 只此一份，仅存本机）\n", accountPath())

	// 有节点信息就顺手写进线路库与 config.json，让 start 能直接用
	if err := applyTunnelToLocal(out.Tunnel); err != nil {
		fmt.Printf("⚠️ 节点信息未能写入本地配置：%v\n", err)
		fmt.Printf("   可手工把 uuid 填进 %s 的线路库后再 xieke use <线路>\n", pathOf("shrimp-lines.json"))
	}
	return nil
}

// applyTunnelToLocal 把服务端下发的节点写进线路库 + config.json。
// 凭证（uuid）只落本机 0600 文件。
func applyTunnelToLocal(t tunnelConfig) error {
	if t.Server == "" || t.UUID == "" {
		return fmt.Errorf("节点信息不全")
	}
	host, port, err := splitHostPort(t.Server)
	if err != nil {
		return err
	}
	line := Line{
		Name:        "activated",
		Remark:      "由 xieke activate 写入",
		Address:     host,
		Port:        port,
		UUID:        t.UUID,
		Encryption:  "none",
		Network:     "tcp",
		PublicKey:   t.PublicKey,
		ShortID:     t.ShortID,
		ServerName:  t.SNI,
		Fingerprint: "chrome",
	}
	if line.PublicKey != "" {
		// 有 Reality 公钥就走 reality
		line.Fingerprint = "chrome"
	}
	lines, err := loadLines()
	if err != nil {
		lines = nil // 线路库还没有就新建
	}
	replaced := false
	for i := range lines {
		if lines[i].Name == line.Name {
			lines[i] = line
			replaced = true
			break
		}
	}
	if !replaced {
		lines = append(lines, line)
	}
	if err := writeLinesFile(lines); err != nil {
		return err
	}
	ports := CurrentPorts()
	b, err := RenderConfig(line, ports)
	if err != nil {
		return err
	}
	// RenderConfig 默认按 Reality 出站渲染（V6 客户端整体假设 Reality）。
	// 但服务端可能下发纯 VLESS 节点（没有 Reality 公钥），
	// 这时必须把 security 降回 none 并去掉 realitySettings，
	// 否则会生成「reality + 空 publicKey」的坏配置，xray 启不来 / 连不上。
	if line.PublicKey == "" {
		var doc map[string]any
		if err := json.Unmarshal(b, &doc); err != nil {
			return err
		}
		for _, o := range doc["outbounds"].([]any) {
			om, ok := o.(map[string]any)
			if !ok {
				continue
			}
			if t, _ := om["tag"].(string); t != "proxy" {
				continue
			}
			ss, ok := om["streamSettings"].(map[string]any)
			if !ok {
				continue
			}
			ss["security"] = "none"
			delete(ss, "realitySettings")
		}
		b, err = json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return err
		}
	}
	if err := writeConfigAtomic(b); err != nil {
		return err
	}
	fmt.Printf("   本地配置  已写入线路「activated」并刷新 %s\n", pathOf("config.json"))
	return nil
}

// writeLinesFile 落盘线路库（0600，原子写）。
func writeLinesFile(lines []Line) error {
	if err := os.MkdirAll(dataDir(), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(LinesFile{Lines: lines}, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(pathOf("shrimp-lines.json"), b, 0o600)
}

// cmdHeartbeat 向账号服务报一次心跳（设备在线状态由服务端会话表判定）。
func cmdHeartbeat(args []string) error {
	base := accountEndpoint()
	for i := 0; i < len(args); i++ {
		if args[i] == "--server" && i+1 < len(args) {
			base = strings.TrimRight(args[i+1], "/")
			i++
		}
	}
	af, err := readAccountFile()
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]string{"session_id": af.AccountID})
	req, err := http.NewRequest(http.MethodPost, base+"/v1/session/heartbeat", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	signRequest(req, af.APIKey, af.AccountID, body)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("心跳失败（%s）：%w", base, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("心跳失败（HTTP %d）：%s", resp.StatusCode, summarizeAPIError(raw))
	}
	var env apiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return err
	}
	if !env.OK {
		return fmt.Errorf("心跳失败：%s %s", env.Error, env.Message)
	}
	var out struct {
		Status   string `json:"status"`
		LastSeen string `json:"last_seen_at"`
	}
	_ = json.Unmarshal(env.Data, &out)
	fmt.Printf("心跳 %s（最后在线 %s）\n", out.Status, out.LastSeen)
	return nil
}

// cmdRefresh 用已保存的 api_key 换一份新的隧道配置（uuid 可能已轮换）。
func cmdRefresh(args []string) error {
	base := accountEndpoint()
	for i := 0; i < len(args); i++ {
		if args[i] == "--server" && i+1 < len(args) {
			base = strings.TrimRight(args[i+1], "/")
			i++
		}
	}
	af, err := readAccountFile()
	if err != nil {
		return err
	}
	body := []byte("{}")
	req, err := http.NewRequest(http.MethodPost, base+"/v1/session/refresh", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	signRequest(req, af.APIKey, af.AccountID, body)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("刷新失败（%s）：%w", base, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("刷新失败（HTTP %d）：%s", resp.StatusCode, summarizeAPIError(raw))
	}
	var env apiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return err
	}
	if !env.OK {
		return fmt.Errorf("刷新失败：%s %s", env.Error, env.Message)
	}
	var out struct {
		Tunnel tunnelConfig `json:"tunnel_config"`
	}
	if err := json.Unmarshal(env.Data, &out); err != nil {
		return err
	}
	if out.Tunnel.UUID != "" {
		af.UUID = out.Tunnel.UUID
		af.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		if err := writeAccountFile(af); err != nil {
			return err
		}
		if err := applyTunnelToLocal(out.Tunnel); err != nil {
			fmt.Printf("⚠️ 节点信息未写入本地配置：%v\n", err)
		}
	}
	fmt.Printf("✅ 刷新完成（uuid %s）\n", maskUUID(out.Tunnel.UUID))
	return nil
}

// writeAccountFile 落盘激活态（0600，原子写）。
func writeAccountFile(af accountFile) error {
	if err := os.MkdirAll(dataDir(), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(af, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(accountPath(), b, 0o600)
}

// readAccountFile 读激活态。
func readAccountFile() (accountFile, error) {
	var af accountFile
	b, err := os.ReadFile(accountPath())
	if err != nil {
		if os.IsNotExist(err) {
			return af, fmt.Errorf("本机还没激活过（缺 %s），先跑 xieke activate <激活码>", accountPath())
		}
		return af, err
	}
	if err := json.Unmarshal(b, &af); err != nil {
		return af, fmt.Errorf("激活态文件坏了：%w", err)
	}
	if af.APIKey == "" || af.AccountID == "" {
		return af, fmt.Errorf("激活态文件不完整，请重新 xieke activate")
	}
	return af, nil
}

// summarizeAPIError 把服务端的错误体压成一行可读信息（不回显任何凭证）。
func summarizeAPIError(raw []byte) string {
	var e struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &e); err == nil && e.Code != "" {
		return e.Code + " " + e.Message
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// maskUUID 打码 uuid（只留头尾），用于回显而不泄露全量。
func maskUUID(u string) string {
	if len(u) <= 12 {
		return "***"
	}
	return u[:6] + "…" + u[len(u)-4:]
}

// splitHostPort 拆 "host:port"，容忍 IPv6 方括号写法。
func splitHostPort(s string) (string, int, error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "[") {
		end := strings.Index(s, "]")
		if end < 0 {
			return "", 0, fmt.Errorf("节点地址格式不对：%s", s)
		}
		host := s[1:end]
		rest := s[end+1:]
		if !strings.HasPrefix(rest, ":") {
			return "", 0, fmt.Errorf("节点地址缺端口：%s", s)
		}
		var port int
		if _, err := fmt.Sscanf(rest[1:], "%d", &port); err != nil || port <= 0 {
			return "", 0, fmt.Errorf("节点端口不合法：%s", s)
		}
		return host, port, nil
	}
	idx := strings.LastIndex(s, ":")
	if idx < 0 {
		return "", 0, fmt.Errorf("节点地址缺端口：%s", s)
	}
	host := s[:idx]
	var port int
	if _, err := fmt.Sscanf(s[idx+1:], "%d", &port); err != nil || port <= 0 {
		return "", 0, fmt.Errorf("节点端口不合法：%s", s)
	}
	return host, port, nil
}
