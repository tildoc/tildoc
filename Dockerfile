# syntax=docker/dockerfile:1
# Targets:
#   server  – REST API, WebDAV, S3, SFTP (+ web UI for single-container use)
#   worker  – background jobs
#   nginx   – TLS termination, serves the web UI, proxies API/WebDAV/S3

FROM node:24-alpine AS web
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM golang:1.27-trixie AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/tildoc ./cmd/tildoc
# The version comes from the repository (no .git in the context: "dev"). Only
# this step repeats on a new commit: it relinks what was compiled above.
COPY go.mod .gi[t] /vcs/
RUN V=$(git --git-dir=/vcs describe --tags --long --always 2>/dev/null || echo dev) \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X github.com/tildoc/tildoc/internal/version.Version=$V" -o /out/tildoc ./cmd/tildoc \
 && rm -rf /vcs

# The manifests of the shipped plugins: their code stays in its own images.
FROM debian:trixie-slim AS plugin-manifests
COPY plugins/ /src/
RUN mkdir -p /out && for f in /src/*/manifests/*.json; do if [ -e "$f" ]; then cp "$f" /out/; fi; done

FROM debian:trixie-slim AS base
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates tzdata \
 && rm -rf /var/lib/apt/lists/* \
 && useradd --system --uid 10001 --user-group --home-dir /data --no-create-home tildoc \
 && mkdir -p /data /backups && chown tildoc:tildoc /data /backups && chmod 700 /backups
COPY --from=build /out/tildoc /usr/local/bin/tildoc
COPY --from=plugin-manifests /out/ /etc/tildoc/plugins-shipped/
ENV TILDOC_DATA_DIR=/data TILDOC_BACKUP_DIR=/backups
VOLUME /data /backups
ENTRYPOINT ["tildoc"]

FROM base AS worker
USER tildoc
CMD ["worker"]

FROM nginx:1.29-alpine AS nginx
RUN apk add --no-cache openssl
COPY deploy/nginx/tildoc.conf.template /etc/nginx/templates/default.conf.template
COPY deploy/nginx/10-tildoc-cert.sh /docker-entrypoint.d/10-tildoc-cert.sh
COPY --from=web /web/build /usr/share/nginx/html
RUN chmod +x /docker-entrypoint.d/10-tildoc-cert.sh && rm -f /etc/nginx/conf.d/default.conf \
 && sed -i '/^user /d' /etc/nginx/nginx.conf \
 && mkdir -p /etc/nginx/certs && chown nginx:nginx /etc/nginx/certs
USER nginx
EXPOSE 443 9443

FROM base AS server
COPY --from=web /web/build /srv/ui
ENV TILDOC_UI_DIR=/srv/ui
USER tildoc
EXPOSE 8080 9000 2222
CMD ["serve"]
