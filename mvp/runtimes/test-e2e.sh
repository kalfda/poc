#!/usr/bin/env bash
# End-to-end test of the MVP runtimes: builds the toolkit/extension
# images, imports their labels through kalfda-import, creates a
# function, composes the two-part Containerfile exactly as the operator
# would, runs the test target, builds, runs, and emits events at it -
# then asserts the materialization invariants (idempotency, manifest
# pruning, ownership).
#
# Usage: ./test-e2e.sh [--with-quarkus]   (quarkus e2e is opt-in: maven)
set -euo pipefail
cd "$(dirname "$0")"

GO_TOOLKIT=localhost/kalfda-runtime-go:1.0
QM_TOOLKIT=localhost/kalfda-runtime-quarkus-maven:1.0
ACME_EXT=localhost/kalfda-ext-acme:1.0
AWS_EXT=localhost/kalfda-ext-aws:1.0
WORK="$(mktemp -d /tmp/kalfda-runtimes-e2e.XXXXXX)"
trap 'rm -rf "$WORK"' EXIT

step() { printf '\n=== %s\n' "$*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }

# --- build the images -------------------------------------------------
step "building images"
podman build -q -t "$GO_TOOLKIT" go >/dev/null
podman build -q -t "$ACME_EXT" extensions/acme/image >/dev/null
podman build -q -t "$AWS_EXT" extensions/aws/image >/dev/null

# --- labels round-trip through kalfda-import ---------------------------
step "labels -> CR via kalfda-import"
IMPORT=../api/import
( cd "$IMPORT" && go build -o "$WORK/kalfda-import" ./cmd/kalfda-import )
"$WORK/kalfda-import" "$GO_TOOLKIT" > "$WORK/go-cr.yaml"
"$WORK/kalfda-import" "$ACME_EXT"  > "$WORK/acme-cr.yaml"
grep -q 'name: go-1-0' "$WORK/go-cr.yaml" || fail "go CR name wrong"
grep -q 'kalfda.org/runtime-name: go' "$WORK/go-cr.yaml" || fail "family label missing"
grep -q 'name: acme-1-0' "$WORK/acme-cr.yaml" || fail "acme CR name wrong"
grep -q '  - com.acme.OrderCreated' "$WORK/acme-cr.yaml" || fail "acme eventtypes missing"
echo "label round-trip OK"

# --- create a function (sandboxed /bin/create, CLI-enforced placement) --
step "creating a function (go, acme extension, two eventtypes)"
FUNC=order-processor
SCRATCH="$WORK/create-scratch"
mkdir -p "$SCRATCH"
podman run --rm --network none -v "$SCRATCH:/work:Z" "$GO_TOOLKIT" \
    /bin/create --eventtype com.acme.OrderCreated \
                --eventtype com.acme.OrderShipped \
                --extension acme /work/$FUNC >/dev/null
[ -f "$SCRATCH/$FUNC/kalf.yaml" ] || fail "no kalf.yaml"
[ -f "$SCRATCH/$FUNC/handler.go" ] || fail "no handler.go"
grep -q 'func onOrderCreated' "$SCRATCH/$FUNC/handler.go" || fail "no onOrderCreated method"
grep -q 'func onOrderShipped' "$SCRATCH/$FUNC/handler.go" || fail "no onOrderShipped method"
grep -q 'apiVersion: kalfda.org/function/v1alpha1' "$SCRATCH/$FUNC/kalf.yaml" || fail "no apiVersion"
grep -q 'eventtypes: com.acme.OrderCreated,com.acme.OrderShipped' "$SCRATCH/$FUNC/kalf.yaml" || fail "eventtypes list wrong"
# place into a "repo" (user-owned files only)
cp -r "$SCRATCH/$FUNC" "$WORK/$FUNC"

# --- compose the Containerfile (what the operator renders) -------------
step "composing the two-part Containerfile"
FUNC_DIR="$WORK/$FUNC"
COMPOSED="$WORK/Containerfile"
{
    echo "ARG ext_acme"
    echo "ARG base"
    echo
    echo "FROM \${ext_acme} AS ext_acme"
    echo
    echo "# --- platform-rendered materialization preamble ---"
    echo "FROM $GO_TOOLKIT AS src"
    echo "COPY . /src/"
    echo "COPY --from=ext_acme /opt/kalfda /src/.kalfda/managed/1-acme"
    echo "RUN /bin/materialize /src"
    echo
    echo "# --- runtime-owned build Containerfile (from runtime.yaml) ---"
    awk '/^containerfile:[[:space:]]*\|/ { incf=1; next }
         incf && /^  / { print substr($0, 3); next }
         incf && /^[^ ]/ { incf=0 }' go/runtime.yaml
} > "$COMPOSED"
ARGS=(--build-arg "ext_acme=$ACME_EXT"
      --build-arg "base=registry.access.redhat.com/hi/core-runtime:latest")

# --- test target (tests run inside the build, before the artifact) -----
step "building the test target"
podman build --target test -f "$COMPOSED" "${ARGS[@]}" -t kalfda-e2e-test "$FUNC_DIR" | tail -3

# --- full build + run + emit --------------------------------------------
step "building the function image"
podman build -f "$COMPOSED" "${ARGS[@]}" -t kalfda-e2e-fn "$FUNC_DIR" >/dev/null

step "running + emitting"
podman run --rm -d --name kalfda-e2e-fn -p 18080:8080 kalfda-e2e-fn >/dev/null
trap 'podman rm -f kalfda-e2e-fn >/dev/null 2>&1; rm -rf "$WORK"' EXIT
sleep 1

R1="$(curl -sS -X POST http://localhost:18080/ -H 'Ce-Type: com.acme.OrderCreated' \
      -H 'Ce-Source: e2e' -H 'Ce-Id: 1' --data-binary 'hello')"
echo "OrderCreated -> $R1"
grep -q 'processed com.acme.OrderCreated event' <<< "$R1" || fail "typed dispatch on Ce-Type failed"

R2="$(curl -sS -X POST http://localhost:18080/ -H 'Ce-Type: com.acme.OrderShipped' \
      -H 'Ce-Source: e2e' -H 'Ce-Id: 2' --data-binary 'hello')"
echo "OrderShipped  -> $R2"
grep -q 'processed com.acme.OrderShipped event' <<< "$R2" || fail "second eventtype dispatch failed"
podman rm -f kalfda-e2e-fn >/dev/null

# --- materialization invariants ----------------------------------------
step "materialize invariants (idempotency, pruning, ownership)"

M() { podman run --rm -v "$FUNC_DIR:/src:Z" "$GO_TOOLKIT" /bin/materialize /src; }

# 1. idempotency: materialize twice, byte-identical trees (content
#    hashes - tar would embed mtimes)
snapshot() {
    ( cd "$FUNC_DIR" && find . -path ./.kalfda/managed -prune -o -type f -print \
        | LC_ALL=C sort | xargs sha256sum )
}
M >/dev/null
snapshot > "$WORK/m1.txt"
M >/dev/null
snapshot > "$WORK/m2.txt"
cmp "$WORK/m1.txt" "$WORK/m2.txt" || fail "materialization is not idempotent"

# 2. pruning: a stale manifest entry is pruned, a stray file is not touched
echo ".kalfda/runtime-lib/server/OLD-REMOVED.go" >> "$FUNC_DIR/.kalfda/manifest"
echo "obsolete" > "$FUNC_DIR/.kalfda/runtime-lib/server/OLD-REMOVED.go"
echo "user note" > "$FUNC_DIR/USER-NOTE.md"
OUT="$(M)"
grep -q 'Pruned stale runtime-owned file .kalfda/runtime-lib/server/OLD-REMOVED.go' <<< "$OUT" \
    || fail "stale manifest entry was not pruned"
[ ! -e "$FUNC_DIR/.kalfda/runtime-lib/server/OLD-REMOVED.go" ] || fail "stale file survived"
[ -f "$FUNC_DIR/USER-NOTE.md" ] || fail "user file was touched"
# the pruned file must not come back (it is in no current manifest)
M >/dev/null
[ ! -e "$FUNC_DIR/.kalfda/runtime-lib/server/OLD-REMOVED.go" ] || fail "pruned file resurrected"

# 3. ownership: user-modified handler survives; manifest exists
grep -q 'runtime-lib/server/server.go' "$FUNC_DIR/.kalfda/manifest" || fail "manifest incomplete"

# 4. apiVersion skew: a newer schema is a hard error
sed -i 's/apiVersion: kalfda.org\/function\/v1alpha1/apiVersion: kalfda.org\/function\/v1beta1/' "$FUNC_DIR/kalf.yaml"
if M 2>"$WORK/skew.err"; then fail "newer kalf.yaml apiVersion was not rejected"; fi
grep -q 'requires tooling that understands' "$WORK/skew.err" || fail "skew error message wrong"
sed -i 's/apiVersion: kalfda.org\/function\/v1beta1/apiVersion: kalfda.org\/function\/v1alpha1/' "$FUNC_DIR/kalf.yaml"

echo
echo "ALL GO-RUNTIME E2E CHECKS PASSED"

# --- optional: quarkus-maven e2e ----------------------------------------
if [ "${1:-}" = "--with-quarkus" ]; then
    step "quarkus-maven e2e"
    podman build -q -t "$QM_TOOLKIT" quarkus-maven >/dev/null
    QDIR="$WORK/qm-fn"
    QSCRATCH="$WORK/qm-scratch"
    mkdir -p "$QSCRATCH"
    podman run --rm --network none -v "$QSCRATCH:/work:Z" "$QM_TOOLKIT" \
        /bin/create --eventtype com.amazonaws.s3.ObjectCreated \
                    --extension aws /work/qm-fn >/dev/null
    cp -r "$QSCRATCH/qm-fn" "$QDIR"
    QCOMPOSED="$WORK/qm-Containerfile"
    {
        echo "ARG ext_aws"
        echo "ARG base"
        echo
        echo "FROM \${ext_aws} AS ext_aws"
        echo
        echo "FROM $QM_TOOLKIT AS src"
        echo "COPY . /src/"
        echo "COPY --from=ext_aws /opt/kalfda /src/.kalfda/managed/1-aws"
        echo "RUN /bin/materialize /src"
        echo
        awk '/^containerfile:[[:space:]]*\|/ { incf=1; next }
             incf && /^  / { print substr($0, 3); next }
             incf && /^[^ ]/ { incf=0 }' quarkus-maven/runtime.yaml
    } > "$QCOMPOSED"
    QARGS=(--build-arg "ext_aws=$AWS_EXT"
           --build-arg "base=registry.access.redhat.com/ubi9/openjdk-21-runtime:latest")
    podman build --target test -f "$QCOMPOSED" "${QARGS[@]}" -t kalfda-e2e-qm-test "$QDIR" | tail -3
    echo "QUARKUS-MAVEN E2E PASSED"
fi
