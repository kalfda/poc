# sqs-adapter — the reference transport adapter

## Status: implemented and verified end-to-end (real SQS, cluster, IRSA)

Adapter + contract doc + Containerfile + standalone e2e (podman,
real SQS, cluster-built function image) done. Verified on-cluster as
the serving-operator's Trigger sidecar: IRSA via the projected
web-identity token, CloudEvents delivery, ack-on-2xx, scale-to-zero
around it. Remaining: the OTel envelope is phase-2 (structured logs
are the MVP envelope, see CONTRACT.md).

One generic image, one mode. The universal fallback that gives every
runtime SQS support with zero per-runtime work.

## Scope

1. **Adapter container** (sidecar in the function pod):
   - Long-poll the SQS queue with the function pod's credentials
     (IRSA via the serviceaccount the serving-operator annotated)
   - POST each message to the function container on
     `localhost:8080` as a CloudEvents envelope (the exact envelope
     `kalf emit` produces locally — this parity is a contract)
   - Ack on 2xx (delete the message); non-2xx leaves it for
     redelivery per the queue's own policy
   - Config from environment (queue URL, batch size, poll interval) —
     changing the queue is a config update and pod roll, never a
     rebuild
2. **Mode contract documentation**: the `sqs` InvocationMode's
   contract in prose — payload shape at the handler, ack semantics,
   redelivery, batching, deadline, observability envelope. The
   conformance *suite* is deferred; the *contract doc* is not — the
   adapter is its reference implementation, so write the doc from the
   adapter and keep them in one repo.
3. **Observability envelope**: adapter emits the mode's OTel metrics/
   spans/structured logs (queue depth, poll latency, handler
   round-trip, ack/error counts) — the cross-cutting uniformity the
   plan promises is only real if the adapter demonstrates it.
4. **Deployment wiring contract** with serving-operator: how the
   adapter is attached (sidecar), which env vars it reads, readiness
   semantics.

## Out of scope

Kafka adapter, native modes, DLQ handling beyond queue-native
redrive, adapter image override per InvocationMode (schema exists,
MVP ships the vendor image), platform-side certification.

## Interfaces consumed / provided

- Consumes: function pod's serviceaccount credentials, the handler's
  http wrapper on :8080, mode config env vars
- Provides: the reference implementation of a mode contract; the
  pattern later adapters (kafka) copy; the contract doc later native
  modes must satisfy

## Done criteria

- Adapter + PoC http-wrapper function processes messages
  end-to-end (standalone podman test, no operator needed — keep it
  testable in isolation)
- Envelope byte-identical to `kalf emit` output (add a parity test)
- Handler 500: message not deleted, redelivered per queue policy
- Metrics visible via the OTel env contract with a local collector
- Contract doc merged

## Risks

- Envelope drift between adapter and `kalf emit`: the parity test is
  the mitigation; put both envelope definitions in one shared place
  if feasible
- Long-poll + graceful shutdown interplay (SIGTERM during a poll
  window): test it, it will happen on every scale-to-zero
