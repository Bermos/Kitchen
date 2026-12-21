#!/usr/bin/env bash
# Fill the bundled registry's volume to the last byte and watch it recover by
# itself (#650), with the zot image and configuration the chart renders and
# the registry keeper built from this checkout.
#
# What this exists for is a failure no rendered manifest can show. zot's
# garbage collector rewrites every repository's index.json through a
# temporary file on the same volume, on every run, so on a volume with no
# bytes free the collection of every repository fails — and a registry full
# because nothing was collected cannot collect anything. The keeper holds a
# reserve on the volume and releases it when — and only when — the collector
# fails for lack of room, so that it is the collector that gets the space.
# So the script, on the chart's default reserve and floor and the keeper's
# own check cadence:
#
#   1. starts zot and the keeper as the registry's pod runs them — two
#      containers sharing a network namespace, the registry's volume (here a
#      tmpfs the size of the reserve plus a few hundred MiB, so it can be
#      filled) and zot's log, as the pod's user;
#   2. waits for the keeper to put its 1Gi reserve in place;
#   3. pushes images and removes their tags as the prune pass would, so that
#      garbage waits for the collector's next run;
#   4. meanwhile pushes fill the volume until the registry refuses one, and
#      the last bytes are written by hand — and the keeper, checking every
#      30 seconds as it ships, keeps its reserve: free space falling below
#      the floor must not hand the reserve to the pushes;
#   5. waits for the collector to fail with ENOSPC, and the keeper to release
#      the reserve because of it — and restarts the keeper's container, which
#      must come back still knowing that;
#   6. waits for the collector to succeed for every repository and reclaim
#      the untagged images, and the keeper to put the reserve back;
#   7. pushes again.
#
# The one value moved off the chart's defaults is how often the collector
# runs and how soon it deletes: 90 seconds, so steps 3 and 4 finish — and the
# keeper checks the full volume at least once — before its first run.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
HELM="${HELM:-helm}"
CHART="${CHART:-${HERE}/../charts/kitchen}"
WORK="$(mktemp -d)"
RUN="kitchen-registry-full-volume-$$"
ZOT="${RUN}-zot"
KEEPER="${RUN}-keeper"
DATA="${RUN}-data"
LOGS="${RUN}-log"
cleanup() {
  docker rm --force "${ZOT}" "${KEEPER}" >/dev/null 2>&1 || true
  docker volume rm --force "${DATA}" "${LOGS}" >/dev/null 2>&1 || true
  rm -rf "${WORK}"
}
trap cleanup EXIT

# A collector that runs every 90 seconds and deletes what is untagged at
# once. Everything else, the reserve and its floor included, is the chart's.
"${HELM}" template kitchen "${CHART}" --namespace kitchen-system \
  --set kitchen.baseDomain=apps.example.com \
  --set kitchen.tls.acme.email=platform@example.com \
  --set kitchen.tls.acme.dns01.cloudflare.apiTokenSecretName=cloudflare-api-token \
  --set registry.retention.gcInterval=90s \
  --set registry.retention.gcDelay=1s \
  --set registry.retention.delay=1s \
  -s templates/registry/configmap.yaml \
  -s templates/registry/secret.yaml \
  -s templates/registry/statefulset.yaml > "${WORK}/rendered.yaml"

python3 - "${WORK}" <<'EXTRACT'
import json, pathlib, shlex, sys, yaml

work = pathlib.Path(sys.argv[1])
objects = [d for d in yaml.safe_load_all((work / "rendered.yaml").read_text()) if d]
by_kind = {d["kind"]: d for d in objects}
config = json.loads(by_kind["ConfigMap"]["data"]["config.json"])
secret = by_kind["Secret"]["stringData"]
pod = by_kind["StatefulSet"]["spec"]["template"]["spec"]
containers = {c["name"]: c for c in pod["containers"]}
if "keeper" not in containers:
    sys.exit("::error::the registry's pod has no keeper container")
registry, keeper = containers["registry"], containers["keeper"]
if keeper["command"] != ["/registry-keeper"]:
    sys.exit(f"::error::the keeper runs {keeper['command']}, not /registry-keeper")
