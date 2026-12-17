#!/usr/bin/env bash
# The kalfda walking skeleton, end to end, as an executable demo.
#
# Creates a function (`kalf create`), pushes it to a provisioned repo,
# watches it build (tests + image), get seeded as a Function, wired to
# a real SQS queue via a Trigger + IRSA credential, scale to zero, and
# process a REAL s3 ObjectCreated event (S3 -> SQS -> function:
# 0 -> 1 -> ack -> 0). Then runs the failure-path
# assertions (what makes the demo a test).
#
# Usage:
#   ./run.sh [--controllers local|images] [--images build|prebuilt]
#            [--namespace kalfda-demo] [--function order-processor]
#            [--skip-failures] [--keep] [--with-parity]
#
#   --controllers local   run build-/serving-operator as local processes
#                         (the development loop; needs kubeconfig + go)
#   --controllers images  deploy both operators in-cluster from images
#                         pushed to the internal registry (the eventual
#                         steady state; build-/serving-operator images
#                         are built and pushed unless
#                         KALFDA_BUILD_OPERATOR_IMAGE /
#                         KALFDA_SERVING_OPERATOR_IMAGE are set)
#   --images build        build + push runtime/extension/adapter images
#                         into the demo namespace (runtimes/test-e2e.sh
#                         + push-images.sh + the sqs-adapter Containerfile)
#   --images prebuilt     use the images already in kalfda-build (the
#                         Runtime/Extension/InvocationMode CRs as they
#                         stand); grants the demo namespace pull access
#
# Prerequisites: oc (logged in, cluster-admin), podman, go, aws CLI
# with AWS_PROFILE (default maschmid-serverless-qe) pointing at the
# test project, the gitea plane (kalfda-git namespace), Tekton +
# KEDA operators installed, and the kalf catalog installed
# (../runtimes/install-catalog.sh).
#
# Cluster-affecting side effects (see aws-setup.sh): the cluster's
# serviceAccountIssuer is pointed at the S3 OIDC mirror (API servers
# roll once), and an SQS queue + IAM role are created in AWS.
set -euo pipefail
cd "$(dirname "$0")"

REPO_ROOT="$(cd ../.. && pwd)"
MVP="$REPO_ROOT/mvp"
KALF="$MVP/kalf-cli/kalf"
AWS_SETUP="$PWD/aws-setup.sh"

# the AWS profile for the demo's admin tooling (NOT inherited from the
# ambient environment - that is usually an unrelated work profile;
# override with KALFDA_AWS_PROFILE)
export AWS_PROFILE="${KALFDA_AWS_PROFILE:-maschmid-serverless-qe}"

CONTROLLERS=local
IMAGES=build
NS=kalfda-demo
FN=order-processor
SKIP_FAILURES=0
KEEP=0
WITH_PARITY=0
while [ $# -gt 0 ]; do
    case "$1" in
        --controllers) CONTROLLERS="$2"; shift 2 ;;
        --images)      IMAGES="$2"; shift 2 ;;
        --namespace)   NS="$2"; shift 2 ;;
        --function)    FN="$2"; shift 2 ;;
        --skip-failures) SKIP_FAILURES=1; shift ;;
        --keep)        KEEP=1; shift ;;
        --with-parity) WITH_PARITY=1; shift ;;
        *) echo "unknown option: $1" >&2; exit 1 ;;
    esac
done

# --- helpers -------------------------------------------------------------

C_G=$'\033[32m'; C_R=$'\033[31m'; C_B=$'\033[1m'; C_0=$'\033[0m'
step() { printf '\n%s=== %s%s\n' "$C_B" "$*" "$C_0"; }
pass() { printf '%sPASS%s %s\n' "$C_G" "$C_0" "$*"; }
fail() {
    KALFDA_DEMO_FAILED=1
    printf '%sFAIL%s %s\n' "$C_R" "$C_0" "$*" >&2
    exit 1
}

# wait_until <desc> <timeout-seconds> <cmd...>: poll until cmd succeeds
wait_until() {
    local desc="$1" timeout="$2"; shift 2
    local deadline=$(( $(date +%s) + timeout ))
    while [ "$(date +%s)" -lt "$deadline" ]; do
        if "$@" >/dev/null 2>&1; then pass "$desc"; return 0; fi
        sleep 5
    done
    fail "timeout (${timeout}s): $desc"
}
# assert <desc> <cmd...>: must succeed immediately
assert() {
    local desc="$1"; shift
    if "$@" >/dev/null 2>&1; then pass "$desc"; else fail "$desc"; fi
}

