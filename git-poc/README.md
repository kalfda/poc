# git-poc: RepositoryClaim / Repository operator PoC

A proof of concept for the git provisioning part of the kalfda plan
(`RepositoryClaim` / `Repository` CRDs), using [Gitea](https://gitea.com)
(or [Forgejo](https://forgejo.org), which is API-compatible) as the backend
git server.

Deliberately **independent of the kalfda Function bits**: a future Function
operator would simply copy the `RepositoryClaim`'s status (clone URL +
credentials ref) into the Function's status.

## Design

Follows the PVC/PV pattern:

```
 user namespace                     operator namespace
┌──────────────────┐   creates     ┌───────────────────────┐    REST API    ┌───────┐
│ RepositoryClaim  │ ────────────▶ │ Repository            │ ─────────────▶ │ Gitea │
│ (foo-processor)  │ ◀──────────── │ (foobar-foo-processor)│ ◀───────────── │       │
└──────────────────┘  status/url   └───────────────────────┘   repo state   └───────┘
        ▲                  + copy of credentials secret
        │
  credentials Secret (username/password, in the user namespace)
```

- **`RepositoryClaim`** (namespaced, user-facing): the user's request. The
  operator reports `status.cloneUrlSSH`, `status.cloneUrlHTTP`,
  `status.repositoryRef` and — if `spec.credentialsSecret` was set —
  `status.credentialsSecretRef` pointing at a Secret in the user's namespace
  that can be used for HTTP(S) clones (username/password, where the password
  is a repository-scoped read-only token).
  Alternatively/additionally `spec.sshPublicKey` registers a read-only SSH
  deploy key on the repository (no credentials Secret needed).
- **`Repository`** (namespaced, operator-internal): one per claim, named
  `<claim-namespace>-<claim-name>`, living in the operator's namespace. It
  represents the actual repository on the git server and is never touched by
  end users. Since cross-namespace owner references are not allowed, the
  claim controller owns its lifecycle via a finalizer (deleting a claim
  deletes the repository on the git server).
- **`GitServer`** (cluster-scoped): describes a git server (API URL + admin
  credentials Secret ref). Multiple servers could coexist; claims select one
  via `spec.gitServerRef`, otherwise the single configured server is used.
  This is the extension point for future backends (GitLab, ...): only
  `internal/gitea` knows about the Gitea API.

The gitea access is implemented in a small hand-rolled REST client
(`internal/gitea`): create organization (per claim namespace, by default),
create repository, deploy keys, and repository-scoped access tokens.

## Running the demos

### kind (self-contained, everything on localhost)

```sh
./deploy/demo-kind.sh
```

starts Gitea via docker/podman (`deploy/gitea/compose.yaml` as an
alternative), creates a `kind` cluster, installs the CRDs, runs the operator
locally against namespace `default`, creates the `GitServer` CR + admin
secret and a `RepositoryClaim` in namespace `foobar`, and clones the
provisioned repository using the generated credentials.

Cleanup:

```sh
kind delete cluster --name git-poc
docker rm -f git-poc-gitea   # 'docker' may be a podman alias; use
                             # fully-qualified images (docker.io/gitea/gitea)
```

(An equivalent `deploy/gitea/compose.yaml` is included if you prefer docker
compose.)

### OpenShift (current `~/.kube/config` context)

```sh
./deploy/demo-openshift.sh
```

uses the current kube context to install the CRDs and then:

- deploys **Gitea in-cluster** (rootless image, sqlite on a PVC) into the
  operator namespace `kalfda-git`, exposing it via an **OpenShift Route**, so
  the repositories are reachable from outside the cluster
  (e.g. `http://gitea-kalfda-git.apps.<cluster-domain>/...`),
- runs the operator locally with `OPERATOR_NAMESPACE=kalfda-git`,
  (or, with `--in-cluster`, deploys it as a `kalfda-git-operator`
  Deployment from `quay.io/maschmid/kalfda-git:latest` — override with
  `OPERATOR_IMAGE=...`),
- creates a `RepositoryClaim` in `test-git` and clones the repository through
  the route.

OpenShift specifics handled by the script:

- the restricted SCCs run the container as a random UID; the rootless gitea
  image needs writable `/var/lib/gitea` (a PVC, chowned via an `fsGroup`
  taken from the namespace's `supplemental-groups` SCC annotation) and
  `/etc/gitea` (an emptyDir),
- the deployment uses strategy `Recreate` (sqlite on a RWO PVC must never
  be mounted by two pods at once), and exposes Gitea's SSH server
  (rootless image, port 2222) via a **NodePort service** (`30222` on the
  node's internal IP), so SSH clones with deploy keys work from outside
  the cluster too. The demo registers a throwaway ed25519 key as a
  read-only deploy key and clones over `ssh://git@<node-ip>:30222/...`.
- images must be fully qualified (`docker.io/gitea/gitea:1.24-rootless`).

Cleanup:

```sh
kubectl delete gitserver gitea
kubectl delete namespace kalfda-git test-git   # also removes PVC + route
kubectl delete clusterrole manager-role clusterrolebinding kalfda-git-operator  # --in-cluster only
```

The claim's `status.cloneUrlSSH` points at the NodePort
(`ssh://git@<node-ip>:30222/...`); to use it, register an SSH public key
via `spec.sshPublicKey` on the claim.

## Caveats

- On Gitea, the generated token falls back to a plain `read:repository`
  scope (read access to all repos visible to the admin user); Forgejo (and
  newer Gitea) support repository-scoped tokens (`read:repository#<id>`),
  which the client tries first.
- The operator runs locally in the demos (`OPERATOR_NAMESPACE` env /
  `--operator-namespace` flag): `default` for the kind demo, `kalfda-git`
  for the OpenShift demo; with `make deploy` it would be `git-poc-system`.

## Example claim

```yaml
apiVersion: git.kalfda.org/v1alpha1
kind: RepositoryClaim
metadata:
  name: foo-processor
  namespace: foobar
spec:
  credentialsSecret: foo-processor-git-credentials
  # sshPublicKey: |
  #   ssh-ed25519 AAAA... user@example
```

Resulting status (excerpt):

```yaml
status:
  phase: Ready
  repositoryRef:
    name: foobar-foo-processor
    namespace: git-poc-system
  cloneUrlHTTP: http://localhost:3000/foobar/foo-processor.git
  cloneUrlSSH: git@localhost:foobar/foo-processor.git
  credentialsSecretRef:
    name: foo-processor-git-credentials
```

## Layout

- `api/v1alpha1/` – CRD types (`GitServer`, `Repository`, `RepositoryClaim`)
- `internal/gitea/` – minimal Gitea/Forgejo REST client
- `internal/controller/` – the three reconcilers
- `deploy/` – demo script + Gitea compose file
- `config/samples/` – example CRs

Scaffolded with `operator-sdk` (kubebuilder layout): `make manifests`
regenerates CRDs/RBAC, `make docker-build` builds the operator image,
`make deploy` deploys it in-cluster.
