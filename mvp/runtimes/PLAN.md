# runtimes — the go and quarkus-maven toolkits

## Status: prototype implemented

Promoted from materialization-poc/ (vendor-go renamed to `go`), with
the MVP hardening from the plan:

* **Labels**: full `app.kalfda.org/*` set on both toolkits and both
  extensions (`extensions/{acme,aws}`); round-tripped through
  `kalfda-import` in the e2e test
* **Catalog install**: `install-catalog.sh` copies the runtime.yaml /
  extension.yaml facts into `~/.kalf/catalogs` (the `kalf` CLI's
  default catalog location; optional DEST argument for testing)
* **kalf.yaml schema**: `apiVersion` written by `/bin/create`, skew-
  checked by both runtimes' `/bin/materialize` (newer = hard error;
  tested)
* **Multi-eventtype (typed interface)**: `eventtypes:` list in
  kalf.yaml, one handler method per eventtype
  (`com.acme.OrderCreated` -> `onOrderCreated`), dispatched on
  `Ce-Type` (tested with two eventtypes end to end)
* **Manifest + pruning**: both runtimes write `.kalfda/manifest` and
  prune stale entries from the previous one before regenerating
  (tested: stale entry pruned, pruned file not resurrected, user file
  untouched)
* **Idempotency**: tested via content-hash comparison of two
  consecutive materializations

* **Eventtype templates** (schema `kalfda.org/eventtype/v1alpha1`):
  extensions may make an eventtype *payload-typed*. The aws extension
  now ships both a quarkus dependency fragment and go content: a
  managed library (`events.S3Event`-shaped types, own go.mod) plus an
  eventtype template whose `adapter` block is rendered into the
  generated dispatch (bridging the runtime's envelope handler to a
  lambda-style typed handler `onS3ObjectCreated(ctx, aws.S3Event)
  error`) and whose `handlerStub`/`testStub` are rendered into
  handler.go / handler_test.go at create time. Templates are data:
  import merging (declared `imports:`/`stubImports:`/`testStubImports:`,
  deduped), last-wins collisions across the ordered extension list,
  and apiVersion skew checks are all owned by the base runtime
  (tested). Default and template eventtypes flow through ONE dispatch
  assembly path (`assembleDispatch`). `/bin/create` reads templates
  from a caller-staged `/extensions/<order>-<name>/` root (the
  create-time equivalent of the build preamble's `.kalfda/managed/`).

`test-e2e.sh` covers: image builds, label round-trip, staged &
sandboxed `/bin/create` (mixed eventtypes: one default, one typed),
two-part Containerfile composition, test target, full build, run +
emit (direct and typed dispatch), and the materialization invariants
incl. template skew. `--with-quarkus` adds the quarkus-maven path
(slower: maven) and confirms the aws extension's go content is
ignored by the quarkus runtime.

Not yet done (see plan below): fragment-version-conflict e2e for the
Go variant of extension merging, `kalf`-CLI parity (byte-identical
local vs cluster materialization - a kalf-cli concern), ignore-list
enforcement of "nothing generated is ever committed" beyond the
.gitignore.

## Scope (original plan)

Per runtime (both `go` and `quarkus-maven`):

1. **Entry-point contract hardening** (the toolkit contract is the
   runtime's entire public surface):
   - `/bin/create`: user-owned files only (kalf.yaml with
     `apiVersion`, handler stub per eventtype, test stub per
     handler); refuse-to-overwrite; no materialization
   - `/bin/materialize`: idempotent; manifest of runtime-owned paths
     (`.kalfda/manifest`, never committed); prune previous manifest's
     entries before regenerating; extension fragment merging
     (deterministic ordering, dedup, conflicting versions = hard
     error, fragment schema skew check); writes only runtime-owned
     files
   - `/bin/build`: materialized tree in, artifact out; pure — no
     tests inside
   - `/bin/test`: managed test runner, non-zero exit on failure
2. **Build Containerfiles**: `FROM src` contract (completed src stage
   at `/src`, extension content at `.kalfda/managed/<order>-<name>/`),
   minimal final base, non-root user
3. **`test` stage** in the build Containerfile
   (`FROM src AS test` / `RUN /bin/test /src`)
4. **OCI labels**: everything the label-import script imports —
   name, stream, language, default flag, support lists (eventtypes,
   interfaces, modes), kalf.yaml + fragment schema versions,
   required-config, named input refs, Containerfile path, runtime
   compatibility for extensions
5. **Build context ignore list** (runtime-provided): generated paths
   excluded from `COPY .` — this is the enforcement of
   "nothing generated is ever committed"; a committed generated file
   must not leak into builds
6. **Managed library sources** (per PoC): framework/wrapper code
   baked into the toolkit image; the JVM runtime's curated Quarkus
   platform version pin
7. **A small eventtype template set** exercising the aws/acme
   extensions end to end

## Out of scope

Native modes (no in-process SQS consumer), `/bin/dev` hot reload,
more languages, stream *families* beyond one stream per runtime
(keep `default: true` trivially satisfied in MVP).

## Interfaces consumed / provided

- Consumes: the label schema + fragment schema (agree with api/
  early, on paper — this is the contract that unblocks parallel work)
- Provides: toolkit + base images, the two Runtime CRs (via the
  import script), the `src`/`test` stage contract the CLI and
  build-operator render against

## Done criteria

- `kalf create` -> `kalf materialize` -> `kalf build` -> `kalf test`
  -> `kalf run` + `kalf emit` works for both runtimes, driven by the
  PoC CLI, no cluster
- Materialize twice: byte-identical trees; delete a generated file,
  re-materialize: pruned/restored per manifest; add a stray file
  under a generated path: untouched
- Two functions on go with different extension sets build
  with different generated dependency manifests
- Composing an extension with a conflicting dependency version:
  hard error naming the coordinate
- Labels import cleanly through the api/ script
- An accidentally committed generated file demonstrably does not
  affect the build (ignore list)

## Risks

- Go module merges across extension `go.mod`s (the PoC solved
  fragments for Maven; the Go variant of fragment merging needs the
  same rigor — deterministic, dedup, conflict = error)
- Manifest/pruning edge cases on runtime upgrade (old manifest lists
  paths the new version doesn't generate): the pruning rule must use
  the *pre-update* manifest; test explicitly with a simulated
  upgrade
