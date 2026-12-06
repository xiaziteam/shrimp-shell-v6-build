package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func withTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XIEKE_DIR", dir)
	return dir
}

func goodLine() Line {
	return Line{Name: "tokyo", Address: "tokyo.example", Port: 443, UUID: "u-1",
		Flow: "xtls-rprx-vision", PublicKey: "pk-1", ShortID: "si-1",
		ServerName: "www.cloudflare.com", Fingerprint: "chrome", Remark: "t"}
}

func TestRequireRejectsPartialLine(t *testing.T) {
	l := goodLine()
	if err := l.Require(); err != nil {
		t.Fatalf("完整线路不该报错：%v", err)
	}
	// 只填 address/port 的线路会沿用上一条线的密钥：端口正常但出口永不通，必须拒。
	l.UUID, l.PublicKey, l.ServerName = "", "", ""
	err := l.Require()
	if err == nil {
		t.Fatal("缺密钥参数的线路被放行了")
	}
	for _, want := range []string{"uuid", "publicKey", "serverName"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("报错里没提到 %s：%v", want, err)
		}
	}
	l = goodLine()
	l.Port = 0
	if err := l.Require(); err == nil || !strings.Contains(err.Error(), "port") {
		t.Errorf("port=0 应被拒：%v", err)
	}
}

func TestRenderConfigInjectsLine(t *testing.T) {
	withTempDir(t)
	b, err := RenderConfig(goodLine(), Ports{1080, 1081})
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{"tokyo.example", "u-1", "pk-1", "si-1", "www.cloudflare.com", "xtls-rprx-vision", `"port": 443`} {
		if !strings.Contains(s, want) {
			t.Errorf("渲染结果缺 %s", want)
		}
	}
	for _, forbid := range []string{"<PLACEHOLDER>", "hYf-sjRq", "41348f35"} {
		if strings.Contains(s, forbid) {
			t.Errorf("渲染结果出现了不该出现的 %s", forbid)
		}
	}
	if !strings.Contains(s, `"geoip:private"`) && !strings.Contains(s, "geoip:private") {
		t.Error("分流规则丢了——规则没了国内站会一起翻出去")
	}
}

func TestBaseConfigIsCredentialFree(t *testing.T) {
	for _, forbid := range []string{"hYf-sjRq", "TV7pIxj4", "6ba85179e30d4fc2", "be95301268170189"} {
		if strings.Contains(string(baseConfigJSON), forbid) {
			t.Fatalf("模板里出现了真实凭证片段 %s", forbid)
		}
	}
}

func TestActiveLineRoundTrip(t *testing.T) {
	dir := withTempDir(t)
	l := goodLine()
	b, err := RenderConfig(l, Ports{1080, 1081})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	got := ActiveLine([]Line{l})
	if got == nil || got.Name != "tokyo" {
		t.Fatalf("反查当前线路失败：%v", got)
	}
	other := goodLine()
	other.Name, other.Address, other.UUID = "else", "other.example", "u-9"
	if got := ActiveLine([]Line{other}); got != nil {
		t.Fatal("线路不匹配时不该认成当前线")
	}
}

func TestWriteFileAtomic(t *testing.T) {
	dir := withTempDir(t)
	dest := filepath.Join(dir, "config.json")
	if err := writeFileAtomic(dest, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("权限应为 0600，实为 %v", st.Mode().Perm())
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".xieke-tmp-") {
			t.Errorf("留下临时文件没清：%s", e.Name())
		}
	}
	if err := writeFileAtomic(dest, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(dest)
	if string(b) != "second" {
		t.Errorf("覆写失败：%s", b)
	}
}

func TestBackupConfigModeAndName(t *testing.T) {
	dir := withTempDir(t)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"x":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bak, err := backupConfig()
	if err != nil || bak == "" {
		t.Fatalf("备份失败：%v", err)
	}
	if !strings.Contains(filepath.Base(bak), "config.json.bak.") {
		t.Errorf("备份名不对：%s", bak)
	}
	if st, _ := os.Stat(bak); st.Mode().Perm() != 0o600 {
		t.Errorf("备份含凭证，权限必须 0600，实为 %v", st.Mode().Perm())
	}
}

