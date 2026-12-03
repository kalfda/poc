#!/usr/bin/env bash
# Install this component's catalog into ~/.kalf/catalogs - the default
# location the `kalf` CLI reads runtime/extension facts from (the
# offline cache). Copies only the catalog facts (the runtime.yaml /
# extension.yaml declarations); the images they reference are built
# separately (test-e2e.sh builds them into local podman).
#
# The catalog layout mirrors the on-cluster CRs one level down:
#   ~/.kalf/catalogs/<runtime>/runtime.yaml
#   ~/.kalf/catalogs/extensions/<name>/extension.yaml
#
# On the cluster, the same facts live in Runtime/Extension CRs and kalf
# would fetch them via the kubeconfig (TODO in kalf); this directory is
# the local stand-in.
set -euo pipefail
cd "$(dirname "$0")"

DEST="${1:-$HOME/.kalf/catalogs}"

for rt in */; do
    rt="${rt%/}"
    [ -f "$rt/runtime.yaml" ] || continue
    mkdir -p "$DEST/$rt"
    cp "$rt/runtime.yaml" "$DEST/$rt/runtime.yaml"
    echo "installed runtime: $rt"
done

if [ -d extensions ]; then
    for ext in extensions/*/; do
        ext="${ext%/}"
        [ -f "$ext/extension.yaml" ] || continue
        name="${ext#extensions/}"
        mkdir -p "$DEST/extensions/$name"
        cp "$ext/extension.yaml" "$DEST/extensions/$name/extension.yaml"
        echo "installed extension: $name"
    done
fi

echo
echo "Catalog installed to $DEST"
echo "Verify: KALF_CATALOG=$DEST kalf create --runtime go demo   # or just kalf, this is the default"
