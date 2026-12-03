# demo — the walking skeleton, end to end

The MVP's definition of done, as an executable, repeatable demo
(scripted, not a slide deck).

## Scope

1. **`demo/run.sh`** (or Makefile target): the full skeleton on a
   fresh OpenShift namespace —

   ```
   prerequisites:  Tekton (Pipelines operator), CMA/KEDA operator,
                   label-import script applied (vendor-go,
                   quarkus-maven, aws, acme CRs present)
   1. kalf create --runtime vendor-go --extension aws \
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