func TestControlPlaneDefaultsAndOverride(t *testing.T) {
	dir := withTempDir(t)
	c := loadControlPlane()
	if !c.TLS || c.Port != 8444 || c.Host == "" {
		t.Fatalf("默认值不对：%+v", c)
	}
	if c.targetPort() != 443 {
		t.Errorf("TLS 下目标端口必须 443，实为 %d", c.targetPort())
	}
	os.WriteFile(filepath.Join(dir, "shrimp-endpoint.conf"),
		[]byte("API_HOST=\"x.example\"\nAPI_PORT=\"9000\"\nAPI_TLS=\"0\"\nAPI_FALLBACK_IP=\"1.2.3.4\"\n"), 0o600)
	c = loadControlPlane()
	if c.Host != "x.example" || c.Port != 9000 || c.TLS || c.FallbackIP != "1.2.3.4" {
		t.Fatalf("配置覆盖没生效：%+v", c)
	}
	if strings.Contains(c.Describe(), "TLS") {
		t.Error("API_TLS=0 时必须报明文，不能还写 TLS")
	}
	// 打错的值一律回到最安全默认
	os.WriteFile(filepath.Join(dir, "shrimp-endpoint.conf"), []byte("API_TLS=maybe\nAPI_PORT=abc\n"), 0o600)
	c = loadControlPlane()
	if !c.TLS || c.Port != 8444 {
		t.Errorf("非法值必须退回安全默认：%+v", c)
	}
}

func TestParseIPv4(t *testing.T) {
	for _, ok := range []string{"167.179.94.252", "1.1.1.1", "10.0.0.1"} {
		if parseIPv4(ok) != ok {
			t.Errorf("%s 应判合法", ok)
		}
	}
	for _, bad := range []string{"", "1.2.3", "1.2.3.400", "999.1.1.1", "a.b.c.d", "1.2.3.4.5", "1..2.3", "01.2.3.4x"} {
		if parseIPv4(bad) != "" {
			t.Errorf("%s 应判非法", bad)
		}
	}
}

func TestSplitVerdictLogic(t *testing.T) {
	s := &Split{Direct: "1.2.3.4", ViaProxy: "5.6.7.8", CNVia: "1.2.3.4", NodeAddr: "n:443"}
	if msg, ok := s.Verdict(); !ok {
		t.Errorf("正常分流被判失败：%s", msg)
	}
	// 国外站出口 == 直连 = 压根没翻出去
	s2 := &Split{Direct: "1.2.3.4", ViaProxy: "1.2.3.4", CNVia: "1.2.3.4"}
	if _, ok := s2.Verdict(); ok {
		t.Error("没翻出去却判成通过")
	}
	// 国内站出口 != 直连 = 分流失效，国内站一起翻出去了
	s3 := &Split{Direct: "1.2.3.4", ViaProxy: "5.6.7.8", CNVia: "9.9.9.9"}
	if _, ok := s3.Verdict(); ok {
		t.Error("国内站被污染却判成通过")
	}
	s4 := &Split{Direct: "1.2.3.4", ViaProxy: ""}
	if _, ok := s4.Verdict(); ok {
		t.Error("取不到出口 IP 却判成通过")
	}
}

func TestFirstIP(t *testing.T) {
	if got := firstIP("当前 IP：167.179.94.252 来自：江苏省"); got != "167.179.94.252" {
		t.Errorf("中文包裹取 IP 失败：%s", got)
	}
	if got := firstIP("no address here"); got != "" {
		t.Errorf("无 IP 应返空：%s", got)
	}
}

func TestCapLogKeepsTail(t *testing.T) {
	dir := withTempDir(t)
	p := filepath.Join(dir, "xray.log")
	big := strings.Repeat("line-of-log\n", 5000)
	os.WriteFile(p, []byte(big), 0o600)
	orig := int64(len(big))
	old, capped := capLog(p, 64)
	if !capped {
		t.Fatalf("应触发封顶（原 %d 字节）", orig)
	}
	if old != orig {
		t.Errorf("返回的原始大小不对：%d vs %d", old, orig)
	}
	b, _ := os.ReadFile(p)
	if int64(len(b)) > orig/2 {
		t.Errorf("没截下去：%d", len(b))
	}
	if !strings.HasSuffix(string(b), "line-of-log\n") {
		t.Errorf("应保留日志尾部，实为截头：%q", string(b)[:min(40, len(b))])
	}
	// 未超限不动
	n, _ := os.Stat(p)
	if o, c := capLog(p, 1<<20); o != 0 || c {
		t.Errorf("小日志不该被处理：%d %v", o, c)
	}
	_ = n
}

