// Package agentdl 将 Komari Agent 的安装脚本与二进制分发能力直接集成进面板主程序。
// 集成后无需独立下载服务，面板同一地址即可提供：
//   /install.sh、/install.ps1          官方安装脚本，下载地址自动指向当前面板地址
//   /agent?os=linux&arch=amd64          按架构提供 agent：缓存 -> 官方预编译 -> 本地交叉编译
//   /komari-agent-<os>-<arch>[.exe]     与 /agent 等价的直链形式
//   /nssm-2.24.zip                      Windows 注册服务用
//
// 数据默认存放在面板工作目录的 data/agentdl 下；环境变量：
//   AGENT_VERSION        默认分发/编译的 agent 版本（默认 1.6.20）
//   AGENT_DL_DATA        数据目录覆盖（默认 ./data/agentdl）
//   AGENT_DL_PUBLIC_BASE 脚本内下载地址覆盖（默认按当前请求的协议与 Host 推断）
//   AGENT_DL_INSECURE    默认开启脚本内下载的证书忽略（适配自签 HTTPS）；设为 0 可关闭
//   TRY_OFFICIAL         设为 0 时跳过官方预编译，直接本地编译
//   PREBUILD             逗号分隔的预热架构，如 linux/amd64,windows/amd64（默认空，按需）
package agentdl

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

var (
	agentVer    = getenv("AGENT_VERSION", "1.6.20")
	dataDir     = getenv("AGENT_DL_DATA", filepath.Join("data", "agentdl"))
	publicBase  = strings.TrimRight(os.Getenv("AGENT_DL_PUBLIC_BASE"), "/")
	insecure    = os.Getenv("AGENT_DL_INSECURE") != "0" // 定制版默认忽略脚本内下载的证书校验，适配自签 HTTPS；设为 0 可关闭
	tryOfficial = os.Getenv("TRY_OFFICIAL") != "0"
	prebuild    = os.Getenv("PREBUILD")
	tplDir      = filepath.Join(dataDir, "templates")
	cacheDir    = filepath.Join(dataDir, "cache")
	staticDir   = filepath.Join(dataDir, "static")
)

const repo = "https://github.com/komari-monitor/komari-agent"

// psInsecurePrefix 在脚本开头设置 TLS1.2 与 C# 证书忽略回调，供后续 iwr 下载使用。
const psInsecurePrefix = `[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12; Add-Type -TypeDefinition 'using System.Net; using System.Net.Security; using System.Security.Cryptography.X509Certificates; public class TrustAll { public static bool V(object s, X509Certificate c, X509Chain h, SslPolicyErrors e){ return true; } public static void Enable(){ ServicePointManager.ServerCertificateValidationCallback = new RemoteCertificateValidationCallback(TrustAll.V); } }'; [TrustAll]::Enable();` + "\n"

var mirrors = []string{"", "https://ghfast.top/", "https://gh-proxy.com/", "https://ghproxy.net/"}

var allowed = map[[2]string]bool{
	{"linux", "amd64"}: true, {"linux", "arm64"}: true, {"linux", "386"}: true,
	{"linux", "arm"}: true, {"linux", "loong64"}: true,
	{"windows", "amd64"}: true, {"windows", "arm64"}: true, {"windows", "386"}: true,
	{"darwin", "amd64"}: true, {"darwin", "arm64"}: true,
	{"freebsd", "amd64"}: true, {"freebsd", "arm64"}: true,
	{"freebsd", "386"}: true, {"freebsd", "arm"}: true,
}

var (
	locks      = map[string]*sync.Mutex{}
	locksGuard sync.Mutex
	srcLock    sync.Mutex
	directRe   = regexp.MustCompile(`^/komari-agent-(linux|windows|darwin|freebsd)-(amd64|arm64|386|arm|loong64)(\.exe)?$`)
	versionRe  = regexp.MustCompile(`^[0-9A-Za-z._-]+$`)
)

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func lockFor(key string) *sync.Mutex {
	locksGuard.Lock()
	defer locksGuard.Unlock()
	if l, ok := locks[key]; ok {
		return l
	}
	l := &sync.Mutex{}
	locks[key] = l
	return l
}

// fetch 下载文件，直连失败时按顺序尝试 GitHub 加速镜像
func fetch(rawurl, dest string, useMirrors bool, timeout time.Duration) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return err
	}
	tmp := dest + ".part"
	prefixes := []string{""}
	if useMirrors {
		prefixes = mirrors
	}
	var lastErr error
	for _, m := range prefixes {
		u := m + rawurl
		log.Println("[agentdl] 下载", u)
		req, err := http.NewRequest(http.MethodGet, u, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", "komari-agentdl")
		client := &http.Client{Timeout: timeout}
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			lastErr = fmt.Errorf("HTTP %s", resp.Status)
			continue
		}
		f, err := os.Create(tmp)
		if err != nil {
			resp.Body.Close()
			return err
		}
		_, err = io.Copy(f, resp.Body)
		f.Close()
		resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		if fi, err := os.Stat(tmp); err == nil && fi.Size() > 0 {
			return os.Rename(tmp, dest)
		}
		lastErr = fmt.Errorf("empty response")
	}
	os.Remove(tmp)
	if lastErr == nil {
		lastErr = fmt.Errorf("download failed")
	}
	return lastErr
}

