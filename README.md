# Komari 定制补丁与配套工具

基于 Komari 官方源码的定制改动与部署工具，包含：

- **Agent 下载地址设置**：面板后台可配置安装脚本与 Agent 的下载地址
- **一体化分发**：Agent 安装脚本、多架构二进制分发/编译直接集成进面板主程序
- **通知中文化**：邮件标题与 `{{event}}` 模板输出中文
- **安装选项默认值**：忽略不安全证书、从网卡获取 IP、包含缓冲区内存、详细 GPU 监控默认开启
- **Windows 兼容**：保持官方 `iwr` 指令形式，TLS1.2 + C# 证书回调，不依赖 curl.exe

## 目录说明

```
komari/                   # 定制后端完整源码（含 internal/agentdl 一体化分发）
komari-web/               # 定制前端完整源码（含 package.json / package-lock.json）
patches/
  custom-web.patch        # komari-web 前端定制补丁
  custom-backend.patch    # komari 后端定制补丁（含 internal/agentdl）
komari-dl/                # 独立下载服务（可选，一体化后无需使用）
komari-agent-compose.yml  # Agent Docker Compose 模板（Token 已脱敏）
DEPLOYMENT.md             # 完整修改清单、部署步骤、飞牛实际环境与故障排查
```

## 依赖说明

前端依赖通过 `komari-web/package-lock.json` 锁定，克隆后执行 `npm ci` 即可完整安装，无需仓库携带 `node_modules`（体积大且可重建）。后端 Go 依赖通过 `go.mod` / `go.sum` 管理。

## 二进制下载（Releases）

编译好的二进制与镜像包通过 GitHub Releases 分发：

- `komari-linux-amd64`：定制面板 Linux x86_64 成品二进制
- `komari-custom.tar.gz`：完整定制构建包（源码、前端产物、二进制、Agent 缓存）
- `komari-agent-image.tar`：Agent Docker 镜像离线包，`docker load` 导入
- `komari-agent-cache-1.6.20.tar.gz`：常用架构 Agent 预编译缓存

## 使用方法

1. 获取对应版本的官方源码：

   ```bash
   git clone https://github.com/komari-monitor/komari.git
   git clone https://github.com/komari-monitor/komari-web.git
   ```

2. 应用补丁：

   ```bash
   cd komari-web && git apply ../patches/custom-web.patch
   cd ../komari && git apply ../patches/custom-backend.patch
   ```

3. 按 `DEPLOYMENT.md` 构建前端、编译面板并部署。

## 注意

- 本仓库包含完整定制源码；`node_modules`、`dist` 等可重建目录不入库，二进制与镜像包通过 GitHub Releases 分发。
- 官方升级后如补丁冲突，需要先合并再构建。
- 部署前请将 Compose 文件中的 `<YOUR_NODE_TOKEN>` 替换为面板生成的真实 Token。