log = config["log"].get("output", "")
if not log.startswith("/var/log/zot/") or f"--log={log}" not in keeper["args"]:
    sys.exit(f"::error::zot logs to {log!r}, which the keeper does not follow ({keeper['args']})")
(work / "config.json").write_text(json.dumps(config))
(work / "token.crt").write_text(secret["tokenCert"])
(work / "token.key").write_text(secret["tokenKey"])
security = pod["securityContext"]
(work / "env").write_text(
    "".join(
        "{}={}\n".format(name, shlex.quote(value))
        for name, value in (
            ("REGISTRY_IMAGE", registry["image"]),
            ("REGISTRY_PORT", str(config["http"]["port"])),
            ("REGISTRY_ARGS", " ".join(registry["args"])),
            ("REGISTRY_SERVICE", config["http"]["auth"]["bearer"]["service"]),
            ("KEEPER_ARGS", " ".join(keeper["args"])),
            ("POD_USER", f"{security['runAsUser']}:{security['runAsGroup']}"),
            ("POD_UID", str(security["runAsUser"])),
        )
    )
)
EXTRACT

# shellcheck source=/dev/null
. "${WORK}/env"
chmod 0755 "${WORK}"
chmod 0644 "${WORK}/config.json" "${WORK}/token.crt"

echo "building the registry keeper and the fill helper from this checkout"
(cd "${HERE}/.." && CGO_ENABLED=0 go build -o "${WORK}/registry-keeper" ./cmd/registrykeeper)
(cd "${HERE}/.." && CGO_ENABLED=0 go build -o "${WORK}/registry-fill-check" ./hack/registry-fill-check)

# The registry's volume — the 1Gi reserve, its 128Mi floor and 348Mi for
# images — owned by the pod's user as fsGroup makes a claim; and zot's log,
# which in the pod is an emptyDir.
docker volume create --driver local --opt type=tmpfs --opt device=tmpfs \
  --opt "o=size=1500m,uid=${POD_UID},gid=${POD_UID}" "${DATA}" >/dev/null
docker volume create --driver local --opt type=tmpfs --opt device=tmpfs \
  --opt "o=size=16m,uid=${POD_UID},gid=${POD_UID}" "${LOGS}" >/dev/null

echo "starting ${REGISTRY_IMAGE} on the chart's config, as ${POD_USER}"
# shellcheck disable=SC2086  # REGISTRY_ARGS is an argument list
docker run --detach --name "${ZOT}" --user "${POD_USER}" \
  --publish "127.0.0.1:0:${REGISTRY_PORT}" --publish 127.0.0.1:0:5001 \
  --volume "${WORK}/config.json:/etc/zot/config/config.json:ro" \
  --volume "${WORK}/token.crt:/etc/zot/token/token.crt:ro" \
  --volume "${DATA}:/var/lib/registry" \
  --volume "${LOGS}:/var/log/zot" \
  "${REGISTRY_IMAGE}" ${REGISTRY_ARGS} >/dev/null

echo "starting the keeper beside it with the chart's arguments"
# The same network namespace and volumes, as two containers of one pod.
# shellcheck disable=SC2086  # KEEPER_ARGS is an argument list
docker run --detach --name "${KEEPER}" --user "${POD_USER}" \
  --network "container:${ZOT}" \
  --volume "${DATA}:/var/lib/registry" \
  --volume "${LOGS}:/var/log/zot" \
  --volume "${WORK}/registry-keeper:/registry-keeper:ro" \
  --read-only \
  --entrypoint /registry-keeper \
  "${REGISTRY_IMAGE}" ${KEEPER_ARGS} >/dev/null

BASE="http://$(docker port "${ZOT}" "${REGISTRY_PORT}/tcp" | head -n1)"
STATUS="http://$(docker port "${ZOT}" 5001/tcp | head -n1)/status"

diagnose() {
  echo "--- the keeper's report"
  curl --silent "${STATUS}" || true
  echo
  echo "--- the keeper's output (zot's log, passed through)"
  docker logs "${KEEPER}" 2>&1 | grep -v '"message":"HTTP API"' | tail -n 60 || true
  echo "--- zot's own output"
  docker logs "${ZOT}" 2>&1 | tail -n 20 || true
}

