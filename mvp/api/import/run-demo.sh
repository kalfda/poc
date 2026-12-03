# Demo: label-import end to end. Builds two small labeled images with
# podman (content irrelevant - only labels matter), runs kalfda-import
# against them, and shows the emitted Runtime / Extension CRs.
#
# Usage: ./run-demo.sh [--apply]

set -euo pipefail
cd "$(dirname "$0")"

go build -o bin/kalfda-import ./cmd/kalfda-import

# --- a runtime toolkit image (facts mirroring the PoC's go) ---
cat > /tmp/kalfda-demo-runtime.Containerfile <<'EOF'
FROM registry.access.redhat.com/ubi9/ubi-micro:latest
LABEL \
  app.kalfda.org/type="runtime" \
  app.kalfda.org/name="go" \
  app.kalfda.org/stream="2.1" \
  app.kalfda.org/default="true" \
  app.kalfda.org/language="go" \
  app.kalfda.org/inputs='{"toolkit":"localhost/kalfda-runtime-go:2.1","base":"registry.access.redhat.com/hi/core-runtime:latest"}' \
  app.kalfda.org/containerfile="/opt/kalfda/Containerfile" \
  app.kalfda.org/eventtypes="com.acme.OrderCreated,com.acme.OrderShipped" \
  app.kalfda.org/interfaces="typed,cloudevents,http" \
  app.kalfda.org/modes='[{"name":"http","native":"suite/v1.2"}]' \
  app.kalfda.org/kalf-yaml-schema-versions="kalfda.org/function/v1alpha1" \
  app.kalfda.org/fragment-schema-version="kalfda.org/dependencies/v1alpha1" \
  app.kalfda.org/required-config='[{"name":"KALFDA_LOG_LEVEL","description":"wrapper log level"}]'
EOF
podman build -q -t localhost/kalfda-runtime-go:2.1 -f /tmp/kalfda-demo-runtime.Containerfile >/dev/null

# --- an extension data image (facts mirroring the PoC's aws) ---
cat > /tmp/kalfda-demo-ext.Containerfile <<'EOF'
FROM registry.access.redhat.com/ubi9/ubi-micro:latest
LABEL \
  app.kalfda.org/type="extension" \
  app.kalfda.org/name="aws" \
  app.kalfda.org/stream="1.0" \
  app.kalfda.org/default="true" \
  app.kalfda.org/runtimes="quarkus-maven,go" \
  app.kalfda.org/eventtypes="com.amazonaws.s3.ObjectCreated,com.amazonaws.s3.ObjectDeleted" \
  app.kalfda.org/fragment-schema-version="kalfda.org/dependencies/v1alpha1" \
  app.kalfda.org/required-config='[{"name":"AWS_REGION","required":true,"description":"AWS region the SDK clients use"}]'
EOF
podman build -q -t localhost/kalfda-ext-aws:1.0 -f /tmp/kalfda-demo-ext.Containerfile >/dev/null

echo "=== kalfda-import localhost/kalfda-runtime-go:2.1"
./bin/kalfda-import localhost/kalfda-runtime-go:2.1
echo
echo "=== kalfda-import localhost/kalfda-ext-aws:1.0"
./bin/kalfda-import localhost/kalfda-ext-aws:1.0

if [ "${1:-}" = "--apply" ]; then
  echo
  echo "=== applying to cluster"
  ./bin/kalfda-import --apply localhost/kalfda-runtime-go:2.1
  ./bin/kalfda-import --apply localhost/kalfda-ext-aws:1.0
  oc get runtimes.build.kalfda.org,extensions.build.kalfda.org
fi
