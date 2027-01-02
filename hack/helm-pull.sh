#!/usr/bin/env bash
# Download a chart from a Helm repository, trying again when the network drops
# it, and print the path of the archive.
#
#     chart="$(hack/helm-pull.sh <repo-url> <chart> <version>)"
#     helm install <release> "${chart}" ...
#
# Helm does not retry a download, so a single connection reset fails a kind job
# many minutes in, before it has tested anything: that is how the 0.48.1
# release pull request went red. Only the download is retried here, never
# the install. An install that fails has found something, and has left a
# release behind that a second attempt would trip over.
#
# HELM_PULL_ATTEMPTS (5) and HELM_PULL_DELAY (5 seconds, doubled after every
# failure) bound the wait. Helm's own errors go to stderr on every attempt.
set -euo pipefail

[[ $# -eq 3 ]] || { echo "usage: $0 <repo-url> <chart> <version>" >&2; exit 2; }
repo="$1" chart="$2" version="$3"
attempts="${HELM_PULL_ATTEMPTS:-5}"
delay="${HELM_PULL_DELAY:-5}"

# Not removed on exit: the caller installs from it.
dir="$(mktemp -d)"

for ((attempt = 1; ; attempt++)); do
  if helm pull "${chart}" --repo "${repo}" --version "${version}" \
    --destination "${dir}" >&2; then
    break
  fi
  if ((attempt >= attempts)); then
    echo "::error::could not download ${chart} ${version} from ${repo} in ${attempts} attempts" >&2
    exit 1
  fi
  echo "downloading ${chart} ${version} failed (attempt ${attempt} of ${attempts}); trying again in ${delay}s" >&2
  sleep "${delay}"
  delay=$((delay * 2))
done

archives=("${dir}"/*.tgz)
[[ ${#archives[@]} -eq 1 && -f "${archives[0]}" ]] || {
  echo "::error::helm pull reported success and left no chart archive in ${dir}" >&2
  exit 1
}
echo "${archives[0]}"
