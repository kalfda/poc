#!/usr/bin/env bash
# Push the MVP runtime/extension images into the cluster's internal
# registry (via its default route) and patch the Runtime/Extension CRs
# to the registry refs - the images must be pullable by PipelineRuns.
#
# Also writes a Docker-format ~/.docker/config.json for the registry,
# which the build-operator's registry client uses when run locally.
#
# Prerequisites:
#   * the registry default route is enabled:
#       oc patch configs.imageregistry.operator.openshift.io cluster \
#         --type merge -p '{"spec":{"defaultRoute":true}}'
#   * the pipeline SA can push (system:image-pusher) - see cluster-setup.sh
#   * the images exist locally (./test-e2e.sh builds them)
set -euo pipefail

NS="${1:-kalfda-build}"
cd "$(dirname "$0")"

REG="$(oc get route default-route -n openshift-image-registry -o jsonpath='{.spec.host}')"
TOKEN="$(oc create token pipeline -n "$NS" --duration=8760h)"

# docker-format auth for the local operator (go-containerregistry's
# default keychain); podman login writes its own format, so write this
# one by hand
python3 - "$REG" "$TOKEN" <<'EOF'
import json, sys, base64, os
reg, token = sys.argv[1], sys.argv[2]
cfg_path = os.path.expanduser('~/.docker/config.json')
try: cfg = json.load(open(cfg_path))
except Exception: cfg = {}
cfg.setdefault('auths', {})[reg] = {'auth': base64.b64encode(f'pipeline:{token}'.encode()).decode()}
json.dump(cfg, open(cfg_path, 'w'), indent=1)
print('docker config written for', reg)
EOF

push() { # <local-image> <registry-image>
    podman tag "$1" "$REG/$NS/$2"
    podman push --tls-verify=false --authfile "$HOME/.docker/config.json" \
        "$REG/$NS/$2" >/dev/null
    echo "pushed $REG/$NS/$2"
}

for img in localhost/kalfda-runtime-go:1.0 localhost/kalfda-ext-acme:1.0 localhost/kalfda-ext-aws:1.0; do
    podman image inspect "$img" >/dev/null 2>&1 \
        || { echo "ERROR: $img not built (run ./test-e2e.sh first)" >&2; exit 1; }
done

push localhost/kalfda-runtime-go:1.0 go-toolkit:1.0
push localhost/kalfda-ext-acme:1.0 ext-acme:1.0
push localhost/kalfda-ext-aws:1.0 ext-aws:1.0

# patch the CRs to the registry refs (prototype bridge: the images'
# labels still carry localhost refs; building the images directly
# against the registry is the clean path later)
oc patch runtime go-1-0 --type merge \
    -p "{\"spec\":{\"inputs\":[{\"name\":\"toolkit\",\"ref\":\"$REG/$NS/go-toolkit:1.0\"},{\"name\":\"base\",\"ref\":\"registry.access.redhat.com/hi/core-runtime:latest\"}]}}"
oc patch extension acme-1-0 --type merge -p "{\"spec\":{\"image\":\"$REG/$NS/ext-acme:1.0\"}}"
oc patch extension aws-1-0 --type merge -p "{\"spec\":{\"image\":\"$REG/$NS/ext-aws:1.0\"}}"

echo "CRs patched to registry refs (host: $REG)"
