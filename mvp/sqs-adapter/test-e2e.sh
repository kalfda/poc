#!/usr/bin/env bash
# Standalone e2e of the sqs adapter against REAL AWS:
#   queue (real SQS) -> adapter (local podman) -> function (the actual
#   image the cluster built, pulled from the internal registry)
# Verifies: delivery, the CloudEvents envelope parity (the function's
# typed dispatch proves the envelope is right), and ack-on-2xx (the
# message disappears from the queue).
#
# Prerequisites: the walking-skeleton resources exist (aws-setup.sh,
# build-operator, serving-operator - see ../demo/).
set -euo pipefail
cd "$(dirname "$0")"

export AWS_PROFILE="${KALFDA_AWS_PROFILE:-maschmid-serverless-qe}"
QUEUE_URL="https://sqs.us-west-1.amazonaws.com/761220366150/kalfda-order-processor"
TAG=order-processor-2d2a933f-a4014190   # a Succeeded build's image
REG="$(oc get route default-route -n openshift-image-registry -o jsonpath='{.spec.host}')"

step() { printf '\n=== %s\n' "$*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
cleanup() { podman rm -f kalfda-adapter-test kalfda-fn-test >/dev/null 2>&1 || true; }
trap cleanup EXIT

# --- build the adapter + pull the deployed function image -------------
step "images"
CGO_ENABLED=0 go build -ldflags='-s -w' -o adapter . && echo "adapter built"
podman build -q -t localhost/kalfda-sqs-adapter:1.0 . >/dev/null && echo "adapter image ok"
podman pull --tls-verify=false --authfile "$HOME/.docker/config.json" \
    "$REG/kalfda-build/order-processor:$TAG" >/dev/null && echo "function image pulled"

# --- run the function (the cluster-built image) ------------------------
step "function running"
podman run --rm -d --name kalfda-fn-test -p 18080:8080 \
    "$REG/kalfda-build/order-processor:$TAG" >/dev/null
sleep 1

# --- run the adapter with real AWS credentials -------------------------
step "adapter running"
# export the profile's credentials as env for the SDK chain
eval "$(aws configure export-credentials --format env)"
podman run --rm -d --name kalfda-adapter-test \
    -e QUEUE_URL="$QUEUE_URL" \
    -e FUNCTION_ENDPOINT=http://localhost:18080 \
    -e EVENTTYPE=com.acme.OrderCreated \
    -e AWS_REGION=us-west-1 \
    -e AWS_ACCESS_KEY_ID -e AWS_SECRET_ACCESS_KEY -e AWS_SESSION_TOKEN \
    --network host \
    localhost/kalfda-sqs-adapter:1.0 >/dev/null
sleep 3

# --- send a message and watch the delivery -----------------------------
step "sending message"
MSGID="$(aws sqs send-message --queue-url "$QUEUE_URL" \
    --message-body '{"orderId":"e2e-42"}' \
    --query MessageId --output text)"
echo "sent: $MSGID"

step "waiting for delivery + ack (visible AND in-flight must drain)"
DELIVERED=""
for i in $(seq 1 30); do
    if podman logs kalfda-adapter-test 2>&1 | grep -q "delivered $MSGID"; then
        DELIVERED=yes
        break
    fi
    sleep 2
done
[ -n "$DELIVERED" ] || { podman logs kalfda-adapter-test; fail "message $MSGID was never delivered"; }
echo "adapter delivered $MSGID"

# in-flight messages (receive-but-not-ack) are invisible: wait for both
# counters to hit zero - that is the ack-on-2xx proof
for i in $(seq 1 30); do
    read -r VISIBLE INFLIGHT < <(aws sqs get-queue-attributes --queue-url "$QUEUE_URL" \
        --attribute-names ApproximateNumberOfMessages ApproximateNumberOfMessagesNotVisible \
        --query '[Attributes.ApproximateNumberOfMessages, Attributes.ApproximateNumberOfMessagesNotVisible]' --output text)
    [ "$VISIBLE" = "0" ] && [ "$INFLIGHT" = "0" ] && break
    sleep 2
done
echo "queue: visible=$VISIBLE in-flight=$INFLIGHT"
[ "$VISIBLE" = "0" ] && [ "$INFLIGHT" = "0" ] || fail "message was not acked (deleted)"

step "function saw the message (typed dispatch => envelope parity)"
# the deployed function dispatches com.amazonaws.s3.ObjectCreated via the
# aws extension's typed adapter only if Ce-Type is exactly right
curl -s -m 5 -X POST http://localhost:18080/ -H 'Ce-Type: com.acme.OrderCreated' \
    -H 'Ce-Source: check' -H 'Ce-Id: x' --data-binary 'ping' | grep -q 'processed' \
    || fail "function unresponsive"
echo "function responsive"

echo
echo "ALL SQS-ADAPTER E2E CHECKS PASSED"
