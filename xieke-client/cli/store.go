package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

//go:embed config.base.json
var baseConfigJSON []byte

type Line struct {
	Name        string `json:"name"`
	Remark      string `json:"remark"`
	Address     string `json:"address"`
	Port        int    `json:"port"`
	UUID        string `json:"uuid"`
	Flow        string `json:"flow"`
	Encryption  string `json:"encryption"`
	Network     string `json:"network"`
	PublicKey   string `json:"publicKey"`
	ShortID     string `json:"shortId"`
	ServerName  string `json:"serverName"`
	Fingerprint string `json:"fingerprint"`
	SpiderX     string `json:"spiderX"`
}

type LinesFile struct {
	Lines []Line `json:"lines"`
}

func dataDir() string {
	if d := os.Getenv("XIEKE_DIR"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	// 安卓 adb shell / HarmonyOS 的 HOME 是 "/"（shell 用户没有家目录），照抄 ~/.xieke
	// 会拼出 /.xieke → read-only file system，连 version 都跑不起来（坑 106）。
	// 没有可写的家，就落在自己所在的目录旁边——包里 xray/geo 本来也在这里。
	if home == "" || home == "/" {
		return filepath.Join(exeDir(), ".xieke")
	}
	return filepath.Join(home, ".xieke")
}

func pathOf(name string) string { return filepath.Join(dataDir(), name) }

func (l Line) String() string { return l.Name }

// Require 复刻线路库的实测教训：只填 address/port 的线路会沿用上一条线的加密参数，
// 端口与 -test 全绿但出口永不通，看起来像"这条线是死的"。缺参数一律拒切。
func (l Line) Require() error {
	var missing []string
	if strings.TrimSpace(l.Name) == "" {
		missing = append(missing, "name")
	}
	if strings.TrimSpace(l.Address) == "" {
		missing = append(missing, "address")
	}
	if l.Port <= 0 || l.Port > 65535 {
		missing = append(missing, "port")
	}
	for k, v := range map[string]string{"uuid": l.UUID, "flow": l.Flow, "publicKey": l.PublicKey, "serverName": l.ServerName} {
		if strings.TrimSpace(v) == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("线路 %q 缺字段 %s（只给 address 的线路会沿用上一条线的密钥，实测端口正常但出口永不通）", l.Name, strings.Join(missing, ", "))
	}
	return nil
}

func loadLines() ([]Line, error) {
	b, err := os.ReadFile(pathOf("shrimp-lines.json"))
	if err != nil {
		return nil, fmt.Errorf("读不到线路库 %s：%w（可从包内 shrimp-lines.example.json 复制后填真实参数，并 chmod 600）", pathOf("shrimp-lines.json"), err)
	}
	var f LinesFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("线路库 %s 不是合法 JSON：%w", pathOf("shrimp-lines.json"), err)
	}
	if len(f.Lines) == 0 {
		return nil, fmt.Errorf("线路库 %s 里一条线都没有", pathOf("shrimp-lines.json"))
	}
	return f.Lines, nil
}

func findLine(lines []Line, name string) (*Line, error) {
	for i := range lines {
		if lines[i].Name == name {
			return &lines[i], nil
		}
	}
	names := make([]string, 0, len(lines))
	for _, l := range lines {
		names = append(names, l.Name)
	}
	return nil, fmt.Errorf("没有线路 %q，可选：%s", name, strings.Join(names, ", "))
}

type Ports struct{ Socks, HTTP int }

// 端口显式覆盖：本机 1080 被别的 xray/ssh -D 占着时，打包与实测都得能换端口，
// 否则会出现两个实例同时 LISTEN 同一端口、改配置只命中其中一个的假故障。
var portOverride = Ports{}

// CurrentPorts 从当前 config.json 读回本机监听端口；没装过时用默认 1080/1081。
func CurrentPorts() Ports {
	p := Ports{1080, 1081}
	if c, err := readConfig(); err == nil {
		var doc struct {
			Inbounds []struct {
				Port int `json:"port"`
			} `json:"inbounds"`
		}
		if json.Unmarshal(c, &doc) == nil {
			if len(doc.Inbounds) > 0 && doc.Inbounds[0].Port > 0 {
				p.Socks = doc.Inbounds[0].Port
			}
			if len(doc.Inbounds) > 1 && doc.Inbounds[1].Port > 0 {
				p.HTTP = doc.Inbounds[1].Port
			}
		}
	}
	if portOverride.Socks > 0 {
		p.Socks = portOverride.Socks
	}
	if portOverride.HTTP > 0 {
		p.HTTP = portOverride.HTTP
	}
	return p
}

