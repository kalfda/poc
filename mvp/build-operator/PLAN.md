# build-operator — BuildSource/Build reconciliation, Tekton emission

## Status: increment 1 implemented (reconcile rule, on-cluster verified)

operator-sdk/kubebuilder scaffold, module `github.com/kalfda/build-operator`
(with a local `replace` to `../../git-poc` for the RepositoryClaim types).

Implemented and verified on the SNO cluster (namespace `kalfda-build`,
git-poc's gitea, local execution against the kubeconfig):

* **CRDs generated from Go types** (Runtime, Extension, BuildSource,
  Build - replacing the hand-written mvp/api CRDs for these kinds;
  applied to the cluster via `oc apply -f config/crd/bases`)
* **BuildSource controller**: repository resolution via RepositoryClaim
  status (clone URL + repo-scoped credentials secret) or spec URL;
  identity branch (declared or observed gitea default); kalf.yaml
  fetched via the Gitea raw API and observed into status; the four
  conditions; runtime/extension resolution by family label +
  default stream; compatibility + kalf.yaml apiVersion skew validation
* **The reconcile rule** (`internal/decision`, pure + unit-tested,
  including the input flip-flop-is-free invariant): rebuild iff no
  attempt exists for (source revision, input-set hash); attempt-set
  lookup via Build labels (`build.kalfda.org/source|revision|input-set`)
* **Build creation with full provenance**: inputs (runtime named inputs
  + extension images), observed kalf.yaml, source revision, input-set
  hash (the status subresource drops status on Create - written after,
  with conflict/NotFound retry; the Build reconciler patches only its
  own fields to avoid clobbering)
* **Build reconciler**: stub - sets Pending state (PipelineRun emission
  is increment 2, see the TODO in build_controller.go)
* Verified live: push -> exactly one new Build per SHA, no duplicates
  on re-reconcile, BuildSource status tracks the identity branch

Known gaps / notes:

* Digest resolution is Build-controller-side (resolve at emission, not
  on the CR): Runtime/Extension `status.resolvedImages` are still unset
  - the resolver controller remains TODO, as does input history /
  rebuildPolicy / rollback tooling on the CRs
* Per-run PVCs (no shared dependency-cache workspaces yet); the test
  invocation re-runs the src stage (no layer cache sharing between the
  test and build pods)
* Push secret uses a 1-year pipeline-SA token (prototype; robot/builder
  account is the production shape); TLS verification disabled for the
  internal registry in buildah (cluster CA)
* Push detection currently happens on operator restart / Runtime or
  Extension changes - the periodic git poll backstop and the operator
  webhook endpoint are TODO (git-plane component)
* Watch fan-out on Runtime/Extension changes re-reconciles ALL
  BuildSources (prototype scale; wave pacing later)
* RBAC name collision hazard: kubebuilder's default `manager-role`
  clashed with git-poc's cluster role - this operator installs a
  renamed `kalfda-build-operator` role/binding; keep that name when
  deploying
* `oc get builds` resolves to OpenShift's build.build.openshift.io -
  use `oc get builds.build.kalfda.org`

## Scope (original plan)

1. **BuildSource controller**
   - Clone/read the identity branch (declared or observed default),
     parse kalf.yaml with `apiVersion` skew check, reflect into status
     (observed runtime/extensions/interface/eventtypes/config
     contract, `sourceRevision`)
   - Conditions: `BuildOutdated`, `BuildFailing`, `TestFailing`,
     `ConfigurationInvalid` (missing/incompatible runtime, extension,
     eventtype, interface, schema version — precise messages per plan)
   - Soft references: a missing runtime blocks builds, never running
     Functions; no finalizers anywhere
2. **Reconcile rule** — rebuild iff no attempt exists for the exact
   pair *(source revision, resolved input digests)*, checked against
   the attempt set via Build labels (see api/). Failed attempts never
   retried while the desired pair is unchanged. Manual escape hatch:
   `kalfda.org/rebuild=true` annotation.
3. **PipelineRun emission**
   - Cluster-installed Pipeline + Tasks (git-clone, buildah, push)
   - Compose the Containerfile at PipelineRun-creation time:
     platform preamble (extension stages + `src` stage) concatenated
     with the runtime's build Containerfile, written into the shared
     workspace as an explicit step
   - One `--build-arg` per named input, digest-pinned at creation
   - `test` target builds before the artifact target; Build not
     `Succeeded` until tests pass
   - Push with immutable tag; digest reported as Tekton result
   - Watch PipelineRun, copy results into Build status, emit
     BuildSucceeded/BuildFailed Events on the Build
4. **Mass-rebuild fan-out**: on input digest change, find stale
   BuildSources (input-set label lookup) and create Builds — no wave
   pacing in MVP (bounded by Tekton concurrency limits)
5. **Registry config**: internal OpenShift registry default, robot
   push account managed per function namespace; external-registry
   `Registry` CR shape sketched but only internal path implemented
6. **Dependency caches**: per-runtime PVC workspaces (the cache-isolation
   trust property is nearly free — keep it from day 1)

## Out of scope

Registry GC/Build finalization, wave pacing, monorepo path filtering,
webhook to Tekton (webhook is git-plane's; it only nudges this
controller's reconcile).

## Interfaces consumed / provided

- Consumes: api CRDs + clients, resolver status, Runtime CR's build
  Containerfile path (fetched from the toolkit image by digest)
- Provides: Build CRs with full provenance; the
  BuildSource -> PipelineRun seam later candidates (Shipwright) sit
  behind

## Done criteria

- Push to identity branch -> one PipelineRun -> Build `Succeeded` with
  provenance matching the PoC's output image
- Second push during in-flight build: old finishes, one new build of
  final SHA (no stampede)
- Flip an extension image tag: only dependent BuildSources go
  `BuildOutdated` and rebuild; flip back to a good digest with an
  existing success: zero rebuilds
- A function with a failing unit test: Build fails, `TestFailing`
  condition, no Function roll
- Non-identity branch push: no build

## Risks

- Preamble rendering under Tekton buildah (riskiest unknown #3):
  validate digest-pinned ARGs + `COPY --from` extension stages early,
  before building the rest of the controller around it
- kalf.yaml parse duplication (operator vs `/bin/materialize` vs CLI):
  keep the operator's parse minimal — observation + validation only,
  never interpretation