func ensureTemplate(name string) (string, error) {
	p := filepath.Join(tplDir, name)
	if fi, err := os.Stat(p); err == nil && fi.Size() > 0 {
		return p, nil
	}
	url := "https://raw.githubusercontent.com/komari-monitor/komari-agent/refs/heads/main/" + name
	if err := fetch(url, p, true, 60*time.Second); err != nil {
		return "", fmt.Errorf("无法获取官方安装脚本 %s（%v），可手动放入 %s", name, err, tplDir)
	}
	return p, nil
}

func renderSh(base string) (string, error) {
	p, err := ensureTemplate("install.sh")
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	s := string(b)
	const anchor = `dl_ok=""`
	if !strings.Contains(s, anchor) {
		return "", fmt.Errorf("install.sh 结构与预期不符，请检查模板")
	}
	line := fmt.Sprintf(`download_urls="%s/agent?os=${os_name}&arch=${arch}&version=%s"`, base, agentVer)
	s = strings.Replace(s, anchor, line+"\n"+anchor, 1)
	if insecure {
		s = strings.ReplaceAll(s, "curl -fL --connect-timeout 15", "curl -k -fL --connect-timeout 15")
	}
	return s, nil
}

func renderPs1(base string) (string, error) {
	p, err := ensureTemplate("install.ps1")
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	s := string(b)
	s = strings.Replace(s, `$InstallVersion = ""`, `$InstallVersion = "`+agentVer+`"`, 1)
	s = strings.Replace(s, `Log-Info "URL: $DownloadUrl"`,
		fmt.Sprintf("$DownloadUrl = \"%s/agent?os=windows&arch=$arch&version=%s\"\nLog-Info \"URL: $DownloadUrl\"", base, agentVer), 1)
	s = strings.Replace(s,
		"Invoke-WebRequest -Uri $DownloadUrl -OutFile $AgentPath -UseBasicParsing",
		"Invoke-WebRequest -Uri $DownloadUrl -OutFile $AgentPath -UseBasicParsing -TimeoutSec 900", 1)
	s = strings.Replace(s,
		`$NssmZipUrl = "https://nssm.cc/release/nssm-$NssmVersion.zip"`,
		`$NssmZipUrl = "`+base+`/nssm-2.24.zip"`, 1)
	s = strings.Replace(s, "https://nssm.cc/release/nssm-2.24.zip", base+"/nssm-2.24.zip", 1)
	if insecure {
		// 使用 C# 回调替代 PowerShell 脚本块回调（脚本块在后台线程执行会失败），
		// 保持官方 iwr 下载方式，不依赖 curl.exe，兼容无 curl 的 Windows。
		s = psInsecurePrefix + s
	}
	return s, nil
}

func git(args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return nil
}

func ensureSource(ver string) error {
	srcLock.Lock()
	defer srcLock.Unlock()
	srcDir := filepath.Join(dataDir, "src", "komari-agent")
	if _, err := os.Stat(filepath.Join(srcDir, ".git")); err != nil {
		if entries, err := os.ReadDir(srcDir); err == nil && len(entries) > 0 {
			log.Println("[agentdl] 使用已有源码目录", srcDir)
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(srcDir), 0755); err != nil {
			return err
		}
		for _, m := range mirrors {
			log.Println("[agentdl] 克隆源码", m+repo+".git", "版本", ver)
			if err := git("clone", "--depth", "1", "--branch", ver, m+repo+".git", srcDir); err == nil {
				return nil
			}
			log.Println("[agentdl] 克隆失败，尝试下一个源")
		}
		return fmt.Errorf("无法获取 komari-agent 源码，请手动克隆到 %s", srcDir)
	}
	if err := git("-C", srcDir, "rev-parse", "-q", "--verify", "refs/tags/"+ver); err != nil {
		for _, m := range mirrors {
			if err := git("-C", srcDir, "fetch", "--depth", "1", m+repo+".git", "tag", ver); err == nil {
				break
			}
		}
	}
	return git("-C", srcDir, "checkout", "-f", ver)
}

func buildAgent(goos, goarch, ver, out string) error {
	if err := ensureSource(ver); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	tmp := out + ".build"
	cmd := exec.CommandContext(ctx, "go", "build", "-trimpath",
		"-ldflags", "-s -w -X github.com/komari-monitor/komari-agent/update.CurrentVersion="+ver,
		"-o", tmp, ".")
	cmd.Dir = filepath.Join(dataDir, "src", "komari-agent")
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0", "GOFLAGS=-buildvcs=false")
	log.Println("[agentdl] 开始编译", goos, goarch, ver)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("go build 失败（需要面板服务器安装 Go 与 Git，或改用官方预编译）: %v\n%s", err, output)
	}
	log.Println("[agentdl] 编译完成", out)
	return os.Rename(tmp, out)
}

