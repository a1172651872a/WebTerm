# WebTerm multi-stage image.
# The final image contains only the Go server and the already-built frontend;
# the data volume is kept outside the image so upgrades preserve sessions,
# credentials, recordings and the encryption key.

FROM node:22-alpine AS frontend
WORKDIR /src/web
ARG NPM_REGISTRY=https://registry.npmjs.org
COPY web/package.json web/package-lock.json ./
RUN npm ci --ignore-scripts --registry="$NPM_REGISTRY"
COPY web/ ./
RUN npm run build
WORKDIR /src
COPY scripts/check-licenses.mjs scripts/license-audit.mjs ./scripts/
RUN node scripts/check-licenses.mjs --npm-only --output /out/licenses

FROM golang:1.24-alpine AS backend
WORKDIR /src
ARG GOPROXY=https://proxy.golang.org,direct
ARG ALPINE_REPOSITORY=https://dl-cdn.alpinelinux.org/alpine
RUN sed -i "s|https://dl-cdn.alpinelinux.org/alpine|${ALPINE_REPOSITORY}|" /etc/apk/repositories \
    && apk add --no-cache nodejs
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=frontend /src/web/dist ./web/dist
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags='-s -w' -o /out/webterm ./cmd/webterm
RUN node scripts/check-licenses.mjs --go-only --output /out/licenses

FROM node:22-alpine AS license-manifest
COPY --from=frontend /out/licenses/npm /out/licenses/npm
COPY --from=frontend /out/licenses/inventory.json /out/npm-inventory.json
COPY --from=backend /out/licenses/go /out/licenses/go
COPY --from=backend /out/licenses/Go-LICENSE /out/licenses/Go-LICENSE
COPY --from=backend /out/licenses/inventory.json /out/go-inventory.json
RUN node -e 'const fs = require("node:fs"); const npm = JSON.parse(fs.readFileSync("/out/npm-inventory.json")); const go = JSON.parse(fs.readFileSync("/out/go-inventory.json")); fs.writeFileSync("/out/licenses/inventory.json", JSON.stringify({ npm: npm.npm, go: go.go }, null, 2) + "\n")'

FROM alpine:3.22
ARG ALPINE_REPOSITORY=https://dl-cdn.alpinelinux.org/alpine
RUN sed -i "s|https://dl-cdn.alpinelinux.org/alpine|${ALPINE_REPOSITORY}|" /etc/apk/repositories \
    && apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 10001 webterm \
    && adduser -S -D -H -u 10001 -G webterm webterm \
    && mkdir -p /app/data /app/web \
    && chown -R 10001:10001 /app
COPY --from=backend /out/webterm /usr/local/bin/webterm
COPY --from=frontend /src/web/dist /app/frontend
COPY --from=license-manifest /out/licenses /app/licenses
COPY LICENSE NOTICE /app/
COPY docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
RUN chmod 0755 /usr/local/bin/webterm /usr/local/bin/docker-entrypoint.sh
USER 10001:10001
WORKDIR /app
VOLUME ["/app/data"]
EXPOSE 8080
ENV WEBTERM_LISTEN=0.0.0.0:8080 \
    WEBTERM_DATA_DIR=/app/data \
    WEBTERM_WEB_DIR=/app/web
HEALTHCHECK --interval=10s --timeout=3s --start-period=10s --retries=6 \
  CMD wget -qO- http://127.0.0.1:8080/healthz >/dev/null || exit 1
ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
CMD []
