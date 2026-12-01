#!/usr/bin/env bash
# OpenShift PoC demo:
#   - uses the current kube context (~/.kube/config, i.e. an OpenShift
#     cluster) to install the CRDs
#   - deploys Gitea (rootless, sqlite, emptyDir) inside the cluster and
#     exposes it via an OpenShift Route, so the git repositories are
#     actually accessible from outside the cluster
#   - runs the operator locally, against the operator namespace
#     "kalfda-git"; the RepositoryClaim lives in "test-git"
#
# The operator itself could equally run in-cluster via `make deploy` (with
# OPERATOR_NAMESPACE=git-poc-system); for the PoC we run it locally for a
# fast dev loop.
# The operator can either run locally (default, fast dev loop) or be
# deployed in-cluster from a prebuilt image:
#   ./deploy/demo-openshift.sh              # operator runs locally
#   ./deploy/demo-openshift.sh --in-cluster # deploy quay.io/maschmid/kalfda-git
OPERATOR_IMAGE="${OPERATOR_IMAGE:-quay.io/maschmid/kalfda-git:latest}"
IN_CLUSTER=false
[ "${1:-}" = "--in-cluster" ] && IN_CLUSTER=true

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
export KUBECONFIG="${KUBECONFIG:-$HOME/.kube/config}"
GITEA_USER="${GITEA_USER:-gitops}"
GITEA_PASS="${GITEA_PASS:-gitops-pass}"
OPERATOR_NS=kalfda-git
DEMO_NS=test-git
CLAIM=foo-processor

echo ">>> using kube context: $(kubectl config current-context)"

echo ">>> installing CRDs"
kubectl apply -f "$ROOT/config/crd/bases"

