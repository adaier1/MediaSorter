# mediasorter 影视整理服务 —— 多阶段构建
# 阶段1：golang 编译（CGO + ONNX Runtime 头文件）
# 阶段2：alpine 运行时（自带 libonnxruntime.so，CPU 推理）

# ---------- 构建阶段 ----------
# 注意：ONNX Runtime 官方 Linux 库为 glibc 构建，必须用 glibc 基础镜像编译
# （alpine 的 musl 无法链接 libonnxruntime.so）
FROM golang:1.26 AS builder

ENV CGO_ENABLED=1
ENV GOFLAGS=-buildvcs=false
# 国内网络走 goproxy.cn；海外网络可改回 https://proxy.golang.org,direct
ENV GOPROXY=https://goproxy.cn,direct

WORKDIR /src

# 先拷贝依赖清单，利用构建缓存
COPY go.mod go.sum ./
RUN go mod download

# 拷贝源码与 Linux 版 ONNX Runtime 头文件
COPY . .

# 编译（链接 third_party 下的 Linux 动态库）
RUN CGO_CFLAGS="-I/src/third_party/onnxruntime-linux-x64-1.32.0/include" \
    CGO_LDFLAGS="-L/src/third_party/onnxruntime-linux-x64-1.32.0/lib -lonnxruntime" \
    go build -trimpath -ldflags="-s -w" -o /out/mediasorter ./cmd/mediasorter

# ---------- 运行阶段 ----------
# 与构建镜像保持 glibc 一致，确保 libonnxruntime.so 可正常加载
FROM debian:bookworm-slim

# AI 推理需要的基础库（ONNX Runtime CPU 依赖）
RUN apt-get update && apt-get install -y --no-install-recommends \
        ca-certificates tzdata libstdc++6 libgcc-s1 wget \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /app

# 可执行文件
COPY --from=builder /out/mediasorter /app/mediasorter
# ONNX Runtime 动态库（运行时链接）
COPY --from=builder /src/third_party/onnxruntime-linux-x64-1.32.0/lib/libonnxruntime.so.1.32.0 /usr/local/lib/
RUN ln -s /usr/local/lib/libonnxruntime.so.1.32.0 /usr/local/lib/libonnxruntime.so.1 \
    && ln -s /usr/local/lib/libonnxruntime.so.1.32.0 /usr/local/lib/libonnxruntime.so

ENV LD_LIBRARY_PATH=/usr/local/lib
ENV MEDIASORTER_CONFIG=/data/config.json
ENV MEDIASORTER_DATA=/data
ENV TZ=Asia/Shanghai

# 应用数据（配置/日志）、识别模型、本地媒体目录分别独立挂载
VOLUME ["/data", "/models", "/media"]

EXPOSE 8090

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8090/api/health >/dev/null 2>&1 || exit 1

ENTRYPOINT ["/app/mediasorter"]