oc_get() { oc get -o jsonpath="$1" "${@:2}"; }

OP_PIDS=()
OP_LOGS=()
cleanup() {
    if [ "${#OP_PIDS[@]}" -gt 0 ]; then
        step "stopping local controllers"
        kill "${OP_PIDS[@]}" 2>/dev/null || true
    fi
    if [ "$KEEP" != 1 ] && [ "${DEMO_NS_CREATED:-0}" = 1 ] && [ "${KALFDA_DEMO_FAILED:-0}" != 1 ]; then
        step "cleanup: deleting namespace $NS"
        oc delete namespace "$NS" --wait=true 2>/dev/null || true
    elif [ "${KALFDA_DEMO_FAILED:-0}" = 1 ] && [ "${DEMO_NS_CREATED:-0}" = 1 ]; then
        echo "namespace $NS KEPT for debugging (delete manually when done)"
    fi
}
trap cleanup EXIT

# --- 0. preflight ---------------------------------------------------------

step "preflight"
oc whoami >/dev/null || fail "not logged in"
command -v podman >/dev/null || fail "podman not found"
command -v go    >/dev/null || fail "go not found"
command -v aws   >/dev/null || fail "aws not found"
[ -x "$KALF" ] || fail "kalf not found at $KALF"
[ -d "$HOME/.kalf/catalogs/go" ] || fail "kalf catalog missing (run ../runtimes/install-catalog.sh)"
oc get namespace kalfda-git >/dev/null || fail "git plane (kalfda-git) not installed"
oc get crd scaledobjects.keda.sh >/dev/null || fail "KEDA not installed"
oc get clustertasks.tekton.dev >/dev/null 2>&1 || oc get tasks.tekton.dev -n openshift-pipelines >/dev/null \
    || fail "Tekton tasks not found"
aws sts get-caller-identity >/dev/null || fail "aws credentials not working"
ACCOUNT=$(aws sts get-caller-identity --query Account --output text)
REGION=$(aws configure get region)
QUEUE_URL="https://sqs.$REGION.amazonaws.com/$ACCOUNT/kalfda-order-processor"
EVENTS_BUCKET="kalfda-events-$ACCOUNT"
REG="$(oc get route default-route -n openshift-image-registry -o jsonpath='{.spec.host}')"
pass "preflight (account $ACCOUNT, region $REGION, registry $REG)"

# --- 0.5 namespace ---------------------------------------------------------

step "namespace $NS"
# fresh-namespace semantics: if a previous run's namespace is (still)
# terminating, wait it out before recreating
if oc get namespace "$NS" >/dev/null 2>&1; then
    oc delete namespace "$NS" --wait=false >/dev/null 2>&1 || true
fi
wait_until "namespace $NS absent (previous run cleaned up)" 300 \
    bash -c "! oc get namespace $NS >/dev/null 2>&1"
oc create namespace "$NS" --dry-run=client -o yaml | oc apply -f - >/dev/null
DEMO_NS_CREATED=1
# the pipeline SA (created by the Tekton operator in some setups; make
# sure) + push rights for the image pushes below
oc get sa pipeline -n "$NS" >/dev/null 2>&1 || oc create sa pipeline -n "$NS" >/dev/null
oc policy add-role-to-user system:image-pusher -z pipeline -n "$NS" >/dev/null
pass "namespace ready"

# --- 1. images ------------------------------------------------------------

step "images (mode: $IMAGES)"
if [ "$IMAGES" = build ]; then
    # the runtime/extension images + the catalog facts they carry
    (cd "$MVP/runtimes" && ./test-e2e.sh) || fail "runtimes test-e2e failed"
    (cd "$MVP/runtimes" && ./push-images.sh "$NS") || fail "push-images failed"
    # the sqs adapter (the InvocationMode's image)
    (cd "$MVP/sqs-adapter" && CGO_ENABLED=0 go build -ldflags='-s -w' -o adapter .)
    podman build -q -t localhost/kalfda-sqs-adapter:1.0 "$MVP/sqs-adapter" >/dev/null
    podman tag localhost/kalfda-sqs-adapter:1.0 "$REG/$NS/sqs-adapter:1.0"
    podman push --tls-verify=false --authfile "$HOME/.docker/config.json" \
        "$REG/$NS/sqs-adapter:1.0" >/dev/null
    # the adapter is pulled by function pods: the IN-CLUSTER registry
    # host (SA-token auth, cluster CA) - the external default-route host
    # is for pushing from outside, never for kubelet pulls
    SVC_REG=image-registry.openshift-image-registry.svc:5000
    oc patch invocationmodes.kalfda.org sqs --type merge \
        -p "{\"spec\":{\"adapter\":\"$SVC_REG/$NS/sqs-adapter:1.0\"}}"
    pass "runtime/extension/adapter images pushed to $REG/$NS"
