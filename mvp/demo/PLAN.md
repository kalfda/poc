# demo — the walking skeleton, end to end

## Status: run.sh green end to end (happy path + all failure paths)

`run.sh` executes the full skeleton on a fresh namespace against real
AWS (SQS + IRSA), with two controller modes (`--controllers local` —
processes via kubeconfig, the development loop — and `--controllers
images` — both operators deployed in-cluster from registry images via
`overlays/`) and two image modes (`--images build` — runtime/
extension/adapter images built and pushed into the demo namespace —
and `--images prebuilt` — the kalfda-build images as they stand, with
pull access granted).

Verified green (local + build mode, fresh namespace kalfda-demo):
the happy path (kalf create with the aws-typed S3 eventtype -> push
-> Build tests+image -> seeded Function -> Trigger/Credential/IRSA
-> scale to zero -> real message -> 0->1 -> typed delivery -> ack
-> 1->0) and all four failure paths: config.env change (pod roll, no
rebuild), failing unit test (Build fails, Function never rolls,
recovery), non-permitted source (SourceUnauthorized, wiring
untouched — this run caught and fixed a real operator bug), and the
extension flip (BuildOutdated/BuildFailing, running Function
untouched, zero rebuilds on flip-back).

Known gaps:

* `--controllers images` is implemented (overlays, renamed
  ClusterRoles, keda RBAC, golang-1.25 Dockerfiles, a mounted
  dockerconfigjson for the build-operator's registry client) but not
  yet exercised end to end — the eventual fix for the client auth is
  a kubeconfig-based keychain (k8schain), not the mounted secret
* materialization parity (`--with-parity`) only runs the local test
  target; the full byte-parity assertion against the cluster build
  is TODO
* aws-setup.sh's KEDA scaler credentials must be LONG-LIVED AWS keys
  (the aws-sqs-queue scaler has no session-token parameter): provided
  via KALFDA_KEDA_AWS_ACCESS_KEY_ID/SECRET or copied from
  kalfda-build/kalfda-keda-aws
* the KEDA TriggerAuthentication, Tekton tasks, push secret and
  pipeline SA are namespaced admin setup the script does as the
  stand-in for enterprise admin tooling
The MVP's definition of done, as an executable, repeatable demo
(scripted, not a slide deck).

## Scope

1. **`demo/run.sh`** (or Makefile target): the full skeleton on a
   fresh OpenShift namespace —

   ```
   prerequisites:  Tekton (Pipelines operator), CMA/KEDA operator,
                   label-import script applied (go,
                   quarkus-maven, aws, acme CRs present)
   1. kalf create --runtime go --extension aws \
        --eventtype com.amazonaws.s3.ObjectCreated foo_processor
   2. RepositoryClaim + BuildSource applied; repo seeded via push
   3. watch: BuildSource conditions -> Build Succeeded (tests ran)
      -> seeded Function created -> image in internal registry
   4. Credential (aws-irsa) + Trigger (sqs) applied
   5. send a message to the queue (or an SQS-compatible stand-in)
   6. observe: scale 0 -> 1, message processed, adapter acks,
      scale back to 0
   ```

2. **Failure-path demos** (each scripted, each asserting the plan's
   invariants — these are what make the demo a test):
   - failing unit test -> `TestFailing`, no Function roll
   - flip extension image to a broken one -> `BuildOutdated` then
     `BuildFailing` on dependents, running Functions untouched
   - pin back to last-good digest -> `BuildOutdated` clears,
     zero rebuilds (existing success found by the attempt set)
   - Trigger with non-permitted source -> `SourceUnauthorized`
   - `config.env` change -> pod roll, no rebuild
3. **Local-parity check**: `kalf build` on the same checkout
   produces a function whose emitted-envelope behavior matches the
   cluster-deployed one (materialization parity, asserted once)

## Out of scope

http mode (add as demo scenario when/if phase 1.5 lands), Kafka,
gates, FunctionRequest, multi-cluster.

## Done criteria

- `demo/run.sh` green from a clean cluster + fresh namespace,
  including all failure-path assertions
- Runnable by someone who has read only `mvp/README.md`

## Notes

- The SQS stand-in (a localstack-style container or an emulated
  queue) is acceptable for the demo *only* if the IRSA credential
  path is still exercised against real AWS in at least one manual
  run — otherwise the credential seam is untested
- Keep demo assets (the function, manifests) in this directory as
  the living example users copy from
