# ---- build stage ----
FROM golang:1.26-alpine AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOOS=linux GOPROXY=https://goproxy.cn,direct
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN go build -trimpath -ldflags="-s -w" -o /out/tg-finish .

# ---- runtime stage ----
FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata
ENV TZ=Asia/Shanghai \
    CONFIG_PATH=/data/config.yaml
WORKDIR /app
COPY --from=build /out/tg-finish /app/tg-finish
EXPOSE 8897
HEALTHCHECK --interval=30s --timeout=5s --retries=3 --start-period=10s \
  CMD ["/app/tg-finish", "health"]

ENTRYPOINT ["/app/tg-finish"]
