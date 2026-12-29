# syntax=docker/dockerfile:1
#
# The SyncBinder container image: every program of the module, built
# without cgo, on a small base. The image holds no configuration and no keys.
#
# Build with `make image VERSION=<version>`; the base images are pinned by
# index digest (docs/developers/toolchain.md).

ARG GO_IMAGE=golang:1.27.5-alpine3.24@sha256:73ccbb50bd7aee45389a12248d61e76f144a841429551fd6208201b535b09868
ARG BASE_IMAGE=alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf

FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOTOOLCHAIN=local \
	go build -trimpath \
	-ldflags "-X github.com/croessner/syncbinder/internal/buildinfo.Version=${VERSION}" \
	-o /out/ ./cmd/...

FROM ${BASE_IMAGE}
ARG VERSION=dev
RUN apk add --no-cache ca-certificates tzdata \
	&& addgroup -g 2000 syncbinder && adduser -D -H -s /sbin/nologin -u 2001 -G syncbinder syncbinder
COPY --from=build /out/ /usr/local/bin/
LABEL org.opencontainers.image.title="SyncBinder" \
	org.opencontainers.image.source="https://github.com/croessner/syncbinder" \
	org.opencontainers.image.licenses="GPL-3.0-only" \
	org.opencontainers.image.version="${VERSION}"
USER 2001:2000
CMD ["syncbinder", "--version"]