else
    # the CRs already point at kalfda-build images; the demo namespace's
    # pods and PipelineRuns need pull access to them
    oc policy add-role-to-user system:image-puller \
        "system:serviceaccounts:$NS" -n kalfda-build >/dev/null
    pass "using prebuilt images in kalfda-build (pull access granted to $NS)"
fi

# --- 2. controllers -------------------------------------------------------

step "controllers (mode: $CONTROLLERS)"
if [ "$CONTROLLERS" = local ]; then
    (cd "$MVP/build-operator" && go build -o /tmp/kalfda-build-operator ./cmd/main.go)
    (cd "$MVP/serving-operator" && go build -o /tmp/kalfda-serving-operator ./cmd/main.go)
    /tmp/kalfda-build-operator --metrics-bind-address=:18085 --health-probe-bind-address=:18086 \
        > /tmp/kalfda-build-operator.log 2>&1 &
    OP_PIDS+=($!)
    /tmp/kalfda-serving-operator --metrics-bind-address=:18083 --health-probe-bind-address=:18084 \
        > /tmp/kalfda-serving-operator.log 2>&1 &
    OP_PIDS+=($!)
    sleep 8
    kill -0 "${OP_PIDS[@]}" 2>/dev/null || {
        tail -5 /tmp/kalfda-build-operator.log /tmp/kalfda-serving-operator.log
        fail "a local controller died at startup"
    }
    pass "build- and serving-operator running locally (logs in /tmp/kalfda-*-operator.log)"
else
    # build + push the operator images (or use prebuilt refs), then
    # deploy via the demo overlays (kustomize)
    SVC_REG=image-registry.openshift-image-registry.svc:5000
    BUILD_OP_IMG="${KALFDA_BUILD_OPERATOR_IMAGE:-}"
    SERVE_OP_IMG="${KALFDA_SERVING_OPERATOR_IMAGE:-}"
    # the operator images are pushed to kalfda-build, but the
    # authfile written by push-images.sh carries a $NS-scoped pipeline
    # token - mint a kalfda-build one (its pipeline SA holds
    # system:image-pusher; make sure, like for $NS above)
    oc get sa pipeline -n kalfda-build >/dev/null 2>&1 \
        || oc create sa pipeline -n kalfda-build >/dev/null
    oc policy add-role-to-user system:image-pusher -z pipeline -n kalfda-build >/dev/null
    OP_TOKEN="$(oc create token pipeline -n kalfda-build --duration=8760h)"
    OP_AUTHFILE="$(mktemp)"
    chmod 600 "$OP_AUTHFILE"
    python3 - "$REG" "$OP_TOKEN" "$OP_AUTHFILE" <<'PYEOF'
