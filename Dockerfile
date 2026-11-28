# Three stages: web UI (Node), binary (Go, static, no cgo), runtime.
#
# Build-time proxy env vars are optional: `docker compose build` forwards
# HTTP_PROXY/HTTPS_PROXY/NO_PROXY from .env. An internal Debian mirror can be
# set with APT_DEBIAN/APT_DEBIAN_SECURITY (defaults use plain http).

ARG APT_DEBIAN=http://deb.debian.org/debian
ARG APT_DEBIAN_SECURITY=http://deb.debian.org/debian-security

FROM node:22-bookworm-slim AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.24-bookworm AS bin
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/code418 ./cmd/code418

# Runtime: agents run shell commands in the repos, so the image carries the usual tools:
# git, bash, curl, python3, and Node (npx) because many MCP plugins ship as npm packages.
FROM node:22-bookworm-slim
ARG APT_DEBIAN
ARG APT_DEBIAN_SECURITY
RUN set -eux; \
    printf 'deb %s bookworm main\ndeb %s bookworm-updates main\ndeb %s bookworm-security main\n' \
      "$APT_DEBIAN" "$APT_DEBIAN" "$APT_DEBIAN_SECURITY" > /etc/apt/sources.list; \
    rm -rf /etc/apt/sources.list.d/*; \
    apt-get update; \
    apt-get install -y --no-install-recommends ca-certificates git bash curl python3 tini procps; \
    rm -rf /var/lib/apt/lists/*; \
    git config --system --add safe.directory '*'
COPY --from=bin /out/code418 /usr/local/bin/code418
COPY --from=web /src/web/dist /opt/code418/web
COPY scripts/mcp_search_stub.py /opt/code418/scripts/

ENV CODE418_HOME=/var/lib/code418 \
    CODE418_ADDR=0.0.0.0:4180 \
    HOME=/var/lib/code418/home
# The volume holds the SQLite DB, master.key and admin.token. Keep it private to the runtime user
# (UID/GID 1000 by default, matching docker-compose's `user:`); set UID/GID in .env to match your host.
RUN mkdir -p /var/lib/code418/home && chown -R 1000:1000 /var/lib/code418 && chmod 0700 /var/lib/code418
VOLUME /var/lib/code418
EXPOSE 4180
# tini reaps orphaned processes: agents and their commands run in their own process groups.
ENTRYPOINT ["tini", "--"]
CMD ["code418", "serve", "--web", "/opt/code418/web"]