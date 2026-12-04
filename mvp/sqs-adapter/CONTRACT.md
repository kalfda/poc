# The `sqs` invocation mode contract

The contract this adapter is the reference implementation of. A
runtime claiming *native* sqs mode must pass a conformance suite built
from this document (the suite itself is future work; the adapter is
the executable spec for now).

## Payload at the handler

Each SQS message body is delivered to the function as a CloudEvents
event in **binary mode**:

```
POST / HTTP/1.1
Ce-Type:     <eventtype>
Ce-Source:   <the queue URL>
Ce-Id:       <the SQS MessageId>
Content-Type: application/octet-stream

<the raw message body, byte-for-byte>
```

- `Ce-Type` comes from the message's `ce-type` SQS message attribute
  when present, otherwise the binding's configured default eventtype
  (`EVENTTYPE` env, set by the Trigger controller from the function's
  observed kalf.yaml).
- This envelope is byte-identical to what `kalf emit` produces locally
  and what the http-mode interceptor produces on the cluster - local
  and cluster delivery differ only in transport, never in payload
  shape. (Verified: the function's typed dispatch - which routes on
  `Ce-Type` - accepts adapter deliveries.)

## Ack semantics

**Ack on 2xx.** A 2xx response causes the message to be deleted
(acked). Any other outcome - connection failure, non-2xx - leaves the
message undeleted, to be redelivered per the queue's own redrive
policy (visibility timeout first, then the queue's redrive/DLQ
settings). The adapter itself does not retry deliveries; the queue is
the retry machinery. `ack-on-success` therefore means exactly
"delete after a 2xx".

## Batching

The adapter receives up to `MAX_MESSAGES` (default 5) messages per
long poll but delivers and acks them **one by one**: a failing message
never blocks or fails its batch-mates. Batch size is a throughput
knob, not a delivery semantic - handlers see exactly one event per
invocation. (Per-batch handler invocation is a native-mode
optimization, not part of this contract.)

## Deadline

The handler's deadline is the queue's visibility timeout (default 30s
on the demo queue): an unacked message reappears after it. The
adapter's HTTP client timeout (10m) is deliberately looser than any
sane visibility timeout - the queue owns the deadline.

## Redelivery

At-least-once: SQS guarantees at-least-once delivery and the adapter
adds no dedup, so handlers must be idempotent. The observable
redelivery behavior on handler failure: the message stays invisible
for the visibility timeout, then reappears; after
`maxReceiveCount` (queue redrive policy) it moves to the DLQ
(`<trigger>-dlq` naming convention when the queue has one).

## Observability envelope

Structured log lines (`delivered <id> (type=<t>, <n> bytes) -> <status>`,
`delivery failed ... message NOT acked`) are the MVP envelope; OTel
spans/metrics (queue depth, poll latency, handler round-trip, ack/error
counts) are the phase-2 envelope, asserted by the conformance suite
once it exists.

## Configuration

Environment only - changing which queue a function consumes is a
config update and a pod roll, never a rebuild:

| env                 | meaning                                    | default     |
|---------------------|--------------------------------------------|-------------|
| `QUEUE_URL`         | the queue to consume (required)            | -           |
| `FUNCTION_ENDPOINT` | the function's http wrapper                | `http://localhost:8080` |
| `EVENTTYPE`         | default Ce-Type for attribute-less messages| -           |
| `POLL_WAIT_SECONDS` | SQS long-poll wait                         | `20`        |
| `MAX_MESSAGES`      | receive batch size (1-10)                  | `5`         |

AWS credentials: the environment / IRSA chain (`AWS_ROLE_ARN` +
`AWS_WEB_IDENTITY_TOKEN_FILE`, projected by the serving operator from
the `aws-irsa` Credential; the SDK exchanges the service-account token
natively - no EKS webhook needed).