import json, sys, base64
reg, token, path = sys.argv[1:]
auth = base64.b64encode(f'pipeline:{token}'.encode()).decode()
json.dump({'auths': {reg: {'auth': auth}}}, open(path, 'w'))
PYEOF
    if [ -z "$BUILD_OP_IMG" ]; then
        podman build -q -f "$MVP/build-operator/Dockerfile" \
            -t "$REG/kalfda-build/build-operator:demo" "$REPO_ROOT" >/dev/null
        podman push --tls-verify=false --authfile "$OP_AUTHFILE" \
            "$REG/kalfda-build/build-operator:demo" >/dev/null
        BUILD_OP_IMG="$SVC_REG/kalfda-build/build-operator:demo"
    fi
    if [ -z "$SERVE_OP_IMG" ]; then
        podman build -q -f "$MVP/serving-operator/Dockerfile" \
            -t "$REG/kalfda-build/serving-operator:demo" "$REPO_ROOT" >/dev/null
        podman push --tls-verify=false --authfile "$OP_AUTHFILE" \
            "$REG/kalfda-build/serving-operator:demo" >/dev/null
        SERVE_OP_IMG="$SVC_REG/kalfda-build/serving-operator:demo"
    fi
    rm -f "$OP_AUTHFILE"
    # the operator namespaces must be able to pull their own images
    for opns in build-operator-system serving-operator-system; do
        oc create namespace "$opns" --dry-run=client -o yaml | oc apply -f - >/dev/null
        # system:serviceaccounts:<ns> is a group, so the grant must go
        # to a group - add-role-to-user would bind a non-existent user
        # and the kubelet's pulls would get 401s (ImagePullBackOff)
        oc policy add-role-to-group system:image-puller \
            "system:serviceaccounts:$opns" -n kalfda-build >/dev/null
    done
    # the in-cluster build-operator's registry client: the local run
    # used ~/.docker/config.json; in-cluster it is this mounted secret
    # (go-containerregistry's DefaultKeychain only understands the
    # docker-config "auth" field - base64(user:password) - which is
    # why this is written by hand instead of username/password fields)
    TOKEN="$(oc create token pipeline -n kalfda-build --duration=8760h)"
    # the runtime/extension images it resolves digests for live in the
    # demo namespace - the kalfda-build pipeline SA (whose token the
    # operator uses) needs pull rights there
    oc policy add-role-to-user system:image-puller \
        system:serviceaccount:kalfda-build:pipeline -n "$NS" >/dev/null
    oc -n build-operator-system create secret generic kalfda-operator-registry-auth \
        --from-literal=config.json="$(python3 - "$REG" "$TOKEN" <<'PYEOF'
import json, sys, base64
reg, token = sys.argv[1:]
auth = base64.b64encode(f'pipeline:{token}'.encode()).decode()
print(json.dumps({'auths': {reg: {'auth': auth}}}))
PYEOF
)" \
        --dry-run=client -o yaml | oc apply -f - >/dev/null
    oc apply -k "$PWD/overlays/serving-operator" >/dev/null
    oc apply -k "$PWD/overlays/build-operator" >/dev/null
    wait_until "build-operator Deployment ready" 300 \
        oc wait deployment build-operator-controller-manager -n build-operator-system --for=condition=Available --timeout=5s
    wait_until "serving-operator Deployment ready" 300 \
        oc wait deployment serving-operator-controller-manager -n serving-operator-system --for=condition=Available --timeout=5s
fi

# --- 3. namespace, repository, function source ----------------------------

step "namespace + repository"
# the PipelineRuns reference namespaced Tekton Tasks (git-clone,
# buildah) with no namespace: every function namespace needs them.
# Copy them from openshift-pipelines (or kalfda-build) if absent.
if ! oc get tasks.tekton.dev git-clone -n "$NS" >/dev/null 2>&1; then
    for t in git-clone buildah; do
        oc get tasks.tekton.dev "$t" -n openshift-pipelines -o json | python3 -c '
import json,sys
d=json.load(sys.stdin); m=d["metadata"]
d["metadata"]={"name":m["name"],"labels":m.get("labels",{}),"annotations":m.get("annotations",{})}
d.pop("status",None); json.dump(d,sys.stdout)' | oc apply -n "$NS" -f - >/dev/null
    done
    pass "Tekton tasks (git-clone, buildah) installed in $NS"
fi

# the PipelineRun push secret (dockerconfigjson for the internal
# registry, pipeline-SA token) - created by admin tooling, consumed by
# every build
TOKEN="$(oc create token pipeline -n "$NS" --duration=8760h)"
oc -n "$NS" create secret generic kalfda-push \
    --from-literal=.dockerconfigjson="$(python3 - "$TOKEN" <<'PY'
import base64, sys
tok = sys.argv[1]
auth = base64.b64encode(f"pipeline:{tok}".encode()).decode()
print('{"auths":{"image-registry.openshift-image-registry.svc:5000"'
      ':{"username":"pipeline","password":"%s","auth":"%s"}}}' % (tok, auth))
PY
)" \
    --type=kubernetes.io/dockerconfigjson --dry-run=client -o yaml | oc apply -f - >/dev/null

cat <<EOF | oc apply -f - >/dev/null
apiVersion: git.kalfda.org/v1alpha1
kind: RepositoryClaim
metadata:
  name: $FN
  namespace: $NS
spec:
  credentialsSecret: $FN-creds
