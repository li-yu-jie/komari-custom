# 构建阶段：编译 komari-dl 服务本身（纯 Go 标准库，无第三方依赖）
FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod server.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/komari-dl .

# 运行阶段：保留 Go 与 Git，用于按需编译 komari-agent；服务自身为静态二进制，无需 Python
FROM golang:1.25-alpine
RUN apk add --no-cache git curl ca-certificates
ENV GOPROXY=https://goproxy.cn,direct \
    PORT=8080 \
    AGENT_VERSION=1.6.20
COPY --from=build /out/komari-dl /usr/local/bin/komari-dl
EXPOSE 8080
CMD ["komari-dl"]