echo ">>> deploying gitea into namespace $OPERATOR_NS (rootless, sqlite, PVC)"
# OpenShift's restricted SCC runs the container as a random UID; take an
# fsGroup from the namespace's allowed supplemental-group range so the
# kubelet chowns the PVC for us.
FS_GROUP=$(kubectl get ns $OPERATOR_NS -o jsonpath='{.metadata.annotations.openshift\.io/sa\.scc\.supplemental-groups}' | cut -d/ -f1)
echo "    using fsGroup $FS_GROUP"
# SSH access: the rootless gitea image runs its SSH server on 2222; expose
# it via a NodePort so it is reachable from outside the cluster.
NODE_IP=$(kubectl get nodes -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')
SSH_NODEPORT=30222
echo "    ssh via nodeport $NODE_IP:$SSH_NODEPORT"
kubectl apply -f - <<EOF
apiVersion: v1
kind: Namespace
metadata:
  name: $OPERATOR_NS
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: gitea-data
  namespace: $OPERATOR_NS
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests:
      storage: 1Gi
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: gitea
  namespace: $OPERATOR_NS
spec:
  replicas: 1
  # sqlite on a RWO PVC: only one pod may mount/use it at a time
  strategy:
    type: Recreate
  selector:
    matchLabels: {app: gitea}
  template:
    metadata:
      labels: {app: gitea}
    spec:
      containers:
      - name: gitea
        image: docker.io/gitea/gitea:1.24-rootless
        env:
        - name: GITEA__database__DB_TYPE
          value: sqlite3
        - name: GITEA__security__INSTALL_LOCK
          value: "true"
        - name: GITEA__service__DISABLE_REGISTRATION
          value: "true"
        # SSH server (reachable via the NodePort service below)
        - name: GITEA__server__START_SSH_SERVER
          value: "true"
        - name: GITEA__server__SSH_LISTEN_PORT
          value: "2222"
        - name: GITEA__server__SSH_DOMAIN
          value: "$NODE_IP"
        - name: GITEA__server__SSH_PORT
          value: "$SSH_NODEPORT"
        ports:
        - containerPort: 3000
        - containerPort: 2222
        volumeMounts:
        - name: data
          mountPath: /var/lib/gitea
        - name: etc
          mountPath: /etc/gitea
        securityContext:
          runAsNonRoot: true
          allowPrivilegeEscalation: false
          capabilities: {drop: ["ALL"]}
          seccompProfile: {type: RuntimeDefault}
        readinessProbe:
          httpGet: {path: /api/v1/version, port: 3000}
      volumes:
      - name: data
        persistentVolumeClaim:
          claimName: gitea-data
      - name: etc
        emptyDir: {}
      securityContext:
        fsGroup: $FS_GROUP
---
apiVersion: v1
kind: Service
metadata:
  name: gitea
  namespace: $OPERATOR_NS
spec:
  selector: {app: gitea}
  ports:
  - port: 3000
    targetPort: 3000
---
apiVersion: v1
kind: Service
metadata:
  name: gitea-ssh
  namespace: $OPERATOR_NS
spec:
  type: NodePort
  selector: {app: gitea}
  ports:
  - port: 2222
    targetPort: 2222
    nodePort: $SSH_NODEPORT
---
apiVersion: route.openshift.io/v1
kind: Route
metadata:
  name: gitea
  namespace: $OPERATOR_NS
spec:
  to:
    kind: Service
    name: gitea
  port:
    targetPort: 3000
EOF

echo ">>> waiting for gitea deployment"
kubectl -n "$OPERATOR_NS" rollout status deploy/gitea --timeout=300s

GITEA_HOST=$(kubectl -n "$OPERATOR_NS" get route gitea -o jsonpath='{.spec.host}')
GITEA_URL="http://$GITEA_HOST"
echo ">>> gitea route: $GITEA_URL"
echo ">>> waiting for gitea API"
until curl -sf "$GITEA_URL/api/v1/version" >/dev/null; do sleep 2; done

echo ">>> creating gitea admin user"
kubectl -n "$OPERATOR_NS" exec deploy/gitea -- gitea admin user create --admin \
  --username "$GITEA_USER" --password "$GITEA_PASS" \
  --email "$GITEA_USER@example.com" --must-change-password=false 2>/dev/null || \
  kubectl -n "$OPERATOR_NS" exec deploy/gitea -- gitea admin user change-password \
  --username "$GITEA_USER" --password "$GITEA_PASS" --must-change-password=false

echo ">>> configuring GitServer (admin secret + CR, pointing at the route)"
kubectl apply -f - <<EOF
apiVersion: v1
kind: Secret
metadata:
  name: gitea-admin
  namespace: $OPERATOR_NS
stringData:
  username: $GITEA_USER
  password: $GITEA_PASS
---
apiVersion: git.kalfda.org/v1alpha1
kind: GitServer
metadata:
  name: gitea
spec:
  url: $GITEA_URL
  adminSecretRef: gitea-admin
EOF

if $IN_CLUSTER; then
  echo ">>> deploying operator in-cluster (image: $OPERATOR_IMAGE)"
  kubectl apply -f "$ROOT/config/rbac/role.yaml"   # ClusterRole manager-role
  kubectl apply -f - <<EOF
apiVersion: v1
kind: ServiceAccount
metadata:
  name: kalfda-git-operator
  namespace: $OPERATOR_NS
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: kalfda-git-operator
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: manager-role
subjects:
- kind: ServiceAccount
  name: kalfda-git-operator
  namespace: $OPERATOR_NS
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: kalfda-git-operator
  namespace: $OPERATOR_NS
spec:
  replicas: 1
  selector:
    matchLabels: {app: kalfda-git-operator}
  template:
    metadata:
      labels: {app: kalfda-git-operator}
    spec:
      serviceAccountName: kalfda-git-operator
      containers:
      - name: manager
        image: $OPERATOR_IMAGE
        env:
        - name: POD_NAMESPACE
          valueFrom: {fieldRef: {fieldPath: metadata.namespace}}
        # the operator reads its namespace from POD_NAMESPACE above
        # (no --operator-namespace flag: the published image may predate it)
        securityContext:
          runAsNonRoot: true
          allowPrivilegeEscalation: false
          capabilities: {drop: ["ALL"]}
          seccompProfile: {type: RuntimeDefault}
EOF
  kubectl -n "$OPERATOR_NS" rollout status deploy/kalfda-git-operator --timeout=300s
else
  echo ">>> building + running operator locally (operator namespace: $OPERATOR_NS)"
  go build -o /tmp/git-poc-operator "$ROOT/cmd/main.go"
  OPERATOR_NAMESPACE=$OPERATOR_NS POD_NAMESPACE=$OPERATOR_NS \
    /tmp/git-poc-operator --health-probe-bind-address=:8081 &
  OPERATOR_PID=$!
  trap 'kill $OPERATOR_PID 2>/dev/null' EXIT
  sleep 3
fi
kubectl wait --for=condition=Ready gitserver/gitea --timeout=60s

echo ">>> creating RepositoryClaim in namespace $DEMO_NS"
kubectl create namespace $DEMO_NS --dry-run=client -o yaml | kubectl apply -f -
# Throwaway SSH keypair: the public key is registered as a read-only deploy
# key on the provisioned repository; the private key is used for the SSH
# clone test below.
rm -f /tmp/git-poc-sshkey /tmp/git-poc-sshkey.pub
ssh-keygen -q -t ed25519 -N "" -f /tmp/git-poc-sshkey
SSH_PUB=$(cat /tmp/git-poc-sshkey.pub)
kubectl apply -f - <<EOF
apiVersion: git.kalfda.org/v1alpha1
kind: RepositoryClaim
metadata:
  name: $CLAIM
  namespace: $DEMO_NS
spec:
  description: "kalfda function $CLAIM"
  credentialsSecret: $CLAIM-git-credentials
  sshPublicKey: "$SSH_PUB"
EOF

echo ">>> waiting for claim to become ready"
kubectl wait -n $DEMO_NS --for=condition=Ready repositoryclaim/$CLAIM --timeout=120s
kubectl get -n $DEMO_NS repositoryclaim $CLAIM

echo ">>> internal Repository (operator namespace $OPERATOR_NS)"
kubectl get -n $OPERATOR_NS repository

echo ">>> cloning the provisioned repository (through the OpenShift route)"
USERNAME=$(kubectl get secret -n $DEMO_NS $CLAIM-git-credentials -o jsonpath='{.data.username}' | base64 -d)
PASSWORD=$(kubectl get secret -n $DEMO_NS $CLAIM-git-credentials -o jsonpath='{.data.password}' | base64 -d)
URL=$(kubectl get -n $DEMO_NS repositoryclaim $CLAIM -o jsonpath='{.status.cloneUrlHTTP}')
echo "    $URL"
URL="${URL/localhost:3000/$USERNAME:$PASSWORD@localhost:3000}"
URL="${URL/$GITEA_HOST/$USERNAME:$PASSWORD@$GITEA_HOST}"
rm -rf /tmp/git-poc-clone && git clone "$URL" /tmp/git-poc-clone && ls -la /tmp/git-poc-clone

echo ">>> cloning the provisioned repository over SSH (via nodeport $NODE_IP:$SSH_NODEPORT)"
SSH_URL=$(kubectl get -n $DEMO_NS repositoryclaim $CLAIM -o jsonpath='{.status.cloneUrlSSH}')
echo "    $SSH_URL"
rm -rf /tmp/git-poc-clone-ssh
GIT_SSH_COMMAND="ssh -i /tmp/git-poc-sshkey -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null" \
  git clone "$SSH_URL" /tmp/git-poc-clone-ssh && ls /tmp/git-poc-clone-ssh

echo
if $IN_CLUSTER; then
  echo ">>> done. the operator is running in-cluster (deploy/kalfda-git-operator)"
else
  echo ">>> done. the operator was running locally and has been stopped"
fi
echo "    the repository is served at $GITEA_URL"
echo "    (web UI: $GITEA_URL/$DEMO_NS/$CLAIM)"
echo
echo ">>> cleanup:"
echo "    kubectl delete gitserver gitea"
echo "    kubectl delete namespace $OPERATOR_NS $DEMO_NS   # also removes PVC + route"
if $IN_CLUSTER; then
  echo "    kubectl delete clusterrole manager-role; kubectl delete clusterrolebinding kalfda-git-operator"
fi
