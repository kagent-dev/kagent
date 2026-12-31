### STAGE 1: base image
ARG BASE_IMAGE_REGISTRY=cgr.dev
ARG ALPINE_VERSION=3.24
ARG BUILDPLATFORM
FROM --platform=$BUILDPLATFORM $BASE_IMAGE_REGISTRY/chainguard/go:latest AS builder
ARG TARGETARCH
ARG TARGETPLATFORM
ARG BUILDPLATFORM

# Which package to build (e.g. ./core/cmd/controller, adk/cmd/main.go)
ARG BUILD_PACKAGE=./core/cmd/controller

WORKDIR /workspace
# Copy the Go module manifests
COPY go.mod go.sum .
# Copy all source
COPY api/ api/
COPY core/ core/
COPY adk/ adk/
COPY harness/ harness/
COPY pkg/ pkg/
COPY third_party/ third_party/

# Build
ARG LDFLAGS
RUN --mount=type=cache,target=/root/go/pkg/mod,rw             \
    --mount=type=cache,target=/root/.cache/go-build,rw        \
    echo "Building on $BUILDPLATFORM -> linux/$TARGETARCH" && \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -ldflags "$LDFLAGS" -o /app "$BUILD_PACKAGE"

### STAGE 2: final image
FROM alpine:${ALPINE_VERSION}
ARG TARGETPLATFORM

# The runtime user gets a passwd entry and a home it owns: commands an agent
# runs (git config --global, CLIs that keep a config under $HOME/.config)
# write there.
RUN apk upgrade --no-cache && apk add --no-cache bash ca-certificates git && \
    addgroup -S -g 65532 kagent && \
    adduser -S -D -u 65532 -G kagent -h /home/kagent kagent && \
    mkdir -p /config /skills /plugins /data/plugins && \
    chown -R 65532:65532 /config /skills /plugins /data

WORKDIR /
COPY --from=builder /app /app
USER 65532:65532
ENV HOME=/home/kagent
ARG VERSION

LABEL org.opencontainers.image.source=https://github.com/kagent-dev/kagent
LABEL org.opencontainers.image.description="Kagent app is the UI and apiserver for running agents."
LABEL org.opencontainers.image.version="$VERSION"

ENTRYPOINT ["/app"]
