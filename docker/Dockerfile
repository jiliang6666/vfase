FROM alpine:3.20
RUN apk add --no-cache ffmpeg ca-certificates tzdata \
 && adduser -D -u 1000 -h /app vfast \
 && mkdir -p /app/data && chown -R vfast:vfast /app
WORKDIR /app
COPY vfast /app/vfast
RUN chmod +x /app/vfast
USER vfast
ENV TZ=Asia/Shanghai
EXPOSE 8090
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
  CMD wget -qO- http://127.0.0.1:8090/health || exit 1
ENTRYPOINT ["/app/vfast"]
CMD ["-config", "/app/config.json"]
