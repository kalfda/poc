#!/usr/bin/env bash
# End-to-end PoC demo:
#   1. starts Gitea (docker compose)
#   2. creates a kind cluster and installs the CRDs
#   3. runs the operator locally
#   4. creates a GitServer + RepositoryClaim and shows the provisioned
#      repository, including cloning it with the generated credentials
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
KIND_CLUSTER="${KIND_CLUSTER:-git-poc}"
GITEA_USER="${GITEA_USER:-gitops}"
GITEA_PASS="${GITEA_PASS:-gitops-pass}"
DEMO_NS=foobar
CLAIM=foo-processor

echo ">>> starting gitea"
docker rm -f git-poc-gitea 2>/dev/null || true
docker run -d --name git-poc-gitea \
  -p 3000:3000 -p 2222:22 \
  -e USER_UID=1000 -e USER_GID=1000 \
  -e GITEA__database__DB_TYPE=sqlite3 \
  -e GITEA__server__DOMAIN=localhost \
  -e GITEA__server__ROOT_URL=http://localhost:3000/ \
  -e GITEA__server__SSH_DOMAIN=localhost \
  -e GITEA__server__SSH_PORT=2222 \
  -e GITEA__security__INSTALL_LOCK=true \
  -e GITEA__service__DISABLE_REGISTRATION=true \
  docker.io/gitea/gitea:1.24
echo ">>> waiting for gitea"
until curl -sf http://localhost:3000/api/v1/version >/dev/null; do sleep 2; done

echo ">>> creating gitea admin user"
docker exec -u 1000:1000 git-poc-gitea gitea admin user create --admin \
  --username "$GITEA_USER" --password "$GITEA_PASS" \
  --email "$GITEA_USER@example.com" --must-change-password=false 2>/dev/null || \
  docker exec -u 1000:1000 git-poc-gitea gitea admin user change-password --username "$GITEA_USER" --password "$GITEA_PASS" --must-change-password=false || true

echo ">>> creating kind cluster"
if ! kind get clusters | grep -q "^$KIND_CLUSTER$"; then
  kind create cluster --name "$KIND_CLUSTER"
fi
kind export kubeconfig --name "$KIND_CLUSTER" --kubeconfig "$ROOT/deploy/kubeconfig" 2>/dev/null || true
export KUBECONFIG="$ROOT/deploy/kubeconfig"

echo ">>> installing CRDs"
kubectl apply -f "$ROOT/config/crd/bases"

echo ">>> building operator"
go build -o /tmp/git-poc-operator "$ROOT/cmd/main.go"

echo ">>> running operator locally"
OPERATOR_NAMESPACE=default POD_NAMESPACE=default \
  KUBECONFIG="$KUBECONFIG" /tmp/git-poc-operator --health-probe-bind-address=:8081 &
OPERATOR_PID=$!
trap 'kill $OPERATOR_PID 2>/dev/null' EXIT
sleep 3

echo ">>> configuring GitServer (admin secret + CR)"
kubectl apply -f - <<EOF
apiVersion: v1
kind: Secret
metadata:
  name: gitea-admin
  namespace: default
stringData:
  username: $GITEA_USER
  password: $GITEA_PASS
EOF
kubectl apply -f "$ROOT/config/samples/git_v1alpha1_gitserver.yaml"
kubectl wait --for=condition=Ready gitserver/gitea --timeout=60s

echo ">>> creating RepositoryClaim"
kubectl create namespace $DEMO_NS --dry-run=client -o yaml | kubectl apply -f -
kubectl apply -f "$ROOT/config/samples/git_v1alpha1_repositoryclaim.yaml"

echo ">>> waiting for claim to become ready"
kubectl wait -n $DEMO_NS --for=condition=Ready repositoryclaim/$CLAIM --timeout=120s
kubectl get -n $DEMO_NS repositoryclaim $CLAIM -o yaml

echo ">>> internal Repository (operator namespace)"
kubectl get repository -A

echo ">>> cloning the provisioned repository using the generated credentials"
USERNAME=$(kubectl get secret -n $DEMO_NS $CLAIM-git-credentials -o jsonpath='{.data.username}' | base64 -d)
PASSWORD=$(kubectl get secret -n $DEMO_NS $CLAIM-git-credentials -o jsonpath='{.data.password}' | base64 -d)
URL=$(kubectl get -n $DEMO_NS repositoryclaim $CLAIM -o jsonpath='{.status.cloneUrlHTTP}')
URL="${URL/localhost:3000/$USERNAME:$PASSWORD@localhost:3000}"
rm -rf /tmp/git-poc-clone && git clone "$URL" /tmp/git-poc-clone && ls -la /tmp/git-poc-clone

echo
echo ">>> done. cleanup:"
echo "    kill $OPERATOR_PID; kind delete cluster --name $KIND_CLUSTER; docker rm -f git-poc-gitea"
