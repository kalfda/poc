#!/usr/bin/env bash
# Convenience: trigger the demo's event flow without re-running run.sh.
#
# Puts a small random file into the demo's S3 events bucket, which
# makes S3 itself generate an ObjectCreated event -> SQS -> (KEDA
# scales up) -> the function logs and acks it. Handy for showing the
# walking skeleton live against a kept (--keep) deployment.
#
# Usage:
#   ./emit-s3-event.sh [--no-watch] [namespace] [function]
#
#   --no-watch   just upload + print the key, don't wait for the
#                function to process it
#
# Defaults: namespace kalfda-demo, function order-processor.
# Prerequisites: aws CLI with AWS_PROFILE (default
# maschmid-serverless-qe), oc logged in, and the bucket + notification
# from aws-setup.sh (run.sh does this on every run).
set -euo pipefail
cd "$(dirname "$0")"

export AWS_PROFILE="${KALFDA_AWS_PROFILE:-maschmid-serverless-qe}"

WATCH=1
[ "${1:-}" = "--no-watch" ] && { WATCH=0; shift; }
NS="${1:-kalfda-demo}"
FN="${2:-order-processor}"

ACCOUNT=$(aws sts get-caller-identity --query Account --output text)
BUCKET="kalfda-events-$ACCOUNT"

# a small random file with a unique, grep-friendly key
KEY="manual/$(date +%Y%m%d%H%M%S)-$RANDOM.txt"
CONTENT="kalfda manual event: $(head -c 8 /dev/urandom | od -An -tx1 | tr -d ' \n')
$(date -u +%FT%TZ)"
printf '%s\n' "$CONTENT" > /tmp/kalfda-emit.txt
aws s3 cp /tmp/kalfda-emit.txt "s3://$BUCKET/$KEY" >/dev/null
echo "uploaded: s3://$BUCKET/$KEY"
[ "$WATCH" = 0 ] && exit 0

echo "waiting for the function (this scales it up if it is at zero)..."
DEADLINE=$(( $(date +%s) + 300 ))
while [ "$(date +%s)" -lt "$DEADLINE" ]; do
    if oc logs -n "$NS" -l app="$FN" -c function 2>/dev/null | grep -F "$KEY"; then
        echo "processed (see the log line above)"
        exit 0
    fi
    sleep 5
done
echo "TIMEOUT (300s): the function did not log $KEY" >&2
echo "Check: oc get deployment $FN -n $NS   (is it scaled to zero / scaled up?)" >&2
echo "       oc logs    -n $NS -l app=$FN -c adapter   (delivery + acks)" >&2
exit 1
