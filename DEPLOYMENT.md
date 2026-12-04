# Komari 定制面板与自建 Agent 分发部署文档

本文档记录当前定制版的**全部修改内容、部署方式、飞牛实际环境与升级维护方法**。

## 1. 方案概述

在 Komari 官方版基础上定制，实现：

- 面板后台可设置 **Agent 下载地址**，客户端安装脚本与 Agent 二进制全部从自己的面板下载，不再依赖 GitHub。
- **一体化分发**：下载服务已集成进面板主程序，无需单独服务或额外端口。
- 通知事件与邮件标题中文化。
- 常用安装选项默认开启，自签 HTTPS 全流程兼容。
- 支持多架构按需分发/编译，并提供 Docker Agent 离线镜像与 Compose 配置。

## 2. 完整修改清单

### 2.1 前端 komari-web（9 个文件 + 默认值调整）

| 文件 | 修改内容 |
| ---- | ---- |
| `src/pages/admin/servers/installCommand.ts` | 新增默认脚本地址常量、`baseScriptsUrl` 参数；自定义地址优先于 GitHub 代理；勾选「忽略不安全证书」且为 HTTPS 时，wget/curl 自动带忽略参数；Windows 保持官方 `iwr` 指令形式，强制 TLS1.2，证书忽略使用 C# 回调（解决 PowerShell 脚本块回调在后台线程失败的问题），不依赖 curl.exe |
| `src/pages/admin/servers/types.ts` | 默认勾选：忽略不安全证书、从网卡获取 IP 地址、包含缓冲区内存、启用详细 GPU 监控 |
| `src/pages/admin/servers/GenerateCommandButton.tsx` | 一键部署传入 `baseScriptsUrl` |
| `src/pages/admin/servers/AutoDiscoverySection.tsx` | 自动发现传入 `baseScriptsUrl` |
| `src/pages/admin/settings/site.tsx` | 「设置 → 站点设置」新增「Agent 下载地址」输入卡片，留空恢复官方 |
| `src/i18n/locales/{zh_CN,zh_TW,en,ja_JP,id_ID}.json` | 各语言补充该设置项文案 |

### 2.2 后端 komari（5 个文件）

| 文件 | 修改内容 |
| ---- | ---- |
| `utils/messageSender/sender.go` | 新增事件中文映射与 `eventDisplayName()`；邮件标题中文化；模板 `{{event}}` 输出中文，未识别事件保留原文 |
| `utils/messageSender/sender_test.go` | 同步中文事件测试用例 |
| `internal/agentdl/agentdl.go` | **新增**：一体化分发模块，挂载 `/install.sh`、`/install.ps1`、`/agent`、`/nssm-2.24.zip`；缓存 → 官方预编译 → 本地编译；数据目录 `data/agentdl`；`AGENT_DL_INSECURE` 默认开启（0 关闭）；直链按平台逐个注册（gin 不支持段内通配） |
| `internal/agentdl/agentdl_test.go` | **新增**：脚本渲染与地址改写测试 |
| `web/router/router.go` | 注册 agentdl 路由 |

### 2.3 新增组件与交付物

- `komari-custom/komari-linux-amd64`：编译好的定制面板（Linux x86_64）。
- `komari-custom.tar.gz`：定制源码 + 前端产物 + 成品二进制 + Agent 缓存。
- `komari-dl/`：独立下载服务（**可选**，一体化后无需使用）。
- `custom-web.patch`、`custom-backend.patch`：官方升级后重新应用定制的补丁。
- `komari-agent-image.tar`：官方 Agent Docker 镜像离线包。
- `komari-agent-compose.yml`：Agent 的 Docker Compose 配置。

## 3. 当前飞牛实际部署状态

| 项目 | 实际值 |
| ---- | ---- |
| 面板二进制 | `/vol1/@appcenter/komari/bin/amd64/komari`（已替换为定制版） |
| 官方备份 | 同目录 `komari.bak` |
| 应用管理 | `appcenter-cli start/stop/status komari`（无 systemd 服务） |
| 面板监听 | `0.0.0.0:25774`（HTTP） |
| 工作目录 | `/vol1/@appdata/komari` |
| 分发数据 | `/vol1/@appdata/komari/data/agentdl/`（templates、cache、static、src） |
| 已预置缓存 | linux-amd64、linux-arm64、windows-amd64 的 Agent 1.6.20，及 `nssm-2.24.zip` |
| HTTPS 入口 | Lucky：`https://komari.lmuu.cc.cd:8443` → `http://127.0.0.1:25774` |
| 本机回环 | `/etc/hosts` 增加 `127.0.0.1 komari.lmuu.cc.cd` |
| Docker Agent | 容器 `komari-agent`，由 `/home/yj/komari-agent-compose.yml` 管理 |

## 4. 部署方式

### 4.1 二进制替换（当前使用方式）