func readConfig() ([]byte, error) { return os.ReadFile(pathOf("config.json")) }

// RenderConfig 把线路参数注进 config.base.json（里面一个真凭证都没有）。
func RenderConfig(l Line, ports Ports) ([]byte, error) {
	var doc map[string]any
	if err := json.Unmarshal(baseConfigJSON, &doc); err != nil {
		return nil, fmt.Errorf("包内模板 config.base.json 坏了：%w", err)
	}
	out, ok := doc["outbounds"].([]any)
	if !ok || len(out) == 0 {
		return nil, fmt.Errorf("模板缺 outbounds")
	}
	proxy, ok := out[0].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("模板 outbounds[0] 不是 proxy 出口")
	}
	if t, _ := proxy["tag"].(string); t != "proxy" {
		return nil, fmt.Errorf("模板 outbounds[0] 的 tag=%q 而非 proxy —— 顺序错了会把 direct/block 覆盖成代理出口，分流全废", t)
	}
	enc := l.Encryption
	if enc == "" {
		enc = "none"
	}
	netw := l.Network
	if netw == "" {
		netw = "tcp"
	}
	fp := l.Fingerprint
	if fp == "" {
		fp = "chrome"
	}
	proxy["protocol"] = "vless"
	proxy["settings"] = map[string]any{
		"vnext": []any{map[string]any{
			"address": l.Address,
			"port":    l.Port,
			"users": []any{map[string]any{
				"id":         l.UUID,
				"encryption": enc,
				"flow":       l.Flow,
			}},
		}},
	}
	proxy["streamSettings"] = map[string]any{
		"network":  netw,
		"security": "reality",
		"realitySettings": map[string]any{
			"fingerprint": fp,
			"publicKey":   l.PublicKey,
			"serverName":  l.ServerName,
			"shortId":     l.ShortID,
			"spiderX":     l.SpiderX,
		},
	}
	if ib, ok := doc["inbounds"].([]any); ok {
		setPort(ib[0], ports.Socks)
		if len(ib) > 1 {
			setPort(ib[1], ports.HTTP)
		}
	}
	return json.MarshalIndent(doc, "", "  ")
}

func setPort(v any, port int) {
	if m, ok := v.(map[string]any); ok {
		m["port"] = port
	}
}

func writeConfigAtomic(b []byte) error {
	return writeFileAtomic(pathOf("config.json"), b, 0o600)
}

// writeFileAtomic 先写同目录临时文件、fsync、再 os.replace。
// 血案（2026-10-15 LoopX 看板被写空）同族：就地覆写一旦中途失败，原件已经没了。
func writeFileAtomic(dest string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(dest)
	tmp, err := os.CreateTemp(dir, ".xieke-tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	cleanup := func() { _ = os.Remove(name) }
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(name, dest); err != nil {
		cleanup()
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func backupConfig() (string, error) {
	cur, err := readConfig()
	if err != nil {
		return "", nil
	}
	dest := pathOf(fmt.Sprintf("config.json.bak.%s", stamp()))
	if err := writeFileAtomic(dest, cur, 0o600); err != nil {
		return "", err
	}
	return dest, nil
}

// ActiveLine 从 config.json 反查当前是哪条线（按 address+uuid 尾段比对）。
func ActiveLine(lines []Line) *Line {
	c, err := readConfig()
	if err != nil {
		return nil
	}
	var doc struct {
		Outbounds []struct {
			Settings struct {
				VNext []struct {
					Address string `json:"address"`
					Port    int    `json:"port"`
					Users   []struct {
						ID string `json:"id"`
					} `json:"users"`
				} `json:"vnext"`
			} `json:"settings"`
		} `json:"outbounds"`
	}
	if json.Unmarshal(c, &doc) != nil || len(doc.Outbounds) == 0 || len(doc.Outbounds[0].Settings.VNext) == 0 {
		return nil
	}
	v := doc.Outbounds[0].Settings.VNext[0]
	id := ""
	if len(v.Users) > 0 {
		id = v.Users[0].ID
	}
	for i := range lines {
		if lines[i].Address == v.Address && lines[i].Port == v.Port && (id == "" || lines[i].UUID == id) {
			return &lines[i]
		}
	}
	return nil
}