func TestXrayTestGateWithoutBinary(t *testing.T) {
	dir := withTempDir(t)
	cfg := filepath.Join(dir, "config.json")
	os.WriteFile(cfg, []byte("{not json"), 0o600)
	t.Setenv("XIEKE_XRAY", filepath.Join(dir, "no-such-xray"))
	if err := XrayTest(cfg); err == nil {
		t.Error("xray 不存在时必须报错，不能假绿")
	}
}

func TestRenderRejectsEmptyBaseOutbounds(t *testing.T) {
	withTempDir(t)
	saved := baseConfigJSON
	baseConfigJSON = []byte(`{"outbounds":[]}`)
	defer func() { baseConfigJSON = saved }()
	if _, err := RenderConfig(goodLine(), Ports{1080, 1081}); err == nil {
		t.Error("空 outbounds 模板应报错")
	}
	baseConfigJSON = []byte(`{"outbounds":[{"tag":"direct"}]}`)
	if _, err := RenderConfig(goodLine(), Ports{1080, 1081}); err == nil {
		t.Error("outbounds[0] 不是 proxy 时应报错")
	}
}

// TestCheckSplitSurfacesFetchError：容器实测踩过的坑——本机没有 CA 根证书库时，
// 直连与代理两路都取不到出口 IP，而报错只说"节点握手失败"，把人往隧道上带，实际是证书。
// 判据：错误文本里必须带底层原因。
func TestCheckSplitSurfacesFetchError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = rw.Write([]byte("203.0.113.9"))
	}))
	defer srv.Close()
	OldF, OldC := foreignEcho, cnEcho
	foreignEcho, cnEcho = srv.URL, srv.URL
	defer func() { foreignEcho, cnEcho = OldF, OldC }()

	_, err := CheckSplit(Ports{Socks: 1, HTTP: 1}, nil)
	if err == nil {
		t.Fatal("代理端口不通时必须报错")
	}
	if !strings.Contains(err.Error(), "refused") {
		t.Fatalf("错误里没有底层原因，用户只能瞎猜：%v", err)
	}
}

// TestProcZombie：Linux 容器里 PID 1 是不 reap 孤儿的 shell，xray 被 SIGTERM 打死后会挂成僵尸，
// 而 signal(pid,0) 对僵尸照样成功 —— 于是"已停止"被误报成"仍未退出"，配置回退整条路被封死。
// 判据：僵尸进程必须判为"不在运行"。
func TestProcZombie(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skipf("本机起不了 sleep，测不了：%v", err)
	}
	pid := cmd.Process.Pid
	// 只 Kill 不 Wait：子进程退出后没人收尸 → 僵尸（正是容器里那个没人 reap 的形状）
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill 失败：%v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if procZombie(pid) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !procZombie(pid) {
		t.Fatalf("pid=%d 已成孤儿僵尸，procZombie 却没认出来", pid)
	}
	if processAlive(pid, "sleep") {
		t.Errorf("僵尸进程不能算活着，否则 stop 永远等不到退出")
	}
}

// —— 安卓信任库（坑 105，即坑 93「报因错位」的安卓分支：Go 的 linux 版在安卓上找不到 /etc/ssl/certs，
// 只认 /system/etc/security/cacerts 这个哈希目录，不自己装池就一律 unknown authority）——