# wait_for <seconds> <description> <python expression over `r`, the report>
wait_for() {
  local seconds="$1" what="$2" expression="$3"
  for _ in $(seq 1 "${seconds}"); do
    if curl --fail --silent "${STATUS}" 2>/dev/null |
      python3 -c "import json,sys; r=json.load(sys.stdin); sys.exit(0 if (${expression}) else 1)" 2>/dev/null; then
      echo "ok: ${what}"
      return 0
    fi
    sleep 1
  done
  echo "::error::timed out waiting until ${what}"
  diagnose
  exit 1
}

for _ in $(seq 1 60); do
  curl --fail --silent --output /dev/null "${BASE}/readyz" && break
  sleep 1
done

wait_for 60 "the keeper holds its reserve" \
  "r['reserve']['state'] == 'Held' and r['reserve']['size'] == 1 << 30 and r['reserve']['floor'] == 128 << 20 and r['gc']['enabled']"

fill() { "${WORK}/registry-fill-check" "$@" -registry "${BASE}" -service "${REGISTRY_SERVICE}" -key "${WORK}/token.key"; }

echo "pushing 8 images of 32 MiB, then removing their tags as the prune pass would"
fill push -repository fill/garbage -images 8 -layer $((32 << 20))
fill untag -repository fill/garbage

echo "pushing until the registry refuses, with the garbage still waiting for the collector"
fill push -repository fill/kept -images 100 -layer $((32 << 20)) -until-refused
# The last bytes, written as the pod's user from a container with the volume
# mounted, because that is who fills it.
docker run --rm --user "${POD_USER}" \
  --volume "${DATA}:/var/lib/registry" \
  --volume "${WORK}/registry-fill-check:/registry-fill-check:ro" \
  --entrypoint /registry-fill-check \
  "${REGISTRY_IMAGE}" pad -path /var/lib/registry/filler
FILLED="$(date -u +%Y-%m-%dT%H:%M:%S)"

# The keeper checks every 30 seconds; a check after the volume filled has to
# find it full and keep the reserve, which is what the floor used to give away.
wait_for 60 "the keeper sees the volume full and keeps its reserve for the collector" \
  "r['reserve'].get('checkedAt', '')[:19] > '${FILLED}' and r['reserve']['state'] == 'Held' and r['reserve']['freeBytes'] < 1 << 20 and not r['gc'].get('lastFailure')"

wait_for 240 "the collector fails for lack of space" \
  "r['gc'].get('lastFailure') and any(f.get('noSpace') for f in r['gc'].get('failing', []))"
wait_for 30 "the keeper releases the reserve because the collector failed" \
  "r['reserve']['state'] == 'Released' and 'garbage collector' in r['reserve'].get('reason', '')"
# A keeper restarted now — its container, not the pod — must still know it
# released the reserve, and for which failure: otherwise it reads as a
# volume that never had room, and the failure it answered as unanswered.
RELEASED_AT="$(curl --fail --silent "${STATUS}" | python3 -c "import json,sys; print(json.load(sys.stdin)['reserve']['releasedAt'])")"
docker restart "${KEEPER}" >/dev/null
wait_for 30 "a restarted keeper still reports the release, and the failure it was for" \
  "r['reserve']['state'] == 'Released' and r['reserve'].get('releasedAt') == '${RELEASED_AT}' and any(f.get('noSpace') and f['at'][:19] <= '${RELEASED_AT}'[:19] for f in r['gc'].get('failing', []))"

wait_for 300 "the collector's next run succeeds for every repository" \
  "r['gc'].get('lastSuccess', '')[:19] > r['gc'].get('lastFailure', '')[:19] and not r['gc'].get('failing')"
wait_for 120 "the untagged images are reclaimed and the reserve is back above the floor" \
  "r['reserve']['state'] == 'Held' and r['reserve']['freeBytes'] >= 128 << 20"

echo "pushing again"
fill push -repository fill/after -images 1 -layer $((1 << 20))
curl --silent "${STATUS}"
echo
echo "the registry recovered from a full volume by itself"
