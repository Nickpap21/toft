# syntax=docker/dockerfile:1
# The builder runs on the build machine and cross-compiles for the target
# platform (release images are amd64 and arm64, D-61).
FROM --platform=$BUILDPLATFORM golang:1.26-alpine@sha256:30b1e546a9c7fa3b747c2bdba3a0c7bdf3a02ebb4c5b8405d2f948d7e8aac4ec AS builder
WORKDIR /app

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/root/go/pkg/mod \
    go mod download

COPY . .
ARG TARGETOS TARGETARCH
# The release tag (D-61); "dev" when not given.
ARG TOFT_VERSION=dev
RUN --mount=type=cache,target=/root/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    export CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
      LDFLAGS="-X $(go list -m)/pkg/buildinfo.Version=${TOFT_VERSION}" && \
    go build -ldflags "$LDFLAGS" -o /server ./cmd/server/... && \
    go build -ldflags "$LDFLAGS" -o /toft ./cmd/toft && \
    go build -ldflags "$LDFLAGS" -o /toft-git ./cmd/toft-git

# The node agent for both architectures (D-106), whatever this image's: the
# panel serves it to servers. The release job builds this stage on its own
# (--target agent-bins) and signs what it outputs; the image then carries
# those signed binaries from agent-dist/.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine@sha256:30b1e546a9c7fa3b747c2bdba3a0c7bdf3a02ebb4c5b8405d2f948d7e8aac4ec AS agent-build
WORKDIR /app
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/root/go/pkg/mod \
    go mod download
COPY . .
ARG TOFT_VERSION=dev
RUN --mount=type=cache,target=/root/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    for arch in amd64 arm64; do \
      CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -buildvcs=false \
        -ldflags "-s -w -X $(go list -m)/pkg/buildinfo.Version=${TOFT_VERSION}" \
        -o /agent/toft-agent-linux-$arch ./cmd/toft-agent || exit 1; \
    done

FROM scratch AS agent-bins
COPY --from=agent-build /agent/ /

# alpine 3.24 for git 2.54, the oldest toft-git runs on (D-71).
FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
RUN apk add --no-cache ca-certificates tzdata git docker-cli
# Compose: deploys to the control-plane server run `docker compose`.
# buildx: builds there run on BuildKit (D-167); without it `docker build` is
# the classic builder, which has no cache mounts. Each is upstream's release
# binary for this image's architecture, at the version and with the hash in
# internal/dockerplugins/docker-plugins.pin (CI tests with the same ones),
# where Alpine's packages put them: an image is never built with whatever
# Alpine has that day.
ARG TARGETARCH
RUN --mount=type=bind,source=internal/dockerplugins/docker-plugins.pin,target=/tmp/docker-plugins.pin \
    . /tmp/docker-plugins.pin && \
    case "$TARGETARCH" in \
      amd64) arch=x86_64 csum=$compose_sum_amd64 bsum=$buildx_sum_amd64 ;; \
      arm64) arch=aarch64 csum=$compose_sum_arm64 bsum=$buildx_sum_arm64 ;; \
      *) echo "no Compose or buildx binary for '$TARGETARCH'" >&2; exit 1 ;; \
    esac && \
    d=/usr/libexec/docker/cli-plugins && mkdir -p $d && \
    wget -qO $d/docker-compose "https://github.com/docker/compose/releases/download/v$compose_version/docker-compose-linux-$arch" && \
    wget -qO $d/docker-buildx "https://github.com/docker/buildx/releases/download/v$buildx_version/buildx-v$buildx_version.linux-$TARGETARCH" && \
    printf '%s  %s\n' "$csum" $d/docker-compose "$bsum" $d/docker-buildx | sha256sum -c - && \
    chmod +x $d/docker-compose $d/docker-buildx && \
    [ "$(docker compose version --short)" = "$compose_version" ] && \
    [ "$(docker buildx version | cut -d' ' -f2)" = "v$buildx_version" ]
