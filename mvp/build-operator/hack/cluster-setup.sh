#!/usr/bin/env bash
# One-time (per namespace) cluster setup for the build-operator's
# PipelineRuns. Idempotent.
#
#   * copies the supported git-clone and buildah Tasks from the
#     openshift-pipelines namespace (Tasks are namespaced in Tekton v1;
#     our PipelineRuns reference them by name in the function namespace)
#   * creates the kalfda-push dockerconfig secret (push access to the
#     internal image registry, bound to the buildah task's dockerconfig
#     workspace; note: system:admin uses cert auth with no token, so
#     the push secret uses a pipeline-SA token)
#   * grants the pipeline SA push access + the privileged SCC (buildah)
set -euo pipefail

NS="${1:-kalfda-build}"
PIPELINES_NS="${PIPELINES_NS:-openshift-pipelines}"
REGISTRY=image-registry.openshift-image-registry.svc:5000

cd "$(dirname "$0")/.."

# 1. task copies
for task in git-clone buildah; do
    oc get task "$task" -n "$PIPELINES_NS" -o yaml \
        | yq 'del(.metadata.creationTimestamp, .metadata.resourceVersion, .metadata.uid, .metadata.managedFields, .metadata.namespace, .metadata.labels, .metadata.annotations)' \
        | oc apply -f - >/dev/null
    echo "installed task: $task"
done

# 2. push access + secret (pipeline SA token: long-lived enough for a
#    prototype; a proper robot/builder account is the production shape)
oc adm policy add-role-to-user system:image-pusher -z pipeline -n "$NS" >/dev/null
TOKEN="$(oc create token pipeline -n "$NS" --duration=8760h)"
if ! oc get secret kalfda-push -n "$NS" >/dev/null 2>&1; then
    oc -n "$NS" create secret docker-registry kalfda-push \
        --docker-server="$REGISTRY" \
        --docker-username=pipeline \
        --docker-password="$TOKEN"
    echo "created push secret: kalfda-push"
else
    echo "push secret exists: kalfda-push"
fi

# 3. buildah needs the privileged SCC
oc adm policy add-scc-to-user privileged -z pipeline -n "$NS" >/dev/null
echo "pipeline SA: image-pusher + privileged SCC"

echo "cluster setup done in $NS"
