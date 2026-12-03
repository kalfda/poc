# kalfda MVP — component breakdown

One directory per independently buildable component, each with a
PLAN.md (goal, scope, interfaces, deliverables, done criteria).
Scope rationale and cut lines: see `../mvp-scope.md`.

## Components and dependency order

```
                    ┌─────────────┐
                    │    api      │  CRDs, label-import script, resolver
                    └──────┬──────┘
           ┌───────────────┼────────────────┐
           ▼               ▼                ▼
   ┌───────────────┐ ┌────────────┐  ┌─────────────┐
   │ build-operator │ │  runtimes  │  │  kalf-cli   │
   └───────┬───────┘ └─────┬──────┘  └─────────────┘
           │               │    (runtimes & CLI depend only on the
           ▼               │     label/CR contract, not on operators)
   ┌───────────────┐       │
   │serving-operator│      │
   └───────┬───────┘       │
           ▼               ▼
   ┌───────────────┐ ┌────────────┐
   │  sqs-adapter   │ │  git-plane │
   └───────────────┘ └────────────┘
           └───────┬───────┘
                   ▼
                ┌──────┐
                │ demo │  end-to-end walking skeleton
                └──────┘
```

Parallelizable: `runtimes` and `kalf-cli` only need the *label/CR
contract* agreed early (the `api` schemas on paper) — they can build
against the PoC immediately.

## Walking skeleton (the demo `demo/` must produce)

```
kalf create --runtime vendor-go --extension aws \
    --eventtype com.amazonaws.s3.ObjectCreated foo_processor
  -> push to provisioned repo
  -> BuildSource CR
  -> operator resolves inputs to digests, composes Containerfile,
     emits PipelineRun (test target first, then build+push)
  -> image lands in internal registry, immutable tag
  -> seeded Function (degenerate selector, minScale: 0)
  -> one sqs Trigger with the adapter
  -> message processed, deployment scales 0 -> 1 -> 0
```
