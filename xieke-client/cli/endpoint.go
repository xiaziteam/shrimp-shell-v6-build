package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type ControlPlane struct {
	Host       string
	FallbackIP string
	Port       int
	TLS        bool
	IP         string
	How        string
}

func loadControlPlane() *ControlPlane {
	c := &ControlPlane{Host: "tokyo.locatenotify.online", FallbackIP: "167.179.94.252", Port: 8444, TLS: true}
	for _, p := range []string{pathOf("shrimp-endpoint.conf"), filepath.Join(exeDir(), "shrimp-endpoint.conf")} {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			v = strings.Trim(strings.TrimSpace(v), `"'`)
			switch strings.TrimSpace(k) {
			case "API_HOST":
				c.Host = v
			case "API_FALLBACK_IP":
				c.FallbackIP = v
			case "API_PORT":
				if n, err := strconv.Atoi(v); err == nil && n > 0 && n < 65536 {
					c.Port = n
				}
			case "API_TLS":
				c.TLS = v != "0"
			}
		}
		break
	}
	return c
}

func exeDir() string {
	if e, err := os.Executable(); err == nil {
		return filepath.Dir(e)
	}
	return "."
}

func (c *ControlPlane) targetPort() int {
	if c.TLS {
		return 443
	}
	return c.Port
}

// Resolve 三层解析：本机 DNS → DoH(1.1.1.1 / dns.google) → bootstrap IP。
// 任何一层拿到 IP 都仍然用域名做 Host 与 SNI，TLS 证书照常校验（绝不跳验证）——
// 换绑因此只改一条 A 记录，客户端不重装、不重打包。
func (c *ControlPlane) Resolve() error {
	c.How = ""
	if c.Host != "" {
		if ips, err := net.LookupHost(c.Host); err == nil && len(ips) > 0 {
			c.IP, c.How = ips[0], "本机DNS"
			return nil
		}
		for _, ep := range []string{"https://1.1.1.1/dns-query", "https://dns.google/resolve"} {
			if ip, err := dohLookup(ep, c.Host); err == nil && ip != "" {
				c.IP, c.How = ip, "DoH"
				return nil
			}
		}
		if c.FallbackIP != "" && c.TLS {
			c.IP, c.How = c.FallbackIP, "bootstrap IP(域名三通道全解析不出)"
			return nil
		}
	}
	if c.FallbackIP != "" {
		c.IP, c.How = "", "bootstrap IP 直连(无域名，TLS 无法验证书)"
		return nil
	}
	return fmt.Errorf("控制面既解析不出 %s，也没有 bootstrap IP", c.Host)
}

func dohLookup(endpoint, name string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("name", name)
	q.Set("type", "A")
	u.RawQuery = q.Encode()
	req, err := http.NewRequest("GET", u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("accept", "application/dns-json")
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: rootPool()}}
	resp, err := (&http.Client{Transport: tr, Timeout: 6 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	var doc struct {
		Answer []struct {
			Name string `json:"name"`
			Type int    `json:"type"`
			Data string `json:"data"`
		} `json:"Answer"`
	}
	if json.Unmarshal(b, &doc) != nil {
		return "", fmt.Errorf("DoH 返回不是 JSON")
	}
	want := strings.TrimSuffix(strings.ToLower(name), ".")
	for _, a := range doc.Answer {
		if a.Type == 1 && strings.TrimSuffix(strings.ToLower(a.Name), ".") == want {
			return a.Data, nil
		}
	}
	return "", fmt.Errorf("DoH 无 A 记录")
}

func (c *ControlPlane) client() *http.Client {
	dialTarget := fmt.Sprintf("%s:%d", c.IP, c.targetPort())
	tr := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if c.IP == "" {
				return (&net.Dialer{Timeout: 8 * time.Second}).DialContext(ctx, network, addr)
			}
			return (&net.Dialer{Timeout: 8 * time.Second}).DialContext(ctx, network, dialTarget)
		},
	}
	if c.TLS {
		tr.TLSClientConfig = &tls.Config{ServerName: c.Host, RootCAs: rootPool()}
	}
	return &http.Client{Transport: tr, Timeout: 20 * time.Second}
}

func (c *ControlPlane) baseURL() string {
	if c.Host == "" || strings.HasPrefix(c.How, "bootstrap IP 直连") {
		scheme := "http"
		if c.TLS {
			scheme = "https"
		}
		return fmt.Sprintf("%s://%s:%d", scheme, c.IP, c.targetPort())
	}
	if c.TLS {
		return "https://" + c.Host
	}
	return fmt.Sprintf("http://%s:%d", c.Host, c.Port)
}

func (c *ControlPlane) Get(ep string) (map[string]any, error) {
	return c.do("GET", ep, nil)
}

func (c *ControlPlane) Post(ep string, payload any) (map[string]any, error) {
	return c.do("POST", ep, payload)
}

func (c *ControlPlane) do(method, ep string, payload any) (map[string]any, error) {
	if err := c.Resolve(); err != nil {
		return nil, err
	}
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.baseURL()+"/"+ep, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("控制面 %s 不通（%s → %s）：%w", ep, c.Describe(), c.baseURL(), err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("控制面 %s 返回不是 JSON（HTTP %d）：%s", ep, resp.StatusCode, trunc(string(b), 200))
	}
	return out, nil
}

func (c *ControlPlane) Describe() string {
	scheme := "明文 HTTP"
	if c.TLS {
		scheme = "TLS"
	}
	how := c.How
	if how == "" {
		how = "未解析"
	}
	return fmt.Sprintf("%s %s（%s → %s）", scheme, how, c.Host, c.IP)
}
