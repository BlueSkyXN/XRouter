ARG GO_VERSION=1.27
FROM --platform=$BUILDPLATFORM node:22-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --ignore-scripts
COPY web/index.html web/tsconfig.json web/vite.config.ts ./
COPY web/src ./src
RUN npm run check && npm run build:platform

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-alpine AS build
WORKDIR /src
ARG VERSION=dev
ARG COMMIT=unknown
ARG DATE=unknown
ARG TARGETOS
ARG TARGETARCH
COPY platform/go.mod platform/go.sum ./
RUN go mod download
COPY platform/*.go ./
COPY --from=web /src/platform/ui ./ui
RUN target_os="${TARGETOS:-$(go env GOOS)}"; \
    target_arch="${TARGETARCH:-$(go env GOARCH)}"; \
    CGO_ENABLED=0 GOOS="${target_os}" GOARCH="${target_arch}" go build -tags webui -trimpath \
      -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${DATE}" \
      -o /out/xrouter-platform .

FROM alpine:3.24
WORKDIR /app
ARG VERSION=dev
ARG COMMIT=unknown
ARG DATE=unknown
LABEL org.opencontainers.image.title="XRouter Platform" \
      org.opencontainers.image.description="Model service and governance platform for the XRouter gateway" \
      org.opencontainers.image.source="https://github.com/BlueSkyXN/XRouter" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT}" \
      org.opencontainers.image.created="${DATE}"
RUN apk add --no-cache ca-certificates tzdata && \
    adduser -D -H -s /sbin/nologin xrouter
COPY --from=build /out/xrouter-platform /app/xrouter-platform
RUN mkdir -p /app/platform-data && chown -R xrouter /app
USER xrouter
ENV PLATFORM_DB=/app/platform-data/platform.db
ENV PLATFORM_LISTEN=0.0.0.0:8090
EXPOSE 8090
VOLUME ["/app/platform-data"]
ENTRYPOINT ["/app/xrouter-platform"]
CMD []
