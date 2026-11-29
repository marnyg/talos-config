#!/usr/bin/env bash
# Build a nix2container image (x86_64-linux) and push it to ghcr.io,
# then print it by digest. Shared by the k8s/apps/*/build.sh drivers
# (gateway, sandbox, …; sap keeps its own copy for its images);
# fly/deploy.sh's shape: the build runs on a linux nix
# store over ssh from a laptop, the push where the closure is, with the
# registry token handed over stdin into a throwaway auth file.
#
#   scripts/ghcr-push.sh <flake attr> <ghcr repo>
#   scripts/ghcr-push.sh .#packages.x86_64-linux.agent-run-image marnyg/agent-run
#
#   HUB_BUILDER=mar@nixos   build + push on that box (else: this host)
#   GHCR_TOKEN / GHCR_USER  else the pair docker keeps for ghcr.io:
#                           its credsStore helper (osxkeychain on a
#                           mac), else the auths entry in
#                           ~/.docker/config.json (a linux box)
#
# Credentials are resolved BEFORE the build: a missing helper used to
# surface as exit 127 after the multi-minute static build (2026-10-03).
#
# Tag and push derivation come from ONE evaluation and the build is of
# that exact .drv: evaluated separately, an edit made in between named
# a -dirty tag the pushed image did not carry (2026-09-25). The digest
# is read from the registry with the push credentials — `docker
# manifest inspect` prints nothing for a private package.
set -euo pipefail
[ $# -eq 2 ] || { echo "usage: $0 <flake attr> <ghcr repo>" >&2; exit 2; }
attr=$1 repo=$2
cd "$(git rev-parse --show-toplevel)"

store=()
if [ -n "${HUB_BUILDER:-}" ]; then
    store=(--store "ssh-ng://$HUB_BUILDER" --eval-store auto)
fi

docker_cfg=${DOCKER_CONFIG:-$HOME/.docker}/config.json
if [ -n "${GHCR_TOKEN:-}" ]; then
    user=${GHCR_USER:-marnyg}
else
    helper=""
    [ -r "$docker_cfg" ] && helper=$(sed -n 's/.*"credsStore": *"\([^"]*\)".*/\1/p' "$docker_cfg" | head -1)
    if [ -n "$helper" ] && command -v "docker-credential-$helper" >/dev/null; then
        creds=$(printf 'https://ghcr.io' | "docker-credential-$helper" get)
        user=$(printf '%s' "$creds" | sed -n 's/.*"Username":"\([^"]*\)".*/\1/p')
        GHCR_TOKEN=$(printf '%s' "$creds" | sed -n 's/.*"Secret":"\([^"]*\)".*/\1/p')
    elif [ -r "$docker_cfg" ]; then
        # auths."ghcr.io".auth is base64(user:token), as `docker login` stores it without a helper
        pair=$(python3 -c 'import base64,json,sys;a=json.load(open(sys.argv[1])).get("auths",{}).get("ghcr.io",{}).get("auth","");print(base64.b64decode(a).decode() if a else "")' "$docker_cfg")
        user=${pair%%:*}
        GHCR_TOKEN=${pair#*:}
    fi
    if [ -z "${GHCR_TOKEN:-}" ] || [ -z "${user:-}" ]; then
        echo "no ghcr.io credentials: set GHCR_TOKEN (+GHCR_USER) or \`docker login ghcr.io\`" >&2
        exit 2
    fi
fi

# The tag is the flake's shortRev. nix has evaluated a stale HEAD right
# after a commit (2026-10-19, twice: rebuilt and re-pushed the previous
# tag, same digest); a pin taken from that line would have been a
# no-op. --refresh makes the git fetcher re-read the tree instead of
# trusting its cache, and HEAD is taken before the eval so a commit
# racing the eval is caught as well.
head=$(git rev-parse --short HEAD)
eval "$(nix eval --refresh --raw "$attr" --apply 'i: "tag=${i.imageTag}; drv=${i.copyToRegistry.drvPath}"')"
case "$tag" in
  "$head"|"$head"-dirty) ;;
  *) echo "nix evaluated $attr at $tag but HEAD is $head: stale flake eval, run again" >&2; exit 1 ;;
esac
if [ "$head" != "$(git rev-parse --short HEAD)" ]; then
  echo "HEAD moved during the eval ($head → $(git rev-parse --short HEAD)): run again" >&2; exit 1
fi
image="ghcr.io/$repo:$tag"
echo "building $image${HUB_BUILDER:+ on $HUB_BUILDER}"
push=$(nix build "${store[@]}" --no-link --print-out-paths "$drv^out")

auth=$(printf '{"auths":{"ghcr.io":{"auth":"%s"}}}' "$(printf '%s:%s' "$user" "$GHCR_TOKEN" | base64 | tr -d '\n')")
echo "pushing $image"
if [ -n "${HUB_BUILDER:-}" ]; then
    # shellcheck disable=SC2029
    printf '%s' "$auth" | ssh "$HUB_BUILDER" sh -c \
        "'f=\$(mktemp) && trap \"rm -f \$f\" EXIT && cat > \$f && REGISTRY_AUTH_FILE=\$f $push/bin/copy-to-registry'"
else
    f=$(mktemp)
    trap 'rm -f "$f"' EXIT
    printf '%s' "$auth" > "$f"
    REGISTRY_AUTH_FILE="$f" "$push/bin/copy-to-registry"
fi

bearer=$(curl -fsS -u "$user:$GHCR_TOKEN" "https://ghcr.io/token?scope=repository:$repo:pull" |
    sed -n 's/.*"token":"\([^"]*\)".*/\1/p')
digest=$(curl -fsSI -H "Authorization: Bearer $bearer" \
    -H "Accept: application/vnd.oci.image.manifest.v1+json,application/vnd.docker.distribution.manifest.v2+json" \
    "https://ghcr.io/v2/$repo/manifests/$tag" | tr -d '\r' | sed -n 's/^docker-content-digest: //Ip')
echo "pushed $image"
echo "image: ghcr.io/$repo@$digest"