EOF
wait_until "RepositoryClaim Ready" 120 \
    bash -c "oc get repositoryclaim $FN -n $NS -o jsonpath='{.status.phase}' | grep -q Ready"
CLONE_URL=$(oc_get '{.status.cloneUrlHTTP}' repositoryclaim "$FN" -n "$NS")
# push credentials: the demo's stand-in for the developer's own git
# credentials (the operator-generated $FN-creds token is deliberately
# read-scoped - the build only clones; pushes are never the
# platform's job). Here the developer is the gitea admin account.
GIT_USER=$(oc_get '{.data.username}' secret gitea-admin -n kalfda-git | base64 -d)
GIT_PASS=$(oc_get '{.data.password}' secret gitea-admin -n kalfda-git | base64 -d)
pass "repository ready: $CLONE_URL"

step "kalf create + push"
WORKDIR=$(mktemp -d /tmp/kalfda-demo.XXXXXX)
( cd "$WORKDIR" && "$KALF" create --runtime go --extension aws \
    --eventtype com.amazonaws.s3.ObjectCreated "$FN" ) \
    || fail "kalf create failed"
[ -f "$WORKDIR/$FN/handler.go" ] || fail "kalf create produced no handler.go"
pass "function created: $WORKDIR/$FN"

( cd "$WORKDIR/$FN" \
    && git init -q -b main && git add -A \
    && git -c user.email=demo@kalfda.org -c user.name=kalfda-demo commit -qm "function: $FN" \
    && git pull -q --rebase "http://$GIT_USER:$GIT_PASS@${CLONE_URL#http://}" main \
    && git push -q "http://$GIT_USER:$GIT_PASS@${CLONE_URL#http://}" main ) \
    || fail "git push failed"
pass "source pushed"

if [ "$WITH_PARITY" = 1 ]; then
    step "local parity: kalf test on the same checkout"
    ( cd "$WORKDIR/$FN" && "$KALF" test ) || fail "kalf test failed"
    pass "local test target green (same Containerfile the cluster builds)"
fi

# --- 4. build -------------------------------------------------------------

step "BuildSource -> Build -> image"
cat <<EOF | oc apply -f - >/dev/null
apiVersion: build.kalfda.org/v1alpha1
kind: BuildSource
metadata:
  name: $FN
  namespace: $NS
spec:
  repository:
    repositoryClaimRef:
      name: $FN
EOF

KICK=0
kick() {  # nudge the BuildSource (push detection is restart/kick-driven)
    KICK=$((KICK + 1))
    oc annotate --overwrite buildsources.build.kalfda.org "$FN" -n "$NS" "kalfda.org/kick=$KICK" >/dev/null
}
kick

wait_new_build() {  # wait for a build newer than $1, echo its name
    local after="$1" name=""
    local deadline=$(( $(date +%s) + 180 ))
    while [ -z "$name" ] && [ "$(date +%s)" -lt "$deadline" ]; do
        name=$(oc get builds.build.kalfda.org -n "$NS" -o \
            jsonpath='{range .items[*]}{.metadata.name} {.metadata.creationTimestamp}{"\n"}{end}' 2>/dev/null \
            | grep "^$FN-" | sort -k2 | tail -1 | cut -d' ' -f1)
        [ -n "$name" ] && [ "$name" != "$after" ] || name=""
        [ -z "$name" ] && sleep 5
    done
    [ -n "$name" ] || fail "no new Build appeared"
    echo "$name"
}
wait_build_succeeded() {  # wait for build $1 to reach Succeeded
    local b="$1"
    wait_until "Build $b Succeeded (tests + build + push)" 900 \
        bash -c "oc get builds.build.kalfda.org $b -n $NS -o jsonpath='{.status.conditions[?(@.type==\"Succeeded\")].status}' | grep -q True"
}

BUILD1=$(wait_new_build "")
wait_build_succeeded "$BUILD1"
pass "image: $(oc_get '{.status.image}' builds.build.kalfda.org "$BUILD1" -n "$NS")"

# --- 5. seeded Function ---------------------------------------------------

step "seeded Function"
wait_until "Function $FN seeded from BuildSource" 120 \
    bash -c "oc get functions.kalfda.org $FN -n $NS -o jsonpath='{.status.build}' | grep -q ."
wait_until "Function deployment available" 300 \
    oc wait deployment "$FN" -n "$NS" --for=condition=Available --timeout=5s
