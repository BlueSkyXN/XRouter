ARG GO_VERSION=1.27
FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-alpine AS build
WORKDIR /src
ARG VERSION=dev
ARG COMMIT=unknown
ARG DATE=unknown
ARG TARGETOS
ARG TARGETARCH
COPY platform/go.mod platform/go.sum* ./
COPY platform/ ./
RUN target_os="${TARGETOS:-$(go env GOOS)}"; \
    target_arch="${TARGETARCH:-$(go env GOARCH)}"; \
    CGO_ENABLED=0 GOOS="${target_os}" GOARCH="${target_arch}" go build -trimpath \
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
EXPOSE 8090
VOLUME ["/app/platform-data"]
ENTRYPOINT ["/app/xrouter-platform"]
CMD []
