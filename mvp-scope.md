# kalfda MVP Scope

Component identification for the first release, derived from
`kalfda-plan.md`. Two PoCs already de-risk the core mechanisms
(materialization-poc/, git-poc/); the MVP is the cluster-side thin
slice that makes them real.

## The walking skeleton

The demo this MVP must produce, end to end:

```
kalf create --runtime vendor-go --extension aws \
    --eventtype com.amazonaws.s3.ObjectCreated foo_processor
    -> push to provisioned repo
    -> BuildSource CR
    -> operator resolves inputs to digests, composes Containerfile,
       emits PipelineRun (test target first, then build+push)
    -> image lands in the internal registry, immutable tag
    -> seeded Function (buildRef semantics via degenerate selector)
    -> one sqs Trigger with the adapter
    -> message processed, deployment scales 0 -> 1 -> 0
```

Everything not on this path is cut or deferred (see "Deferred").

## Tier 1 — build plane (the core bet)

### Toolkits: `vendor-go` + `quarkus-maven` runtimes
Promote from materialization-poc/ and harden:

* `/bin/create` — user-owned files only, once-only semantics
* `/bin/materialize` — idempotent, manifest of runtime-owned paths,
  pruning of stale manifest entries, extension fragment merging
* `/bin/build` — materialized tree in, artifact out
* `/bin/test` — managed test runner, `test` Containerfile stage
* build Containerfiles, minimal final base images

One Go + one JVM runtime: proves the language-independence claim.
A single runtime collapses the "runtimes are a vendor-provided
concept" pitch.

