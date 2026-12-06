package main

import (
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// 用 var 不用 const：分流自检要能对着本地回显服务跑测试（真站点对本机 CA 缺失之类的
// 环境故障毫无区分度），测试里换掉端点才不会把"虾壳不通"和"这台机器没根证书"混成一锅。
var (
	foreignEcho = "https://api.ipify.org"
	cnEcho      = "http://myip.ipip.net"
)

func dialLocal(port int, to time.Duration) (net.Conn, error) {
	return net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), to)
}

func clientFor(proxy string, timeout time.Duration) *http.Client {
	tr := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: timeout}).DialContext,
		MaxIdleConns:          1,
		TLSHandshakeTimeout:   timeout,
		ExpectContinueTimeout: time.Second,
		TLSClientConfig:       &tls.Config{RootCAs: rootPool()},
	}
	if proxy != "" {
		if u, err := url.Parse(proxy); err == nil {
			tr.Proxy = http.ProxyURL(u)
		}
	}
	return &http.Client{Transport: tr, Timeout: timeout * 3}
}

func fetchIP(c *http.Client, endpoint string) (string, error) {
	resp, err := c.Get(endpoint)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", err
	}
	return firstIP(string(b)), nil
}

var ipRe = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b`)

func firstIP(s string) string {
	s = strings.TrimSpace(s)
	if m := ipRe.FindString(s); m != "" {
		return m
	}
	return ""
}

type Split struct {
	Direct   string
	ViaProxy string
	CNVia    string
	NodeAddr string
}

// CheckSplit 是"普通网络可用"的可执行判据：国外站必须换 IP，国内站必须还是本机直连 IP。
// 只看"国外通"是不够的——分流没做时国内站也一起翻出去，路由器侧的同款能力就白复刻了。
func CheckSplit(p Ports, line *Line) (*Split, error) {
	proxy := fmt.Sprintf("http://127.0.0.1:%d", p.HTTP)
	s := &Split{}
	dc := clientFor("", 6*time.Second)
	pc := clientFor(proxy, 8*time.Second)
	var dErr, pErr error
	s.Direct, dErr = fetchIP(dc, foreignEcho)
	s.ViaProxy, pErr = fetchIP(pc, foreignEcho)
	if cn, err := fetchIP(dc, cnEcho); err == nil {
		s.Direct = pick(s.Direct, cn)
		s.CNVia, _ = fetchIP(pc, cnEcho)
	}
	if line != nil {
		s.NodeAddr = fmt.Sprintf("%s:%d", line.Address, line.Port)
	}
	if s.ViaProxy == "" {
		// 底层原因必须一起报出来：Docker/裸最小镜像里没有 /etc/ssl/certs/ca-certificates.crt，
		// x509 会让直连和代理两路同时失败，此时"节点握手失败"是把人往错的方向带。
		why := ""
		switch {
		case pErr != nil && dErr != nil:
			why = fmt.Sprintf("\n  代理侧：%v\n  直连侧：%v\n  两路都取不到 → 多半是本机网络/DNS/CA 根证书的问题，不是虾壳隧道的问题", pErr, dErr)
		case pErr != nil:
			why = fmt.Sprintf("\n  代理侧：%v（直连正常，说明问题在虾壳这一段）", pErr)
		default:
			why = fmt.Sprintf("\n  代理有应答但内容里解析不出 IP（%s 返回变了？）", foreignEcho)
		}
		return s, fmt.Errorf("经虾壳取不到出口 IP（代理 127.0.0.1:%d）%s", p.HTTP, why)
	}
	return s, nil
}

func splitVerdict(p Ports, line *Line) (string, bool) {
	s, err := CheckSplit(p, line)
	if err != nil {
		return err.Error(), false
	}
	return s.Verdict()
}

func pick(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (s *Split) Verdict() (string, bool) {
	if s.ViaProxy == "" {
		return "没翻出去：经代理取不到出口 IP", false
	}
	if s.Direct != "" && s.ViaProxy == s.Direct {
		return fmt.Sprintf("没翻出去：国外站出口 %s 与本机直连相同", s.ViaProxy), false
	}
	if s.CNVia != "" && s.Direct != "" && s.CNVia != s.Direct {
		return fmt.Sprintf("分流不对：国内站出口 %s ≠ 直连 %s（国内站也跟着翻出去了）", s.CNVia, s.Direct), false
	}
	return fmt.Sprintf("国外出口 %s（节点 %s），国内直连 %s 未被污染", s.ViaProxy, orUnknown(s.NodeAddr), s.Direct), true
}

func orUnknown(s string) string {
	if s == "" {
		return "未知"
	}
	return s
}

func xrayVersion() string {
	out, err := execLine(xrayBin(), "version")
	if err != nil {
		return "取不到"
	}
	if i := strings.IndexByte(out, '\n'); i > 0 {
		return strings.TrimSpace(out[:i])
	}
	return strings.TrimSpace(out)
}