assert "Function rolled to $BUILD1 (via buildSelector)" \
    bash -c "[ \"\$(oc get functions.kalfda.org $FN -n $NS -o jsonpath='{.status.build}')\" = $BUILD1 ]"

# --- 6. AWS setup + Credential + Trigger ----------------------------------

step "aws setup (queue, IRSA role, KEDA auth) + Trigger"
"$AWS_SETUP" "$NS" "$FN" || fail "aws-setup.sh failed"
ROLE_ARN="arn:aws:iam::$ACCOUNT:role/kalfda-$FN"

cat <<EOF | oc apply -f - >/dev/null
apiVersion: kalfda.org/v1alpha1
kind: Credential
metadata:
  name: sqs-$FN
  namespace: $NS
spec:
  kind: aws-irsa
  roleArn: $ROLE_ARN
  permittedSources:
    - $QUEUE_URL
---
apiVersion: kalfda.org/v1alpha1
kind: Trigger
metadata:
  name: $FN
  namespace: $NS
spec:
  functionRef: $FN
  invocationMode: sqs
  credentialRef:
    name: sqs-$FN
  source:
    ref: $QUEUE_URL
EOF
wait_until "Trigger Ready/Wired" 120 \
    bash -c "oc get triggers.kalfda.org $FN -n $NS -o jsonpath='{.status.conditions[?(@.type==\"Ready\")].reason}' | grep -q Wired"
# the Function's credential references are user-owned (the operator
# never writes them): wire the IRSA credential to the function
oc patch functions.kalfda.org "$FN" -n "$NS" --type merge \
    -p "{\"spec\":{\"credentials\":[{\"name\":\"aws\",\"credentialRef\":{\"name\":\"sqs-$FN\"}}]}}" >/dev/null
wait_until "ScaledObject Ready" 300 \
    oc wait scaledobject "$FN" -n "$NS" --for=condition=Ready --timeout=5s

step "scale to zero (empty queue)"
wait_until "replicas == 0" 600 \
    bash -c "[ \"\$(oc get deployment $FN -n $NS -o jsonpath='{.spec.replicas}' 2>/dev/null)\" = 0 ]"

# --- 7. the message: 0 -> 1 -> ack -> 0 -----------------------------------

step "upload to s3 (REAL ObjectCreated event: S3 -> SQS -> function)"
# S3 itself generates and delivers the event to the queue; what the
# function receives is exactly what S3 sent (no synthetic send-message)
KEY="demos/$(date +%Y%m%d%H%M%S)-hello.txt"
printf 'kalfda demo: hello from s3\n' > /tmp/kalfda-demo-hello.txt
aws s3 cp /tmp/kalfda-demo-hello.txt "s3://$EVENTS_BUCKET/$KEY" >/dev/null
pass "uploaded: s3://$EVENTS_BUCKET/$KEY"

wait_until "scaled up (0 -> 1)" 600 \
    bash -c "[ \"\$(oc get deployment $FN -n $NS -o jsonpath='{.spec.replicas}')\" = 1 ]"
# the typed handler logs every object it processes - greping for the
# unique key proves the real event traversed the whole chain and was
# decoded + dispatched as com.amazonaws.s3.ObjectCreated
wait_until "function processed s3://$EVENTS_BUCKET/$KEY" 300 \
    bash -c "oc logs -n $NS -l app=$FN -c function 2>/dev/null | grep -F '$KEY'"
# a poll, not an instant assert: the adapter's "delivered -> 200" log
# line precedes the delete, and SQS attribute propagation lags
wait_until "message gone from the queue (acked)" 120 \
    bash -c "aws sqs get-queue-attributes --queue-url $QUEUE_URL --attribute-names ApproximateNumberOfMessages ApproximateNumberOfMessagesNotVisible --output json | python3 -c 'import json,sys; a=json.load(sys.stdin)[\"Attributes\"]; exit(0 if a.get(\"ApproximateNumberOfMessages\",\"0\")==\"0\" and a.get(\"ApproximateNumberOfMessagesNotVisible\",\"0\")==\"0\" else 1)'"
wait_until "scaled back down (1 -> 0)" 900 \
    bash -c "[ \"\$(oc get deployment $FN -n $NS -o jsonpath='{.spec.replicas}')\" = 0 ]"
pass "walking skeleton green: 0 -> 1 -> processed -> acked -> 0"

