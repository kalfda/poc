# build-operator — BuildSource/Build reconciliation, Tekton emission

The heart of the platform: turns (repo push | input change) into a
tested, digest-recorded function image.

## Scope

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