### `kalf` CLI
All thin podman wrappers over the composed Containerfile (PoC'd shape):

* `create` — sandboxed `/bin/create` (scratch dir, no network,
  copy-out-validate-place; no-overwrite enforced by the CLI)
* `materialize` — `podman build --target src` + manifest-guarded
  export of `/src` over the checkout (refuse-to-clobber, snapshot
  before first write)
* `build` — full build, same ARG resolution
* `test` — `--target test`, layer-cached
* `run` — build + `podman run -p 8080:8080`; generates `.env`
  skeleton from the merged config contract
* `emit` — POST a CloudEvents envelope to :8080

### Runtime / Extension CRDs + label-import script

**The importer controller is cut from MVP.** CRs are created by a
script instead — and the script *authors CRs from the image labels*
(read manifest, emit YAML, `oc apply`), never hand-written CR YAML in
parallel. That keeps the label schema the single source of truth, so
the future importer is the same logic run by a controller instead of
a human, and label-format iteration stays cheap. At MVP scale (two
runtimes, two extensions, owned by the script's users) drift between
image and CR is a non-issue, and admin CR edits no longer fight an
importer.

* CRD schemas per the plan (one CR per stream, `kalfda.org/runtime-name`
  family label, admin-owned spec exceptions: `rebuildPolicy`, digest pins)
* Label-import *script* (CLI or `make` target), including stream-name
  mangling and `default: true` validation
* Digest resolver: tags -> `status.resolvedImages`, input history (last N),
  poll backstop (15 min default) — **kept**: it is load-bearing
  (rebuild rule, rollback, provenance) and independent of import
* **Still decide before CRD freeze**: the stream name mangling. The
  plan's `-{digit}` reserved-suffix rule is fragile (a family named
  `vendor-go-2` retroactively collides with `vendor-go:2.1`); the
  mangling is unchangeable after the first CRD ships.

### BuildSource / Build CRDs + build operator
The heart of the operator:

* kalf.yaml observation into BuildSource status (Flux-style), with
  `apiVersion` skew check
* Reconcile rule: rebuild iff no attempt exists for the exact pair
  *(source revision, resolved input digests)* — success and failure
  both count as attempts; failed attempts never retried while the
  desired pair is unchanged
* **Attempt-set index**: labels on Build CRs (source name + a hash of
  the resolved input digest set) — design with the CRD, not after;
  this is the operator's hot path
* Composed-Containerfile rendering (preamble + runtime Containerfile)
  at PipelineRun-creation time, digest-pinned ARGs
* PipelineRun emission/watching, results copied into Build status,
  Build completion Events
* Conditions: `BuildOutdated`, `BuildFailing`, `TestFailing`,
  `ConfigurationInvalid`

Tests-in-build is included in MVP (`test` target before push; Build
not `Succeeded` until green) — the fleet-protection property is cheap
to keep and expensive to retrofit.

### Function CRD + seeding
* Seeded explicit Function per BuildSource, day 1: degenerate
  gate-less `buildSelector`, `minScale: 0`, owner-referenced
* Server-side-apply field ownership from day 1: operator writes
  `sourceRef`/selector/ownerRef only; `config`, `credentials`,
  `minScale`, `buildRef` are user-owned
* Roll log (capped ring, `via: seed | buildRef`)
* `config`/`credentials`/`envFrom` support, required-config contract
  merge (kalf.yaml + runtime + extensions) with `ConfigurationInvalid`
  on missing keys

Not seeding an explicit Function now would create exactly the
implicit-to-explicit migration the plan forbids.

### Git plane
Promote git-poc/. MVP scope:

* RepositoryClaim -> Repository, default-branch observation
* BuildSource with either a claim or an existing URL + authSecretRef
* Webhook -> operator-served endpoint, hint-only (never trusted),
  authenticated to the git server
* **Add (currently unspecified in the plan)**: a polling backstop for
  git pushes, so a webhook-less deployment still reconciles eventually

Cuts: GPG-key preconfiguration flows, multiple backends.

*Timeline-pressure option*: defer RepositoryClaim entirely — the
BuildSource spec already supports external git URLs, and the git plane
is deliberately independent. `kalf create` + a user-supplied repo gets
the walking skeleton without the git operator.

## Tier 2 — serving (thin, adapter-first)

### Serving controller
* Deployment + core KEDA ScaledObject for queue modes, scale-to-zero,
  tuned `pollingInterval`
* OTel env-var contract set on pods (`OTEL_EXPORTER_OTLP_*`)

### SQS adapter + InvocationMode / Trigger CRDs
* One generic adapter image: poll source with function credentials,
  POST to :8080, ack on 2xx
* InvocationMode + Trigger CRDs per the plan (Trigger points at the
  Function; no eventtypes/interface on the Trigger)
* `Credential` CR, `aws-irsa` kind, `permittedSources` admission check,
  `SourceUnauthorized` condition
* Runtime CR `modes` field present but MVP never honors `native` —
  adapter is always deployed (the universal fallback *is* the MVP)

### http mode — phase 1.5 candidate
InterceptorRoute + CMA HTTP add-on wiring. The youngest dependency in
the stack; queue mode alone proves scale-to-zero. Include only if the
demo requires a URL endpoint; otherwise first item of the next phase.

## Deferred (cut lines, with rationale)

| Deferred item | Rationale |
|---|---|
| `buildSelector` gates, gate pipelines | `buildRef` + degenerate seed selector suffice; gates add RBAC/label-write-policy surface |
| FunctionRequest, console flow, `kalf create --remote` | Local flow only (`kalf create` + push + apply BuildSource) |
| Kafka mode, native modes, mode conformance suite | Adapters + http wrapper only; native modes are per-runtime optimization |
| Registry GC / Build finalization / retention | Most outage-prone component, benefits least from early small-fleet data; keep all Builds/images, add GC when retention matters |
| Mass-rebuild pacing/waves | Fan-out *rule* ships (it *is* the reconcile rule); wave pacing is fleet-scale |
| Multi-cluster, imported builds, cross-registry promotion | `buildRef` within a namespace covers promotion |
| Rollback tooling UX | `oc patch` digest-pinning is the MVP interface (as the plan's examples show) |
| Attestation / SBOMs | Digest equality is the MVP provenance story |
| Platform's own observability, DLQ conventions, collector topology, monorepo support, `kalf add-eventtype`, hot reload, emulated sources (`--emulate`) | All explicitly later in the plan |

## Riskiest MVP unknowns (prototype inside the MVP)

1. **CRD schemas + label-import script + resolver** (schema freeze is
   the long pole; the importer controller itself is post-MVP, so label
   format iteration is cheap)
2. **The attempt-set lookup.** "Rebuild iff no attempt for (SHA,
   digests)" needs a concrete, cheap index (Build labels). Wrong shape
   here = per-reconcile scans at fleet scale.
3. **Preamble rendering in Tekton buildah.** PoC'd with local podman;
   validate that digest-pinned ARGs + `COPY --from` extension stages
   render identically under the Tekton buildah task.

## Suggested build order

1. CRDs + label-import script + resolver (schema freeze is the long pole)
2. `kalf` CLI on the PoC runtimes (unblocks function authors
   immediately, no cluster needed)
3. BuildSource/Build operator + PipelineRun emission
4. Function seeding + roll log
5. Serving controller + SQS adapter + Trigger
6. Git plane (or the external-URL fallback if time-boxed)
7. http mode (phase 1.5)
