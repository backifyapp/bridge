# Official Backify Bridge image, with Docker support (docker mode).
# Bundles the docker CLI, which the helper uses to export volumes and inspect
# containers. Mount the Docker socket and the config:
#
#   docker run -d --name backify-bridge \
#     -v /var/run/docker.sock:/var/run/docker.sock \
#     -v /etc/backify-bridge:/etc/backify-bridge \
#     ghcr.io/backifyapp/bridge
#
# Access to the Docker socket is ROOT-EQUIVALENT on the host — only use it on
# servers where you trust Backify's control over Docker.
#
# The image runs as an UNPRIVILEGED user, 65534:65534 ("nobody"), never root.
# What that means for the mounts:
#  - Config directory: /etc/backify-bridge is pre-created owned by 65534 (0700),
#    so a named volume works out of the box. A HOST directory bind-mounted there
#    must be writable by uid/gid 65534:  chown -R 65534:65534 /etc/backify-bridge
#    A config previously written by a root container (root:root 0600) needs that
#    same chown. If you cannot change ownership, run as root explicitly with
#    `--user 0:0` (not recommended).
#  - Kubernetes: with pod securityContext fsGroup: 65534 the kubelet gives the
#    volume group 65534 and adds group rw, so existing root-owned files become
#    readable/writable by this user. The "enroll" initContainer works too (sh
#    is present in alpine).
#    hostPath/local-path volumes ignore fsGroup: chown them in an initContainer.
#  - Docker socket (docker mode): /var/run/docker.sock is usually root:docker
#    0660, which this user cannot open. Add the host's docker GID:
#      --group-add "$(stat -c %g /var/run/docker.sock)"
#    The container then has root-equivalent power over the host, as warned above,
#    but the Bridge process itself is not uid 0.
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# The release workflow passes the tag; a local build falls back to "dev". It used
# to be hardcoded to "docker", so the dashboard showed every containerised agent
# as running version "docker" — useless for knowing what is deployed.
ARG VERSION=dev
RUN CHISEL=$(go list -m -f '{{.Version}}' github.com/jpillora/chisel | sed 's/^v//') && \
    CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION} -X github.com/jpillora/chisel/share.BuildVersion=${CHISEL}" \
      -o /backify-bridge ./cmd/backify-bridge

FROM alpine:3
RUN apk add --no-cache ca-certificates docker-cli
COPY --from=build /backify-bridge /usr/local/bin/backify-bridge
# Numeric uid:gid so Kubernetes can verify runAsNonRoot. 65534 = nobody.
RUN mkdir -p /etc/backify-bridge && chown 65534:65534 /etc/backify-bridge && chmod 0700 /etc/backify-bridge
USER 65534:65534
ENTRYPOINT ["backify-bridge"]
CMD ["run"]
