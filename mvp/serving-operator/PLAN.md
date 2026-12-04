# serving-operator — Function rollouts, Trigger wiring, Credentials

## Status: increment 2 implemented (Trigger wiring, scale-to-zero verified on-cluster)

Increment 1 (Function + seeding, on-cluster verified) plus:

* **Trigger wiring is rendered by the Function controller**: the
  Trigger's mode resolves to an adapter sidecar (image from the
  InvocationMode CR, `QUEUE_URL`/`AWS_REGION`/default-eventtype env)
  and to a KEDA ScaledObject (aws-sqs-queue scaler, min from
  minScale, `kalfda-keda-aws` TriggerAuthentication, applied via the
  dynamic client with SSA). Any pod-template change rolls via the
  template hash (new image, config, added adapter, credentials).
* **aws-irsa credentials**: dedicated per-function ServiceAccount +
  projected web-identity token (`sts.amazonaws.com` audience),
  `AWS_ROLE_ARN`/`AWS_WEB_IDENTITY_TOKEN_FILE` on every container
  in the pod (function and adapter share the identity). No EKS
  webhook dependency - the SDK exchanges the token natively.
* **Trigger controller**: validation + conditions only (the wiring
  itself is the Function's): `FunctionNotFound`, `ModeNotFound`,
  `CredentialNotFound`, and the `permittedSources` admission check
  -> `SourceUnauthorized`.
* **Verified live, the full skeleton loop**: Trigger + Credential
  applied -> pod rolled with adapter sidecar -> ScaledObject Ready ->
  replicas 0 (empty queue) -> real SQS message sent -> KEDA scales
  0 -> 1 (~90s, KEDA-poll dominated) -> adapter IRSA-assumes the
  role, delivers the CloudEvents envelope, handler 200, message
  deleted -> scale back to 0 (~5.5 min: 30s stabilization window +
  scaler polling).

Notes / gotchas (increment 2):

* `unstructured.SetNestedMap` deep-copies values: plain Go `int`/
  `int32` panic ("cannot deep copy int") - every numeric field in the
  ScaledObject manifest must be `int64`
* the IRSA env/volume-mount injection must run AFTER the adapter
  container is appended, or the sidecar falls back to EC2 IMDS and
  can't reach SQS
* RBAC gap: `config/rbac/` has no `keda.sh/scaledobjects` rule yet
  - required before any in-cluster operator Deployment (local
  `make run` with admin creds works as-is)
* scaffold `test/e2e` fails at its image-build BeforeSuite (Dockerfile
  pins golang:1.24, go.mod requires >= 1.25)

operator-sdk/kubebuilder scaffold, module `github.com/kalfda/serving-operator`
(local `replace` to `../build-operator` for the Build/BuildSource types).
**KEDA/CMA 2.20 is installed on the cluster** (openshift-keda, including the
HTTP add-on), so ScaledObject emission is unblocked.

Implemented and verified on the SNO cluster (namespace kalfda-build):

* **CRDs generated from Go types** (Function, Trigger, InvocationMode,
  Credential - group `kalfda.org`; note the scaffold's default group
  came out as `kalfda.kalfda.org` and both the groupName marker AND
  the scheme's GroupVersion had to be fixed). Applied to the cluster;
  the hand-written mvp/api/crds copies are superseded.
* **Function controller**: resolves the Function's Build (buildRef
  pin or the gated selector's newest Succeeded build of the source's
  identity branch - failed/in-progress builds never roll), renders the
  Deployment (build's image, config env/envFrom, OTel env-var contract,
  deterministic tie-break on the selector), appends the capped roll log
  (`via: seed | buildRef | buildSelector`), Ready condition.
* **Seeding** (`buildsource_seed_controller.go`): one explicit,
  user-patchable Function per BuildSource - SSA with field manager
  `kalfda/serving-operator/seed` owning only sourceRef/selector/
  ownerRef; config, credentials, minScale, buildRef are user-owned
  fields the operator never writes. Deleting the BuildSource cascades.
* **Verified live, the full loop**: push -> new Build -> PipelineRun
  (tests + build + push) -> Build Succeeded -> Function auto-rolled ->
  new pod serving the changed handler's response. The seeded
  Function's roll log shows both rolls.

Notes / gotchas:

* `oc get functions` resolves to `functions.functions.dev` - use
  `oc get functions.kalfda.org` (same class of collision as builds)
* SSA on typed objects requires TypeMeta populated (APIVersion+Kind),
  else "invalid object type: /, Kind="
* RBAC installs as `kalfda-serving-operator` role/binding (the
  manager-role name collision with git-poc/build-operator)
* Deployments run 1 replica by default until the Trigger controller
  emits the mode's ScaledObject (scale-to-zero is wired through the
  mode's scaler, not the Function); the http add-on's machinery is
  present for that increment

## Scope (original plan)

1. **Function controller**
   - Reconcile a Function to a Deployment + KEDA ScaledObject
     (queue modes: core scalers, `minScale` respected, tuned
     `pollingInterval`)
   - `buildRef` resolution to an image digest; degenerate seeded
     selector = latest successful build of the source's identity
     branch (deterministic tie-break, `Succeeded` only, never rolls
     backward)
   - Roll log ring in status (`via: seed | buildRef`, capped ~20)
   - SSA field ownership from day 1: operator writes
     sourceRef/selector/ownerRef only; `config`, `credentials`,
     `minScale`, `buildRef` strictly user-owned
   - Failed builds never roll anything; Function stays on last
     successful build
2. **Seeding**: on BuildSource creation, seed one explicit,
   user-patchable Function (owner-referenced, `minScale: 0`,
   degenerate selector); deleting the BuildSource cascades to it
3. **Config contract enforcement**: merge kalf.yaml + runtime +
     extensions required-config declarations (union/dedup, no
     conflicts possible by schema); missing key on a Function ->
     `ConfigurationInvalid`, blocks the roll, never the workload
4. **Trigger controller**
   - Trigger -> adapter Deployment patch / wiring (functionRef points
     at the Function; missing Function is a condition, not a guess)
   - `credentialRef` admission: `permittedSources` coverage check ->
     `SourceUnauthorized` condition
5. **Credential kinds**: `aws-irsa` only in MVP (copy role-ARN
   annotation to the function serviceaccount; nothing stored).
   Secret-mounting kinds (`sasl-plain`, `mtls`) are schema-only.
6. **OTel env contract**: set `OTEL_EXPORTER_OTLP_ENDPOINT` etc. on
   function pods; wrappers own instrumentation (no
   auto-injection — the plan is explicit)
7. **http mode**: phase 1.5 — InterceptorRoute + CMA HTTP add-on
   wiring behind the Trigger->workload seam; include only if the demo
   needs a URL endpoint

## Out of scope

Gate labels/`buildSelector` semantics beyond the degenerate seed,
canary/traffic splits, many-Triggers-per-function, DLQ conventions
and provisioning, FunctionRequest/console flow, `Instrumentation` CR
extras, native modes.

## Interfaces consumed / provided

- Consumes: api CRDs, Build provenance (image digests), adapter image
  ref from the InvocationMode CR
- Provides: Deployments/ScaledObjects/serviceaccounts; Trigger.status
  resolved serving state; the seam adapters and (later) alternate
  serving substrates plug into

## Done criteria

- Seeded Function rolls to a new image only on Build success
- `config.env` change: pod roll, no rebuild, no Build
- Trigger with a Credential whose `permittedSources` excludes the
  source: `SourceUnauthorized`, nothing deployed
- Scaled-to-zero function with a queued SQS message: scales up,
  processes, scales back down
- `minScale: 1` honored
- Deleting the Function: serving stops, Builds/history remain

## Risks

- KEDA + CMA operator version pinning on OpenShift (HTTP add-on API
  churn — keep http mode optional for exactly this reason)
- Roll-log/status write amplification is a non-issue at MVP fleet
  size; don't engineer for it yet