func agentPath(goos, goarch, ver string) (string, error) {
	name := fmt.Sprintf("komari-agent-%s-%s", goos, goarch)
	if goos == "windows" {
		name += ".exe"
	}
	out := filepath.Join(cacheDir, ver, name)
	if fi, err := os.Stat(out); err == nil && fi.Size() > 0 {
		log.Println("[agentdl] 命中缓存", out)
		return out, nil
	}
	mu := lockFor(ver + "/" + goos + "/" + goarch)
	mu.Lock()
	defer mu.Unlock()
	if fi, err := os.Stat(out); err == nil && fi.Size() > 0 {
		return out, nil
	}
	if err := os.MkdirAll(filepath.Dir(out), 0755); err != nil {
		return "", err
	}
	if tryOfficial {
		if err := fetch(fmt.Sprintf("%s/releases/download/%s/%s", repo, ver, name), out, true, 60*time.Second); err == nil {
			return out, nil
		}
		log.Println("[agentdl] 官方预编译不可用，转为本地编译")
	}
	return out, buildAgent(goos, goarch, ver, out)
}

func baseURL(c *gin.Context) string {
	if publicBase != "" {
		return publicBase
	}
	scheme := "http"
	if c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + c.Request.Host
}

func serveBinary(c *gin.Context, p string) {
	c.Header("Content-Type", "application/octet-stream")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(p)))
	c.File(p)
}

// RegisterRoutes 把 Agent 分发路由挂载到面板主 HTTP 服务，无需鉴权（客户端安装前没有任何凭据）。
func RegisterRoutes(r *gin.Engine) {
	for _, d := range []string{tplDir, cacheDir, staticDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			log.Println("[agentdl] 创建目录失败:", err)
		}
	}

	r.GET("/install.sh", func(c *gin.Context) {
		s, err := renderSh(baseURL(c))
		if err != nil {
			c.String(http.StatusInternalServerError, "error: %v", err)
			return
		}
		c.Data(http.StatusOK, "text/x-sh; charset=utf-8", []byte(s))
	})
	r.GET("/install.ps1", func(c *gin.Context) {
		s, err := renderPs1(baseURL(c))
		if err != nil {
			c.String(http.StatusInternalServerError, "error: %v", err)
			return
		}
		c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(s))
	})
	r.GET("/nssm-2.24.zip", func(c *gin.Context) {
		p := filepath.Join(staticDir, "nssm-2.24.zip")
		if fi, err := os.Stat(p); err != nil || fi.Size() == 0 {
			if err := fetch("https://nssm.cc/release/nssm-2.24.zip", p, false, 60*time.Second); err != nil {
				c.String(http.StatusBadGateway, "nssm 下载失败，请手动放入 %s", staticDir)
				return
			}
		}
		serveBinary(c, p)
	})
	r.GET("/agent", handleAgent)
	// gin 不支持路径段内的 catch-all，直链按支持的平台逐个注册
	for pair := range allowed {
		name := "/komari-agent-" + pair[0] + "-" + pair[1]
		r.GET(name, handleAgent)
		if pair[0] == "windows" {
			r.GET(name+".exe", handleAgent)
		}
	}

	if prebuild != "" {
		go func() {
			for _, item := range strings.Split(prebuild, ",") {
				parts := strings.SplitN(strings.TrimSpace(item), "/", 2)
				if len(parts) != 2 {
					continue
				}
				if _, err := agentPath(parts[0], parts[1], agentVer); err != nil {
					log.Println("[agentdl] 预编译失败", item, ":", err)
				}
			}
		}()
	}
	log.Println("[agentdl] Agent 分发已集成到面板，默认版本", agentVer, "数据目录", dataDir)
}

func handleAgent(c *gin.Context) {
	goos, goarch := "", ""
	ver := c.Query("version")
	if ver == "" {
		ver = agentVer
	}
	if c.Request.URL.Path == "/agent" {
		goos = c.Query("os")
		goarch = c.Query("arch")
	} else if m := directRe.FindStringSubmatch(c.Request.URL.Path); m != nil {
		goos, goarch = m[1], m[2]
	} else {
		c.String(http.StatusNotFound, "not found")
		return
	}
	if !allowed[[2]string{goos, goarch}] {
		c.String(http.StatusBadRequest, "不支持的平台: %s/%s", goos, goarch)
		return
	}
	if !versionRe.MatchString(ver) {
		c.String(http.StatusBadRequest, "非法版本号")
		return
	}
	p, err := agentPath(goos, goarch, ver)
	if err != nil {
		log.Println("[agentdl] 处理请求出错:", err)
		c.String(http.StatusInternalServerError, "error: %v", err)
		return
	}
	serveBinary(c, p)
}
