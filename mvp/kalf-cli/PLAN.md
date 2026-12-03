# kalf-cli — the developer's entire interface to the platform

## Status: prototype implemented

`kalf` (bash, promoted and hardened from the PoC script) +
`test-e2e.sh`. Implemented:

* `create` — sandboxed `/bin/create` (scratch dir, `--network none`,
  read-only `/extensions` staging for typed stubs), copy-out-validate-
  place, CLI-enforced no-overwrite
* `materialize` — `podman build --target src` of the composed
  Containerfile + **manifest-guarded export**: only manifest-owned
  paths + staged extensions are copied back (never a whole-tree copy),
  locally-modified generated files are refused (idempotency makes
  "differs from fresh" == "user-edited"; `--force` regenerates),
  stale manifest entries are pruned, and a snapshot of everything the
  export may touch is kept (last 5) for recovery
* `test` / `build` — the composed Containerfile's `test` target and
  final target, tests-before-artifact
* `run` — `podman run` with `--env`/`--env-file`/port flags
  (configuration as flags, never read from the cluster)
* `emit` — CloudEvents envelope POST (binary mode, Ce-* headers)
* **Catalog**: runtime/extension facts from a local directory — the
  offline cache. Default location `~/.kalf/catalogs` (populated by
  `../runtimes/install-catalog.sh`), with a development fallback to the
  repo's own `mvp/runtimes` tree; override with `KALF_CATALOG`.
  Build-time extension/runtime compatibility validation included.
  Cluster CR fetching via kubeconfig is the TODO (the seam is
  `load_runtime`/`load_extension`)

All e2e checks green: create (typed stub via staged aws extension),
no-overwrite refusal, materialize + idempotency, clobber refusal +
`--force` + snapshot recovery, user-file safety, test/build/run/emit
(direct and typed dispatch), `--env` run.

Not yet done (see plan below): `.env` skeleton from the merged
required-config contract, cluster CR fetching, `kalf build` tagging
conventions for the cluster registry.

## Scope

1. **`kalf create --runtime R [--extension E]... [--interface I]
   [--eventtype T]... NAME`**
   - Sandbox `/bin/create`: scratch dir, no network, non-root,
     read-only rootfs where practical — the toolkit image is someone
     else's code and never gets a writable mount of the checkout
   - Copy out, validate (regular files only, no symlinks, no path
     escapes, expected shape only), then place — the CLI enforces
     no-overwrite, not the runtime
2. **`kalf materialize [dir]`**
   - `podman build --target src` of the composed Containerfile
     (context = checkout, one digest-pinned `--build-arg` per named
     input, resolved from cluster CRs via kubeconfig or the local
     runtime cache)
   - Manifest-guarded export of `/src` over the checkout: touch only
     manifest-owned paths; refuse to clobber locally-modified files
     (require `--force`); snapshot affected paths before the first
     write (keep last N); stale-manifest pruning on the local side
   - Offline: local cache of Runtime/Extension CRs
3. **`kalf build`** — full composed-Containerfile build, same ARG
   resolution
4. **`kalf test`** — `podman build --target test` (layer-cached)
5. **`kalf run [dir]`** — build + `podman run -p 8080:8080`;
   `--env KEY=VAL` / `--env-file` flags; on first run generate a
   commented `.env` skeleton from the merged required-config
   contract, warn on missing required keys; never read cluster
   credentials; graceful shutdown on Ctrl-C
6. **`kalf emit --eventtype T [--file f] [--source s] [--id i]`** —
   POST the CloudEvents envelope to :8080; the envelope definition
   shared/tested for parity with the sqs-adapter
7. **CR fetch/cache layer**: kubeconfig-based fetch of
   Runtime/Extension CRs, local cache for offline use — shared by
   materialize/build/run

## Out of scope

`kalf create --remote` / FunctionRequest rendering, `kalf
add-eventtype`, `kalf build --remote`, mode flags (`--mode`,
`--emulate`), hot reload, cluster-push flows.

## Interfaces consumed / provided

- Consumes: Runtime/Extension CRs (or cache) for ARG resolution; the
  label/CR contract; toolkit entry points via podman
- Provides: the developer UX; the parity-tested CloudEvents envelope
  definition (shared with sqs-adapter)

## Done criteria

- Full local loop on both runtimes with zero cluster access (cache
  seeded once): create -> materialize -> test -> build -> run -> emit
  - `kalf materialize` with a user-modified generated file: loud
    refusal without `--force`
  - `kalf materialize` on a dirty tree (user code modified): works,
    user files untouched
  - Export never resurrects user-deleted files (manifest-only copy)
- `kalf create` into a non-empty directory: refuses, nothing touched
- Byte-identical materialization vs the on-cluster build (same
  composed Containerfile, same ARGs — verify once against
  build-operator output)

## Risks

- `podman cp` semantics on the export path (symlinks, permissions,
  deletions) — wrap and test; this is the one step that can destroy
  user work, hence the snapshot guard
- CR-fetch auth on clusters without kubeconfig port-forwarding to the
  API — keep the cache path first-class, not an afterthought