# --- 8. failure paths -----------------------------------------------------

if [ "$SKIP_FAILURES" = 1 ]; then
    step "failure paths skipped (--skip-failures)"
else
    # (a) config.env change: pod roll, no rebuild
    step "failure path: config.env change -> pod roll, NO rebuild"
    IMAGE_BEFORE=$(oc_get '{.spec.template.spec.containers[0].image}' deployment "$FN" -n "$NS")
    REVISION_BEFORE=$(oc_get '{.metadata.annotations.deployment\.kubernetes\.io/revision}' deployment "$FN" -n "$NS")
    BUILDS_BEFORE=$(oc get builds.build.kalfda.org -n "$NS" --no-headers | wc -l)
    oc patch functions.kalfda.org "$FN" -n "$NS" --type merge \
        -p '{"spec":{"config":{"env":[{"name":"DEMO_FLAG","value":"1"}]}}}' >/dev/null
    wait_until "pod rolled (template hash changed)" 300 \
        bash -c "[ \"\$(oc get deployment $FN -n $NS -o jsonpath='{.metadata.annotations.deployment\\.kubernetes\\.io/revision}')\" != $REVISION_BEFORE ]"
    sleep 5
    assert "image unchanged (no rebuild)" \
        bash -c "[ \"\$(oc get deployment $FN -n $NS -o jsonpath='{.spec.template.spec.containers[0].image}')\" = $IMAGE_BEFORE ]"
    assert "no new Build" \
        bash -c "[ \"\$(oc get builds.build.kalfda.org -n $NS --no-headers | wc -l)\" = $BUILDS_BEFORE ]"
    assert "DEMO_FLAG env on the function container" \
        bash -c "oc get deployment $FN -n $NS -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name==\"DEMO_FLAG\")].value}' | grep -q 1"

    # (b) failing unit test: Build fails, Function never rolls
    step "failure path: failing test -> Build fails, Function untouched"
    FUNCTION_IMAGE=$(oc_get '{.spec.template.spec.containers[0].image}' deployment "$FN" -n "$NS")
    ( cd "$WORKDIR/$FN" \
        && cat >> handler_test.go <<'EOF'

func TestDemoFailure(t *testing.T) {
    t.Fatal("demo: intentional failure")
}
EOF
        git add -A \
        && git -c user.email=demo@kalfda.org -c user.name=kalfda-demo commit -qm "demo: break the test" \
        && git push -q "http://$GIT_USER:$GIT_PASS@${CLONE_URL#http://}" main ) \
        || fail "push of failing test failed"
    kick
    BUILD2=$(wait_new_build "$BUILD1")
    wait_until "Build $BUILD2 Failed (tests failed)" 900 \
        bash -c "oc get builds.build.kalfda.org $BUILD2 -n $NS -o jsonpath='{.status.conditions[?(@.type==\"Failed\")].status}' | grep -q True"
    wait_until "BuildSource BuildFailing" 300 \
        bash -c "oc get buildsources.build.kalfda.org $FN -n $NS -o jsonpath='{.status.conditions[?(@.type==\"BuildFailing\")].status}' | grep -q True"
    assert "Function image unchanged (failed build never rolls)" \
        bash -c "[ \"\$(oc get deployment $FN -n $NS -o jsonpath='{.spec.template.spec.containers[0].image}')\" = $FUNCTION_IMAGE ]"
    # revert: the fix builds and rolls
    ( cd "$WORKDIR/$FN" && git -c user.email=demo@kalfda.org -c user.name=kalfda-demo revert --no-edit HEAD >/dev/null \
        && git push -q "http://$GIT_USER:$GIT_PASS@${CLONE_URL#http://}" main ) \
        || fail "push of revert failed"
    kick
    BUILD3=$(wait_new_build "$BUILD2")
    wait_build_succeeded "$BUILD3"
    wait_until "Function rolled to $BUILD3" 300 \
        bash -c "[ \"\$(oc get functions.kalfda.org $FN -n $NS -o jsonpath='{.status.build}')\" = $BUILD3 ]"
    pass "recovered: failed build never rolled, fixed build did"

    # (c) Trigger with a non-permitted source: SourceUnauthorized
    step "failure path: non-permitted source -> SourceUnauthorized"
    BAD_QUEUE="https://sqs.$REGION.amazonaws.com/$ACCOUNT/kalfda-not-permitted"
    cat <<EOF | oc apply -f - >/dev/null
