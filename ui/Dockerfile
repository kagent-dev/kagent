### STAGE 1: Dependencies
ARG BASE_IMAGE_REGISTRY=cgr.dev
ARG NGINX_DIGEST=sha256:faf8c04a996ab78cbdb2a94afbf5ab8c7c3eeaba04a250bf6cd32ddcc4576af5
ARG GO_IMAGE=golang:1.27.5-alpine@sha256:373193bcdbf03ded14f4fce730caddd5fd877bebf719d7829c50a75589e45c8d
ARG NODE_IMAGE=node:24.22.1-alpine@sha256:06d7adf3e0ef61a13f1d28682726366f97a15aa1888c934d3ecec86c33918b53
ARG BUILDPLATFORM
FROM --platform=$BUILDPLATFORM $NODE_IMAGE AS deps

ENV DO_NOT_TRACK=1

WORKDIR /app/ui

# Yarn 4 is committed at the yarnPath in .yarnrc.yml, and the image's bundled
# yarn hands off to it, so the build never downloads Yarn and the image and a
# developer machine resolve the lockfile identically. `--immutable` fails the
# build if yarn.lock would have to change.
COPY package.json yarn.lock .yarnrc.yml ./
COPY .yarn/releases .yarn/releases
RUN yarn install --immutable

### STAGE 2: Build
FROM --platform=$BUILDPLATFORM deps AS builder

# Copy source files
COPY . .

# Produces a static bundle in dist/. `yarn build` type-checks first, so a type
# error fails the image build rather than shipping.
#
# The mock service worker is a development and e2e fixture. It is dropped here
# rather than in the runtime COPY so it cannot reach the image at all: a worker
# sitting at the production web root is one build-mode mistake away from being
# registered and serving fixtures to real users. It stays in the repo, where dev
# and Playwright need it.
RUN yarn build \
    && rm -f dist/mockServiceWorker.js

### STAGE 3: Entrypoint
# A static binary, so the runtime image needs no shell to render settings at start.
FROM --platform=$BUILDPLATFORM $GO_IMAGE AS entrypoint
ARG TARGETARCH
WORKDIR /src
COPY entrypoint/ .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w" -o /entrypoint . \
    # nginx opens its compiled-in error log before reading the config; on a read-only root that logs an alert.
    && mkdir -p /logs && ln -s /dev/stderr /logs/error.log

### STAGE 4: Runtime
# Distroless nginx: no shell or package manager. The entrypoint renders
# env-config.js from env on every start into /tmp, the writable emptyDir under a
# read-only root filesystem, then execs nginx.
FROM $BASE_IMAGE_REGISTRY/chainguard/nginx:latest@${NGINX_DIGEST} AS final

COPY --from=entrypoint /entrypoint /usr/local/bin/entrypoint
COPY --from=entrypoint /logs/ /var/lib/nginx/logs/
COPY --from=builder /app/ui/dist /usr/share/nginx/html

EXPOSE 8080
ARG VERSION
# The commit and build date belong to the image, so they are baked in here; the chart supplies the version.
ARG GIT_COMMIT
ARG BUILD_DATE
ENV KAGENT_UI_COMMIT=$GIT_COMMIT
ENV KAGENT_UI_BUILD_DATE=$BUILD_DATE

LABEL org.opencontainers.image.source=https://github.com/kagent-dev/kagent
LABEL org.opencontainers.image.description="Kagent app is the UI and apiserver for running agents."
LABEL org.opencontainers.image.authors="Kagent Creators 🤖"
LABEL org.opencontainers.image.version="$VERSION"

USER 1001

ENTRYPOINT ["/usr/local/bin/entrypoint"]
CMD []
