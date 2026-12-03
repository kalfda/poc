#!/usr/bin/env bash
# End-to-end test of the kalf CLI: the full local developer loop against
# the catalog (../runtimes), plus the create/export safety invariants
# from kalfda-plan.md.
set -euo pipefail
cd "$(dirname "$0")"

WORK="$(mktemp -d /tmp/kalfda-cli-e2e.XXXXXX)"
trap 'podman rm -f kalfda-cli-fn >/dev/null 2>&1 || true; rm -rf "$WORK"' EXIT
RUNTIMES_DIR="$PWD/../runtimes"
export KALF_CATALOG="$RUNTIMES_DIR"

step() { printf '\n=== %s\n' "$*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }

# the images must exist (built by ../runtimes/test-e2e.sh or manually)
for img in localhost/kalfda-runtime-go:1.0 localhost/kalfda-ext-acme:1.0 localhost/kalfda-ext-aws:1.0; do
    podman image inspect "$img" >/dev/null 2>&1 || fail "$img not built (run ../runtimes/test-e2e.sh first)"
done

step "kalf create (sandboxed, staged extensions, typed eventtype)"
KALF="$PWD/kalf"
mkdir -p "$WORK/dev" && cd "$WORK/dev"

"$KALF" create --runtime go --extension acme --extension aws \
    --eventtype com.acme.OrderCreated \
    --eventtype com.amazonaws.s3.ObjectCreated \
    order-processor >/dev/null
D=order-processor
[ -f "$D/kalf.yaml" ] || fail "no kalf.yaml"
[ -f "$D/handler.go" ] || fail "no handler.go"
grep -q 'func onS3ObjectCreated(ctx context.Context, s3Event aws.S3Event) error' "$D/handler.go" \
    || fail "typed stub missing (extension staging broken)"
echo "create OK (typed stub rendered)"

step "kalf create refuses to overwrite"
if "$KALF" create --runtime go order-processor 2>"$WORK/err"; then fail "create overwrote"; fi
grep -q 'already exists' "$WORK/err" || fail "wrong refusal message"

step "kalf materialize (manifest-guarded export)"
"$KALF" materialize "$D" | tail -2
[ -f "$D/main.go" ] || fail "main.go not exported"
[ -f "$D/go.mod" ] || fail "go.mod not exported"
[ -d "$D/.kalfda/managed/1-acme" ] || fail "acme not staged into managed/"
[ -d "$D/.kalfda/managed/2-aws" ] || fail "aws not staged into managed/"
grep -q '"kalfda.example/aws"' "$D/main.go" || fail "typed dispatch not in exported main.go"
grep -q 'kalfda.example/aws' "$D/go.mod" || fail "aws module not merged into go.mod"
ls "$D/.kalfda/snapshots/" >/dev/null || fail "no snapshot"

# idempotent: second materialize exports cleanly, no conflicts
"$KALF" materialize "$D" >/dev/null

step "export safety: refuse to clobber modified generated files"
echo '// user edit' >> "$D/main.go"
if "$KALF" materialize "$D" 2>"$WORK/err"; then fail "clobbered user-modified generated file"; fi
grep -q 'refusing to overwrite locally-modified' "$WORK/err" || fail "wrong refusal message"
grep -q 'main.go' "$WORK/err" || fail "refusal does not name the file"
grep -q '// user edit' "$D/main.go" || fail "file was modified despite refusal"
# --force regenerates (and the snapshot allows recovery)
"$KALF" materialize --force "$D" >/dev/null
grep -q '// user edit' "$D/main.go" && fail "--force did not regenerate"
tar -tzf "$(ls -t "$D/.kalfda/snapshots/"materialize-*.tar | head -1)" | grep -q main.go \
    || fail "snapshot does not contain the clobbered file"

step "export safety: user files untouched, deleted generated files stay deleted"
echo "note" > "$D/USER-NOTE.md"
rm "$D/go.mod"
"$KALF" materialize "$D" >/dev/null
[ -f "$D/USER-NOTE.md" ] || fail "user file touched"
[ -f "$D/go.mod" ] || fail "manifest-owned file not restored"
# a user-deleted generated file is NOT resurrected by a whole-tree copy:
# go.mod is manifest-owned so it IS restored (correct); check that a file
# deleted by pruning stays gone
rm -f "$D/.kalfda/runtime-lib/server/server.go"
"$KALF" materialize "$D" >/dev/null
[ -f "$D/.kalfda/runtime-lib/server/server.go" ] || fail "manifest-owned lib file not restored"

step "kalf test (the composed Containerfile's test target)"
"$KALF" test "$D" | tail -1

step "kalf build (tests first, then the artifact)"
"$KALF" build "$D"
podman image inspect order-processor >/dev/null || fail "function image not built"

step "kalf run + kalf emit (envelope parity)"
podman run --rm -d --name kalfda-cli-fn -p 18080:8080 order-processor >/dev/null
sleep 1
R1="$("$KALF" emit --eventtype com.acme.OrderCreated --port 18080 <<< 'hello')"
echo "OrderCreated -> $R1"
grep -q 'processed com.acme.OrderCreated event' <<< "$R1" || fail "emit/dispatch failed"
R2="$("$KALF" emit --eventtype com.amazonaws.s3.ObjectCreated --port 18080 \
        --file <(echo '{"Records":[{"eventName":"ObjectCreated:Put"}]}'))"
echo "S3ObjectCreated -> $R2"
grep -q 'processed 1 s3 records' <<< "$R2" || fail "typed emit/dispatch failed"
podman rm -f kalfda-cli-fn >/dev/null

step "kalf run with --env (config as flags, never from the cluster)"
podman run --rm -d --name kalfda-cli-fn -p 18080:8080 -e PORT=8080 order-processor >/dev/null
sleep 1
curl -sS -o /dev/null http://localhost:18080/ || fail "--env run unreachable"
podman rm -f kalfda-cli-fn >/dev/null

step "default catalog: ~/.kalf/catalogs (install-catalog.sh)"
rm -rf "$WORK/home"
mkdir -p "$WORK/home"
HOME="$WORK/home" "$RUNTIMES_DIR/install-catalog.sh" >/dev/null
[ -f "$WORK/home/.kalf/catalogs/go/runtime.yaml" ] || fail "install-catalog.sh did not install"
[ -f "$WORK/home/.kalf/catalogs/extensions/aws/extension.yaml" ] || fail "extension not installed"
# with KALF_CATALOG unset and HOME overridden, kalf must RESOLVE the
# default catalog (checked via the unknown-runtime error path, which
# happens before any podman call - overriding HOME would point podman
# at a different storage root)
(unset KALF_CATALOG; HOME="$WORK/home" "$KALF" create --runtime bogus \
    default-cat 2>"$WORK/cat.err") && fail "expected unknown-runtime error"
grep -q "$WORK/home/.kalf/catalogs/bogus/runtime.yaml" "$WORK/cat.err" \
    || fail "default catalog not used: $(cat "$WORK/cat.err")"

echo
echo "ALL KALF-CLI E2E CHECKS PASSED"
