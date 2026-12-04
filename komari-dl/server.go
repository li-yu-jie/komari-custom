// komari-dl：Komari Agent 动态分发服务（单二进制，无第三方依赖）
// 路由：
//   /install.sh、/install.ps1          官方安装脚本，下载地址自动指向本服务
//   /agent?os=linux&arch=amd64          按架构提供 agent：缓存 -> 官方预编译 -> 本地交叉编译
//   /komari-agent-<os>-<arch>[.exe]     与 /agent 等价的直链形式
//   /nssm-2.24.zip                      Windows 注册服务用
//   /health、/                          健康检查与缓存状态
package main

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
)

var (
	port        = getenv("PORT", "8080")
	agentVer    = getenv("AGENT_VERSION", "1.6.20")
	publicBase  = strings.TrimRight(os.Getenv("PUBLIC_BASE"), "/")
	tryOfficial = os.Getenv("TRY_OFFICIAL") != "0"
	prebuild    = getenv("PREBUILD", "linux/amd64,windows/amd64")
	dataDir     = getenv("DATA_DIR", "/data")
	srcDir      = getenv("SRC_DIR", "/src/komari-agent")
	tplDir      = filepath.Join(dataDir, "templates")
	cacheDir    = filepath.Join(dataDir, "cache")
	staticDir   = filepath.Join(dataDir, "static")
)

const repo = "https://github.com/komari-monitor/komari-agent"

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
		log.Println("下载", u)
		req, err := http.NewRequest(http.MethodGet, u, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", "komari-dl")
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
	return strings.Replace(s, anchor, line+"\n"+anchor, 1), nil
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
	s = strings.Replace(s, "https://nssm.cc/release/nssm-2.24.zip", base+"/nssm-2.24.zip", 1)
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
	if _, err := os.Stat(filepath.Join(srcDir, ".git")); err != nil {
		if entries, err := os.ReadDir(srcDir); err == nil && len(entries) > 0 {
			log.Println("使用已有源码目录", srcDir)
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(srcDir), 0755); err != nil {
			return err
		}
		for _, m := range mirrors {
			log.Println("克隆源码", m+repo+".git", "版本", ver)
			if err := git("clone", "--depth", "1", "--branch", ver, m+repo+".git", srcDir); err == nil {
				return nil
			}
			log.Println("克隆失败，尝试下一个源")
		}
		return fmt.Errorf("无法获取 komari-agent 源码，请手动克隆到 %s", srcDir)
	}
	// 源码已存在：本地没有该 tag 时才联网拉取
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
	cmd.Dir = srcDir
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0", "GOFLAGS=-buildvcs=false")
	log.Println("开始编译", goos, goarch, ver)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("go build 失败: %v\n%s", err, output)
	}
	log.Println("编译完成", out)
	return os.Rename(tmp, out)
}

func agentPath(goos, goarch, ver string) (string, error) {
	name := fmt.Sprintf("komari-agent-%s-%s", goos, goarch)
	if goos == "windows" {
		name += ".exe"
	}
	out := filepath.Join(cacheDir, ver, name)
	if fi, err := os.Stat(out); err == nil && fi.Size() > 0 {
		log.Println("命中缓存", out)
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
		log.Println("官方预编译不可用，转为本地编译")
	}
	return out, buildAgent(goos, goarch, ver, out)
}

func writeText(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	io.WriteString(w, body)
}

func baseURL(r *http.Request) string {
	if publicBase != "" {
		return publicBase
	}
	return "http://" + r.Host
}

func handler(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	switch {
	case path == "/health":
		writeText(w, 200, "ok\n")
	case path == "/":
		var files []string
		filepath.WalkDir(cacheDir, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				if rel, err := filepath.Rel(cacheDir, p); err == nil {
					files = append(files, filepath.ToSlash(rel))
				}
			}
			return nil
		})
		writeText(w, 200, fmt.Sprintf("komari-dl 运行中\n默认版本: %s\n官方预编译优先: %v\n\n用法:\n  /install.sh  /install.ps1\n  /agent?os=linux&arch=amd64&version=%s\n\n已缓存:\n%s\n",
			agentVer, tryOfficial, agentVer, strings.Join(files, "\n")))
	case path == "/install.sh":
		s, err := renderSh(baseURL(r))
		if err != nil {
			writeText(w, 500, "error: "+err.Error()+"\n")
			return
		}
		w.Header().Set("Content-Type", "text/x-sh; charset=utf-8")
		io.WriteString(w, s)
	case path == "/install.ps1":
		s, err := renderPs1(baseURL(r))
		if err != nil {
			writeText(w, 500, "error: "+err.Error()+"\n")
			return
		}
		writeText(w, 200, s)
	case path == "/nssm-2.24.zip":
		p := filepath.Join(staticDir, "nssm-2.24.zip")
		if fi, err := os.Stat(p); err != nil || fi.Size() == 0 {
			if err := fetch("https://nssm.cc/release/nssm-2.24.zip", p, false, 60*time.Second); err != nil {
				writeText(w, 502, "nssm 下载失败，请手动放入 "+staticDir+"\n")
				return
			}
		}
		serveBinary(w, r, p)
	default:
		serveAgent(w, r, path)
	}
}

func serveAgent(w http.ResponseWriter, r *http.Request, path string) {
	goos, goarch := "", ""
	ver := r.URL.Query().Get("version")
	if ver == "" {
		ver = agentVer
	}
	if path == "/agent" {
		goos = r.URL.Query().Get("os")
		goarch = r.URL.Query().Get("arch")
	} else if m := directRe.FindStringSubmatch(path); m != nil {
		goos, goarch = m[1], m[2]
	} else {
		writeText(w, 404, "not found\n")
		return
	}
	if !allowed[[2]string{goos, goarch}] {
		writeText(w, 400, "不支持的平台: "+goos+"/"+goarch+"\n")
		return
	}
	if !versionRe.MatchString(ver) {
		writeText(w, 400, "非法版本号\n")
		return
	}
	p, err := agentPath(goos, goarch, ver)
	if err != nil {
		log.Println("处理请求出错:", err)
		writeText(w, 500, "error: "+err.Error()+"\n")
		return
	}
	serveBinary(w, r, p)
}

func serveBinary(w http.ResponseWriter, r *http.Request, p string) {
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(p)))
	http.ServeFile(w, r, p)
}

func main() {
	log.SetFlags(log.LstdFlags)
	for _, d := range []string{tplDir, cacheDir, staticDir, filepath.Dir(srcDir)} {
		if err := os.MkdirAll(d, 0755); err != nil {
			log.Fatal(err)
		}
	}
	if prebuild != "" {
		go func() {
			for _, item := range strings.Split(prebuild, ",") {
				item = strings.TrimSpace(item)
				parts := strings.SplitN(item, "/", 2)
				if len(parts) != 2 {
					continue
				}
				if _, err := agentPath(parts[0], parts[1], agentVer); err != nil {
					log.Println("预编译失败", item, ":", err)
				}
			}
		}()
	}
	log.Println("komari-dl 监听端口", port, "默认版本", agentVer, "数据目录", dataDir)
	log.Fatal(http.ListenAndServe(":"+port, http.HandlerFunc(handler)))
}