apiVersion: kalfda.org/v1alpha1
kind: Trigger
metadata:
  name: zz-unauthorized
  namespace: $NS
spec:
  functionRef: $FN
  invocationMode: sqs
  credentialRef:
    name: sqs-$FN
  source:
    ref: $BAD_QUEUE
EOF
    wait_until "SourceUnauthorized condition on zz-unauthorized" 120 \
        bash -c "oc get triggers.kalfda.org zz-unauthorized -n $NS -o jsonpath='{.status.conditions[?(@.type==\"SourceUnauthorized\")].status}' | grep -q True"
    assert "zz-unauthorized not Ready" \
        bash -c "oc get triggers.kalfda.org zz-unauthorized -n $NS -o jsonpath='{.status.conditions[?(@.type==\"Ready\")].status}' | grep -q False"
    assert "real wiring untouched (still on the permitted queue)" \
        bash -c "oc get deployment $FN -n $NS -o jsonpath='{.spec.template.spec.containers[?(@.name==\"adapter\")].env[?(@.name==\"QUEUE_URL\")].value}' | grep -q '$QUEUE_URL'"
    oc delete triggers.kalfda.org zz-unauthorized -n "$NS" >/dev/null

    # (d) extension image flip: dependents go BuildOutdated/BuildFailing,
    #     running Function untouched; flip back = zero rebuilds
    step "failure path: extension image flip -> BuildOutdated, Function untouched, zero rebuilds on flip-back"
    EXT_NAME=$(oc_get '{.status.kalf.extensions[0]}' buildsource "$FN" -n "$NS")
    EXT_CR=$(oc get extensions.build.kalfda.org --no-headers | awk -v e="$EXT_NAME" '$1 ~ ("^" e "-") {print $1; exit}')
    GOOD_IMAGE=$(oc_get '{.spec.image}' extension "$EXT_CR")
    FUNCTION_IMAGE=$(oc_get '{.spec.template.spec.containers[0].image}' deployment "$FN" -n "$NS")
    BROKEN_IMAGE=$(oc_get '{.spec.inputs[?(@.name=="toolkit")].ref}' runtime go-1-0)
    oc patch extensions.build.kalfda.org "$EXT_CR" --type merge \
        -p "{\"spec\":{\"image\":\"$BROKEN_IMAGE\"}}" >/dev/null
    BUILD4=$(wait_new_build "$BUILD3")
    wait_until "Build $BUILD4 Failed (broken input)" 900 \
        bash -c "oc get builds.build.kalfda.org $BUILD4 -n $NS -o jsonpath='{.status.conditions[?(@.type==\"Failed\")].status}' | grep -q True"
    wait_until "BuildSource BuildFailing (broken extension)" 300 \
        bash -c "oc get buildsources.build.kalfda.org $FN -n $NS -o jsonpath='{.status.conditions[?(@.type==\"BuildFailing\")].status}' | grep -q True"
    assert "running Function untouched" \
        bash -c "[ \"\$(oc get deployment $FN -n $NS -o jsonpath='{.spec.template.spec.containers[0].image}')\" = $FUNCTION_IMAGE ]"
    # flip back: the attempt set already has a success for (revision,
    # input-set) - no rebuild, conditions clear
    BUILDS_AT_FLIPBACK=$(oc get builds.build.kalfda.org -n "$NS" --no-headers | wc -l)
    oc patch extensions.build.kalfda.org "$EXT_CR" --type merge -p "{\"spec\":{\"image\":\"$GOOD_IMAGE\"}}" >/dev/null
    sleep 30
    assert "zero rebuilds after flip-back" \
        bash -c "[ \"\$(oc get builds.build.kalfda.org -n $NS --no-headers | wc -l)\" = $BUILDS_AT_FLIPBACK ]"
    wait_until "BuildOutdated cleared" 300 \
        bash -c "oc get buildsources.build.kalfda.org $FN -n $NS -o jsonpath='{.status.conditions[?(@.type==\"BuildOutdated\")].status}' | grep -q False"
fi

step "demo complete"
echo "function:   $NS/$FN"
echo "workdir:    $WORKDIR/$FN"
echo "builds:     $(oc get builds.build.kalfda.org -n "$NS" --no-headers | wc -l)"
[ "$KEEP" = 1 ] && echo "namespace kept (--keep)" || echo "namespace $NS will be deleted"
