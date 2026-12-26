# syntax=docker/dockerfile:1

# Image of this fork, built completely from this source tree: the web page
# first, then the server, then a small run-time image.
#
# This file is ours.  Upstream's docker/build.Dockerfile packs binaries that
# were built before by the release scripts; this one needs only Docker.  The
# run-time stage is kept the same as upstream's, so that the two images behave
# the same way.
#
# Build it with scripts/homelab/build-image.sh.

FROM node:24-alpine AS web

WORKDIR /app

COPY client_v2/package.json client_v2/package-lock.json client_v2/
RUN --mount=type=cache,id=homelab-npm,target=/root/.npm \
	npm --prefix client_v2 --quiet --no-progress ci

COPY client_v2 client_v2

# The web page reads the list of languages from this file in the root of the
# tree (the "Twosky" alias in client_v2/tsconfig.json).
COPY .twosky.json ./

# Webpack writes the result to /app/build.
RUN npm --prefix client_v2 run build-prod

FROM golang:1.27.5-alpine AS server

ARG VERSION
ARG COMMIT_TIME

ENV CGO_ENABLED=0 \
	GOAMD64=v1 \
	GOFLAGS=-buildvcs=false \
	GOTELEMETRY=off \
	GOTOOLCHAIN=local

WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,id=homelab-gomod,target=/go/pkg/mod \
	go mod download

COPY . .
COPY --from=web /app/build ./build

# The same flags as scripts/make/go-build.sh.
RUN --mount=type=cache,id=homelab-gomod,target=/go/pkg/mod \
	--mount=type=cache,id=homelab-gobuild,target=/root/.cache/go-build \
	test -n "${VERSION}" && test -n "${COMMIT_TIME}" && \
	pkg='github.com/AdguardTeam/AdGuardHome/internal/version' && \
	go build \
		--trimpath \
		--ldflags="-s -w -X ${pkg}.version=${VERSION} -X ${pkg}.channel=release -X ${pkg}.committime=${COMMIT_TIME}" \
		-o /out/AdGuardHome \
		.

FROM alpine:3.23

ARG BUILD_DATE
ARG VCS_REF
ARG VERSION

LABEL \
	org.opencontainers.image.created=$BUILD_DATE \
	org.opencontainers.image.description="Squelch, a fork of AdGuard Home with changes for a home lab. Not affiliated with AdGuard." \
	org.opencontainers.image.licenses="GPL-3.0" \
	org.opencontainers.image.revision=$VCS_REF \
	org.opencontainers.image.source="https://github.com/vinayshivaram30/squelch" \
	org.opencontainers.image.title="squelch" \
	org.opencontainers.image.version=$VERSION

RUN apk --no-cache add ca-certificates libcap tzdata && \
	mkdir -p /opt/adguardhome/conf /opt/adguardhome/work && \
	chown -R nobody: /opt/adguardhome

COPY \
	--chmod=0755 \
	--chown=nobody:nogroup \
	--from=server \
	/out/AdGuardHome \
	/opt/adguardhome/AdGuardHome

RUN setcap 'cap_net_bind_service=+eip' /opt/adguardhome/AdGuardHome

EXPOSE 53/tcp 53/udp \
	67/udp \
	68/udp \
	80/tcp \
	443/tcp 443/udp \
	853/tcp 853/udp \
	3000/tcp 3000/udp \
	5443/tcp 5443/udp \
	6060/tcp

WORKDIR /opt/adguardhome/work

ENTRYPOINT ["/opt/adguardhome/AdGuardHome"]

# --no-check-update is required for this fork: the built-in updater installs
# upstream's binary, which would replace our build.
CMD [ \
	"--no-check-update", \
	"-c", "/opt/adguardhome/conf/AdGuardHome.yaml", \
	"-w", "/opt/adguardhome/work" \
]