func TestRootPoolLoadsPEMDirAndVerifiesLeaf(t *testing.T) {
	dir := t.TempDir()
	leaf, key := selfSigned(t, "tokyo.locatenotify.online")
	pem := writeCertPEM(t, dir, leaf)
	_ = pem
	old := trustDirCandidates
	trustDirCandidates = []string{dir}
	defer func() { trustDirCandidates = old }()

	pool := rootPool()
	if pool == nil {
		t.Fatal("rootPool 返回 nil，安卓侧等于没有信任库")
	}
	opts := x509.VerifyOptions{Roots: pool, DNSName: "tokyo.locatenotify.online",
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if _, err := leaf.Verify(opts); err != nil {
		t.Fatalf("自签证书装进了目录却验不过（说明没读进来）：%v", err)
	}
	_ = key
}

func TestRootPoolIgnoresGarbageAndMissingDir(t *testing.T) {
	dir := t.TempDir()
	leaf, _ := selfSigned(t, "a.example")
	writeCertPEM(t, dir, leaf)
	if err := os.WriteFile(filepath.Join(dir, "deadbeef.0"), []byte("这不是证书"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := trustDirCandidates
	trustDirCandidates = []string{dir, filepath.Join(dir, "不存在")}
	defer func() { trustDirCandidates = old }()
	if p := rootPool(); p == nil {
		t.Fatal("坏文件/缺目录不该把整个信任库搞没")
	}
}

// TestAndroidTrustNoCertFailsVerification 是负控：目录里没有该证书时必须验不过。
// 没有这条，「顺手加 InsecureSkipVerify」也能让上面两条绿灯。
func TestAndroidTrustNoCertFailsVerification(t *testing.T) {
	dir := t.TempDir()
	leaf, _ := selfSigned(t, "b.example")
	writeCertPEM(t, dir, leaf)
	other, _ := selfSigned(t, "c.example")
	old := trustDirCandidates
	trustDirCandidates = []string{dir}
	defer func() { trustDirCandidates = old }()
	opts := x509.VerifyOptions{Roots: rootPool(), DNSName: "c.example",
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if _, err := other.Verify(opts); err == nil {
		t.Fatal("负控失效：目录里没有这张证书却验过了（八成是跳过了校验）")
	}
}

func TestClientForKeepsVerificationOn(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "1.2.3.4")
	}))
	defer srv.Close()
	old := trustDirCandidates
	trustDirCandidates = nil // 不喂信任库 → 必须握手失败
	defer func() { trustDirCandidates = old }()
	if _, err := fetchIP(clientFor("", 3*time.Second), srv.URL); err == nil {
		t.Fatal("没喂信任库却取到了内容：TLS 校验被悄悄关掉了")
	}
	trustDirCandidates = []string{dirWithServerCert(t, srv)}
	if ip, err := fetchIP(clientFor("", 3*time.Second), srv.URL); err != nil {
		t.Fatalf("喂了正确根证书却失败：%v", err)
	} else if ip != "1.2.3.4" {
		t.Fatalf("出口内容解析错：%q", ip)
	}
}

func selfSigned(t *testing.T, cn string) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:              []string{cn},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert, key
}

func writeCertPEM(t *testing.T, dir string, cert *x509.Certificate) string {
	t.Helper()
	f := filepath.Join(dir, "hashvalue.0")
	b := &bytes.Buffer{}
	if err := pem.Encode(b, &pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// dirWithServerCert 把 httptest 服务器的自签根装成一个安卓 /system/etc/security/cacerts
// 那样的哈希目录，用来证明"装池"这条路真的能替上 TLS 校验。
func dirWithServerCert(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	dir := t.TempDir()
	writeCertPEM(t, dir, srv.Certificate())
	return dir
}

// —— 安卓的家目录（坑 106：adb shell 的 HOME 是 "/"，~/.xieke 变成 /.xieke，
// 连 xieke version 都撞 read-only file system，手机等于开箱不可用）——

func TestDataDirRefusesRootHome(t *testing.T) {
	t.Setenv("XIEKE_DIR", "")
	t.Setenv("HOME", "/")
	if d := dataDir(); d == "/.xieke" {
		t.Fatalf("HOME=/ 时仍然拼出 /.xieke：安卓上这一步直接读失败")
	} else if !filepath.IsAbs(d) {
		t.Fatalf("dataDir 必须给绝对路径，拿到 %q", d)
	}

	t.Setenv("HOME", "")
	if d := dataDir(); d == "/.xieke" || d == ".xieke" {
		t.Fatalf("HOME 空的时候也不能往根目录/相对路径写，拿到 %q", d)
	}
}

func TestDataDirKeepsNormalHomeAndEnvOverride(t *testing.T) {
	t.Setenv("XIEKE_DIR", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	if d := dataDir(); d != filepath.Join(home, ".xieke") {
		t.Fatalf("有家目录时必须还是 ~/.xieke，拿到 %q", d)
	}
	t.Setenv("XIEKE_DIR", filepath.Join(home, "自定义"))
	if d := dataDir(); d != filepath.Join(home, "自定义") {
		t.Fatalf("XIEKE_DIR 必须永远最优先，拿到 %q", d)
	}
}
