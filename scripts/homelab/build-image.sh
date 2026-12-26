#!/bin/sh

# Builds the Docker image of this fork from the current source tree.
#
# Usage:
#
#	VERSION=v1.0.3-home.1 sh ./scripts/homelab/build-image.sh
#
# VERSION is the upstream release that the home branch is based on, then
# "-home." and our own build number.  IMAGE sets the image name.

set -e -f -u

version="${VERSION:?set VERSION, for example v1.0.3-home.1}"
image="${IMAGE:-homelab/dns-home}"
readonly version image

commit_time="$(git log -1 --pretty=%ct)"
revision="$(git rev-parse --short HEAD)"
build_date="$(date -u +'%Y-%m-%dT%H:%M:%SZ')"
readonly commit_time revision build_date

docker build \
	--file ./docker/homelab.Dockerfile \
	--build-arg "VERSION=${version}" \
	--build-arg "COMMIT_TIME=${commit_time}" \
	--build-arg "VCS_REF=${revision}" \
	--build-arg "BUILD_DATE=${build_date}" \
	--tag "${image}:${version#v}" \
	--tag "${image}:latest" \
	.

echo "built ${image}:${version#v} from ${revision}"
