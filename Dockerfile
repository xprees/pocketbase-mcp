# syntax=docker/dockerfile:1

# The build stage runs on the builder's own CPU and cross-compiles, so it never needs QEMU.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG TARGETOS TARGETARCH
ARG IMAGE_VERSION=dev
# Only the sign-in test server changes this.
ARG PACKAGE=./cmd/pocketbase
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.imageVersion=${IMAGE_VERSION}" \
    -o /out/pocketbase "$PACKAGE"

FROM alpine:3.24
RUN apk add --no-cache ca-certificates tzdata \
 && addgroup -g 10001 pocketbase \
 && adduser -D -H -u 10001 -G pocketbase pocketbase \
 && mkdir -p /pb/pb_data /pb/pb_hooks /pb/pb_migrations \
 && chown -R pocketbase:pocketbase /pb/pb_data
COPY --from=build /out/pocketbase /pb/pocketbase

WORKDIR /pb
USER 10001:10001
VOLUME /pb/pb_data
EXPOSE 8080
STOPSIGNAL SIGTERM

HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
  CMD wget -qO /dev/null http://127.0.0.1:8080/api/health || exit 1

ENTRYPOINT ["/pb/pocketbase"]
# If PB_ENCRYPTION_KEY is set it must be exactly 32 characters. It encrypts stored settings.
CMD ["serve", "--http=0.0.0.0:8080", "--dir=/pb/pb_data", "--encryptionEnv=PB_ENCRYPTION_KEY"]
