FROM alpine:3.20
ARG APK_MIRROR=mirrors.aliyun.com
RUN sed -i "s#dl-cdn.alpinelinux.org#${APK_MIRROR}#g" /etc/apk/repositories \
    && apk add --no-cache ca-certificates tzdata
ENV TZ=Asia/Shanghai \
    CONFIG_PATH=/data/config.yaml
WORKDIR /app
COPY tg-finish-linux /app/tg-finish
RUN chmod +x /app/tg-finish
EXPOSE 8897
HEALTHCHECK --interval=30s --timeout=5s --retries=3 --start-period=10s \
  CMD ["/app/tg-finish", "health"]

ENTRYPOINT ["/app/tg-finish"]