```bash
# 备份并停止
cp /vol1/@appcenter/komari/bin/amd64/komari{,.bak}
appcenter-cli stop komari

# 替换并启动
cp komari-linux-amd64 /vol1/@appcenter/komari/bin/amd64/komari
chmod 755 /vol1/@appcenter/komari/bin/amd64/komari
chown komari:komari /vol1/@appcenter/komari/bin/amd64/komari
appcenter-cli start komari
```

回退：将 `komari.bak` 复制回原路径并重启，数据不受影响。飞牛应用中心**不要直接点「更新」**，会覆盖定制版。

### 4.2 Docker 镜像构建（可选）

```bash
tar -xzf komari-custom.tar.gz
cd komari-custom
docker build -t komari:custom .
```

用原面板容器的启动参数，仅把镜像换成 `komari:custom` 即可。

### 4.3 独立 komari-dl（可选）

仅在不使用一体化时部署，提供 Linux amd64/arm64 预编译二进制或 `docker compose up -d --build`，默认 8080 端口。一体化模式下无需使用。

## 5. 面板设置与客户端安装

1. 浏览器 Ctrl+F5，进入 **设置 → 站点设置 → Agent 下载地址**，填面板自身地址：

   ```
   https://komari.lmuu.cc.cd:8443
   ```

   只填到域名+端口，不带 `/install.sh`、`/agent` 等路径，全平台共用。

2. 一键部署指令中，以下选项默认已勾选：忽略不安全证书、从网卡获取 IP、包含缓冲区内存、详细 GPU 监控。

各平台安装形式：

| 平台 | 方式 |
| ---- | ---- |
| Linux / macOS | `wget/curl .../install.sh`，脚本自动识别系统与架构 |
| Windows | 官方 `iwr` 指令形式 + TLS1.2 + C# 证书回调，无需 curl.exe |
| Docker | 使用官方镜像命令；拉不动 ghcr.io 时用离线包 `docker load -i komari-agent-image.tar` 后运行，参考 `komari-agent-compose.yml` |

老 Windows 或 DNS 异常的客户端，也可临时改用面板 HTTP 地址（如 `http://172.21.21.3:25774`）安装与回传。

## 6. 多架构与缓存

支持 linux/windows/darwin/freebsd 的常见架构（amd64、arm64、386、arm、loong64）。处理顺序：

1. `data/agentdl/cache/<版本>/` 已有对应文件：直接返回；
2. 尝试官方 release 预编译；
3. 本地交叉编译（需面板服务器安装 Go 与 Git）。

`AGENT_VERSION` 控制默认版本，`PREBUILD` 可设置预热架构（默认按需）。缓存与源码随面板数据目录备份即可。

## 7. 升级维护

官方发布新版后，不要直接覆盖升级，按以下流程：

1. 拉取新版 komari / komari-web 源码；
2. 分别应用补丁：

   ```bash
   git apply custom-web.patch       # komari-web 目录
   git apply custom-backend.patch   # komari 目录
   ```

3. 有冲突则手动合并后，重新构建前端并编译面板二进制，再按 4.1 替换。

数据库与 `base_scripts_url` 设置不受影响，但定制功能必须重新构建才会存在。也可以直接把官方新版本号交给维护者，由其完成合并与构建。

## 8. 故障排查记录

| 现象 | 原因与处理 |
| ---- | ---- |
| 面板启动报 `duplicate tar entry` | 前端 dist 打包时目录被递归重复添加，已修复打包逻辑（仅文件、不递归） |
| 面板启动报 `no / before catch-all` | gin 不支持 `/komari-agent-*name`，已改为按平台注册 |
| bash 报 `$'\r': 未找到命令` | 模板被 Windows 保存为 CRLF，已对 install.sh/install.ps1 转 LF |
| PowerShell `基础连接已经关闭` 且伴随 `没有运行空间` | 证书回调脚本块在线程中执行失败，已改 C# 回调 |
| `无法连接到远程服务器` | 客户端 DNS 将域名解析到错误内网地址，需修正 DNS/hosts，或临时走 HTTP 地址 |
| 飞牛本机访问域名超时 | NAT 回环，已通过 `/etc/hosts` 指向 127.0.0.1 解决 |
| `docker pull ghcr.io` 超时 | 使用离线镜像包或配置可用镜像加速 |
| 容器名冲突 | 旧 `docker run` 容器存在，`docker rm -f komari-agent` 后再 `compose up -d` |
| Windows nssm 仍走官方 | 官方脚本用 `$NssmVersion` 变量拼接 URL，已修复替换规则 |

## 9. 备份建议

- 面板数据库与工作目录 `/vol1/@appdata/komari`
- `data/agentdl`（脚本模板、Agent 缓存、nssm；源码与缓存删除后可自动重建）
- 定制补丁与交付包，以及面板 `komari.bak`