# System git config: git uses a bare repository only when it is named with
# --git-dir or GIT_DIR, never by finding one where it runs (a build context,
# a clone's folder). toft-git names its repositories with --git-dir and runs
# with GIT_CONFIG_NOSYSTEM, so this doesn't reach it.
RUN git config --system safe.bareRepository explicit
# Nixpacks, for Nixpacks builds on the control-plane server: it plans and
# writes the Dockerfile there, and Toft runs the build. The release's static
# binary for this image's architecture, refused unless it has the hash
# recorded here (v1.41.0, taken 2026-11-16).
RUN case "$TARGETARCH" in \
      amd64) arch=x86_64 sum=0f55de7874507b9cf7502113120bd96f2ab6979f78d10eaf2eb2ade9207b3af6 ;; \
      arm64) arch=aarch64 sum=912bd02dd2bb6f9c3a9ed965fe8a68b4aa318dc7a2546e2eca6f2806a894ba39 ;; \
      *) echo "no nixpacks binary for '$TARGETARCH'" >&2; exit 1 ;; \
    esac && \
    wget -qO /tmp/nixpacks.tar.gz "https://github.com/railwayapp/nixpacks/releases/download/v1.41.0/nixpacks-v1.41.0-$arch-unknown-linux-musl.tar.gz" && \
    echo "$sum  /tmp/nixpacks.tar.gz" | sha256sum -c - && \
    tar -xzf /tmp/nixpacks.tar.gz -C /usr/local/bin nixpacks && \
    rm /tmp/nixpacks.tar.gz && \
    nixpacks --version
# The paas-git container runs this image as git (uid 10001): the
# repositories' volume and the socket's directory start out owned by it.
RUN adduser -D -H -u 10001 -s /sbin/nologin git && \
    install -d -o 10001 -g 10001 -m 0750 /var/lib/toft/git /run/toft-git
# Nixpacks' sandbox on the panel's server runs as toft-sandbox (uid 65532,
# internal/docker sandboxUser), and kills every process of its: nothing
# else in this image may run as it.
RUN adduser -D -H -u 65532 -s /sbin/nologin toft-sandbox
ARG TOFT_VERSION=dev
LABEL org.opencontainers.image.version=$TOFT_VERSION
WORKDIR /app
COPY --from=builder /server .
# The CLI, for the panel host: install.sh copies it out (D-61).
COPY --from=builder /toft /usr/local/bin/toft
# git for Toft's repositories, alone in the paas-git container (D-71), and
# its push hooks (D-75): pushes run with core.hooksPath at these links.
COPY --from=builder /toft-git /usr/local/bin/toft-git
RUN install -d /usr/local/lib/toft-git/hooks && \
    ln -s /usr/local/bin/toft-git /usr/local/lib/toft-git/hooks/pre-receive && \
    ln -s /usr/local/bin/toft-git /usr/local/lib/toft-git/hooks/post-receive
# The node agent the panel serves (TOFT_AGENT_DIR, D-106): built above, then
# the release's signed binaries and their .sig over them when agent-dist/
# has them (a local build has only its README).
COPY --from=agent-build /agent/ /usr/share/toft/agent/
COPY agent-dist/ /usr/share/toft/agent/
RUN rm -f /usr/share/toft/agent/README.md
# The release bundle `toft upgrade` installs from this image (D-61, D-63):
# the stack, the panel's Traefik configuration, the migrations and the host
# units. A release is its images and nothing else.
COPY --from=bundle docker-compose.yml /usr/share/toft/bundle/docker-compose.yml
COPY --from=bundle docker-compose.git.yml /usr/share/toft/bundle/docker-compose.git.yml
COPY --from=bundle traefik/dynamic/dynamic.yml /usr/share/toft/bundle/traefik/dynamic/dynamic.yml
COPY --from=bundle install.sh /usr/share/toft/bundle/install.sh
COPY db/migrations/schema.sql db/migrations/premigrate.sql db/migrations/contract.sql db/migrations/atlas.hcl /usr/share/toft/bundle/migrations/
COPY internal/server/firewall.nft internal/server/toft-firewall.service internal/server/toft-backup.sh internal/server/toft-backup.service internal/server/toft-backup.timer cmd/toft/toft-release-check.service cmd/toft/toft-release-check.timer /usr/share/toft/bundle/host/
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --start-interval=1s --retries=3 \
  CMD wget -qO- http://localhost:8080/health 2>/dev/null || exit 1
CMD ["./server"]
