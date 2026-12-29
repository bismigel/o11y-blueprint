# Stage 1: Build single-file Svelte 5 UI
FROM node:22-alpine AS ui-builder
WORKDIR /src/ui
COPY ui/package.json ui/package-lock.json* ./
RUN npm ci --no-audit --no-fund || npm install --no-audit --no-fund
COPY ui/ ./
RUN npm run build

# Stage 2: Build static Go binary (CGO_ENABLED=0, pure-Go SQLite, embedded UI)
FROM golang:1.24-alpine AS go-builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY ui/embed.go ./ui/embed.go
COPY --from=ui-builder /src/ui/dist/index.html ./ui/dist/index.html
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /out/o11y-blueprint ./cmd/o11y-blueprint

# Stage 3: Minimal runtime image
FROM alpine:3.21
RUN apk add --no-cache ca-certificates git && \
    adduser -D -u 10001 o11y && \
    mkdir -p /data && chown o11y:o11y /data
COPY --from=go-builder /out/o11y-blueprint /usr/local/bin/o11y-blueprint
USER o11y
WORKDIR /data
EXPOSE 4173
ENTRYPOINT ["o11y-blueprint"]
CMD ["serve", "--host", "0.0.0.0", "--port", "4173", "--db", "/data/workspace.db"]
