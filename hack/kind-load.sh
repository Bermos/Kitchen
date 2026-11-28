#!/usr/bin/env bash
# Load images from the host's Docker into a kind cluster, one platform only.
#
#     hack/kind-load.sh [--name <cluster>] <image>...
#
# This is `kind load docker-image` with one difference, and the difference is
# the whole reason the script exists. Docker 29 stores images in containerd
# (the containerd image store is its default, and GitHub's ubuntu-26.04 runner
# image ships it), and an image *pulled* there keeps the registry's whole
# multi-platform index while holding the layers of the host's platform alone.
# `docker save` exports that index as it is, and kind imports the archive with
# `ctr images import --all-platforms`, which then asks for the layers of every
# other platform and fails:
#
#     ctr: content digest sha256:…: not found
#
# An image built on the runner with `load: true` has one platform and loads
# either way, which is why the failure only ever named pulled dependencies.
# `docker save --platform` exports the one platform the node runs, and that
# archive imports cleanly however kind imports it.
set -euo pipefail

cluster=kind
if [[ "${1:-}" == "--name" ]]; then
  cluster="${2:?--name needs a cluster name}"
  shift 2
fi
[[ $# -gt 0 ]] || { echo "usage: $0 [--name <cluster>] <image>..." >&2; exit 2; }

platform=$(docker version --format '{{.Server.Os}}/{{.Server.Arch}}')
archive=$(mktemp --suffix=.tar)
trap 'rm -f "${archive}"' EXIT

for image in "$@"; do
  docker save --platform "${platform}" --output "${archive}" "${image}"
  kind load image-archive --name "${cluster}" "${archive}"
done
