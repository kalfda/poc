# kalfda PoC: runtime materialization & function builds with plain Containerfiles

Proof-of-concept for the core of the kalfda plan, using only local podman
and Containerfiles — no operator, no CRDs, no cluster.

## Terminology

* **Materialization** — the process that combines a function's committed
  (boilerplate-free) sources with a runtime's inputs into the complete,
  buildable source tree. It runs on *every* build; nothing it generates is
  ever committed.
* **Create** — writing the initial user-owned files (`kalf.yaml` + handler
  stub) of a new function. No boilerplate is generated at create time.
* **Toolkit image** — the runtime-owned image carrying the
  materialization/build logic and managed framework sources.
* **Extension** — a *data image* whose content lives under `/opt/kalfda`
  (a dependency fragment, managed library sources, eventtype templates).
  Never a script. Which extensions a function uses is the *function's*
  choice, declared in kalf.yaml — not the runtime's.

## What it demonstrates

1. **Runtimes and extensions are separate things, composed per-function.**

   - A **Runtime** (`runtimes/<name>/runtime.yaml` — the PoC equivalent of
     the Runtime CR) declares its image inputs (toolkit, final base) and
     its **build Containerfile**: everything from the `src` stage down —
     the build step, the final base image, the artifact copy, the
     entrypoint. This is the part that is genuinely language-specific.

     - `runtimes/vendor-go/` — a Go runtime: one toolkit image
       (`kalfda-runtime-vendor-go`, built on `hi/go`, carrying the
       materialization/build logic and the managed framework sources) plus
       the final base image.
     - `runtimes/quarkus-maven/` — the Java equivalent: a Quarkus/Funqy
       runtime on `ubi9/openjdk-21` (maven included). The function repo
       contains only `kalf.yaml` + a Funqy class
       (`src/main/java/function/Function.java`); materialization generates
       the `pom.xml` with the (runtime-pinned) Quarkus platform version.

   - An **Extension** (`extensions/<name>/extension.yaml` — the PoC
     equivalent of the Extension CR) declares its image and the runtimes
     it is compatible with. Two examples:

     - `extensions/acme/` — an enterprise managed-library extension: an
       image shipping Go sources with their own `go.mod`
       (independently versionable — the lib team can bump it without
       touching any toolkit image or function repo). The vendor-go
       runtime's materialization merges it into the generated `go.mod`.
     - `extensions/aws/` — a **fragment** extension: an image shipping
       only a declarative dependency fragment (`fragment.yaml`, schema
       `kalfda.org/dependencies/v1alpha1`: BOM imports + dependencies).
       The **base runtime's** `/bin/materialize` merges all materialized
       fragments into the generated `pom.xml` (deterministic ordering,
       dedup by groupId:artifactId, version conflicts are hard errors).
       Extensions are data; runtimes are code.

   There is deliberately **no runtime inheritance**: instead of an
   `acme-go` runtime extending `vendor-go`, acme publishes an Extension
   and each function composes it via kalf.yaml's (ordered) `extensions:`
   list — two functions on the same runtime can use different extension
   sets.

2. **The build is a composed Containerfile, in two parts:**

   * a **platform-rendered materialization preamble** — one stage per
     selected extension (copying its `/opt/kalfda` root into
     `/src/.kalfda/managed/<order>-<name>/`), then the **`src` stage**
     (committed sources on top, `/bin/materialize`), and
   * the **runtime's build Containerfile** (from `runtime.yaml`),
     concatenated after it — it may assume a completed `src` stage at
     `/src`.

   `kalf` renders exactly this composition (see `compose_containerfile`
   in `./kalf`); on the cluster the operator would do the same rendering
   at PipelineRun-creation time. Local and cluster builds are therefore
   byte-identical *by construction*.

   The toolkit image's entry points (the runtime contract):
   - `/bin/create` — writes ONLY the git-committable user-owned files
     (`kalf.yaml` — recording the runtime *and the ordered extension
     list*, since extensions are the function's choice — + handler stub
     + test stub). This is exactly what the operator would push to a newly
     provisioned function repository — deliberately *without* any
     materialization.
   - `/bin/materialize` — regenerates all boilerplate: `main.go`, `go.mod`
     with pinned versions (the *only* place versions exist), the managed
     framework library (`.kalfda/runtime-lib`), and — for functions
     composing extensions — merges the pre-materialized extension inputs
     under `.kalfda/managed/<order>-<name>/` into the generated `go.mod`
     / `pom.xml`.
   - `/bin/build` — compiles the materialized tree (`bin/function` /
     `target/quarkus-app`). Pure: artifact out, tests skipped.
   - `/bin/test` — runs the user's unit tests on the materialized tree
     (`go test` / `mvn test`). Tests are a separate *target*, not a step
     inside `/bin/build`: the runtime's build Containerfile exposes a
     `test` stage (`FROM src AS test`), exactly the `src`-target pattern.
     The test framework is part of the runtime's managed dependency set
     (plain `go test`; JUnit 5 merged into the generated `pom.xml` like
     any other managed dependency) — users never choose one. The test
     *stub* is written once by `/bin/create`, next to the handler stub,
     under the same ownership rule.

   (No `/bin/meta`: the toolkit's self-description lives in the image's
   OCI labels — read via `podman inspect`, never by executing the image.)

3. **A function repo contains only user code**
   (`functions/hello-processor/`, `functions/acme-processor/`):
   `handler.go` + `handler_test.go` + `kalf.yaml` (+, for Java, the Funqy
   class and its test). No `go.mod`,
   no `main()`, no server code, no pinned versions — and no copy of
   managed libraries. kalf.yaml names the runtime and the extensions —
   never any image or version.

4. **Local dev is the same composed Containerfile as the cluster build**:
   - `kalf materialize` = `podman build --target src` of the composed
     Containerfile (context = the function checkout, one `--build-arg`
     per image input) + export of `/src` back into the checkout. The IDE
     gets the complete tree, including extension-managed library sources.
   - `kalf test` = `podman build --target test` of the same composed
     Containerfile — the src stage (materialization) is layer-cached, so
     iterating on tests re-runs only what changed; local and cluster
     test logic are byte-identical by construction.
   - `kalf build` = full build of the same composed Containerfile (final
     target) — but running the `test` target first, like every managed
     build would on the cluster (the PipelineRun builds tests before
     push; a failing test fails the build).
   - `kalf run` + `kalf emit` = run the built image on :8080 and POST
     CloudEvents envelopes at it (`Ce-Type` routing). Every function
     speaks http locally, whatever its Trigger's invocation mode would
     be on the cluster — the adapter fallback means the function
     container is always the http wrapper. `kalf emit` delivers exactly
     the envelope shape the adapter/interceptor delivers on the cluster;
     config comes as `--env`/`--env-file` flags, never read from the
     cluster.
   - `kalf create` = `/bin/create` (user files only — kalf.yaml, handler
     stub + test stub — what the operator
     would seed a newly provisioned git repo with on FunctionRequest
     creation; no materialization, nothing generated is ever committed).
     **Create safety**: `/bin/create` is someone else's code, so it never
     gets a writable mount of anything the user owns — it runs against a
     scratch directory (`--network none`), and `kalf` copies the produced
     files out, validates them (regular files only, no symlinks), and
     places them itself, refusing to overwrite anything existing. The
     no-overwrite guarantee is enforced by the CLI, not promised by the
     image.

## Usage

```sh
cd materialization-poc
./kalf build-runtime runtimes/vendor-go        # Go runtime
./kalf build-extension extensions/acme         # ...and its extensions
./kalf build-runtime runtimes/quarkus-maven    # Java runtime
./kalf build-extension extensions/aws          # ...and its extensions

./kalf create --runtime vendor-go --extension acme \
              --eventtype com.acme.OrderShipped my-function
                                          # only kalf.yaml + handler.go +
                                          # handler_test.go (git-ready)
./kalf materialize functions/acme-processor   # materialize into local checkout
./kalf test functions/acme-processor         # run the unit tests
./kalf build functions/acme-processor     # test + build the function image
./kalf run functions/acme-processor       # run it on :8080
./kalf emit --eventtype com.acme.OrderShipped --source local-dev <<< 'hello'
# {"result":"audit[com.acme.OrderShipped from local-dev]: HELLO"}
#          ^^^^^ from the acme managed-library extension
#          (kalf emit POSTs a CloudEvents envelope - the same shape the
#           adapter/interceptor delivers on the cluster)

# Quarkus/Funqy function composing the aws fragment extension:
./kalf materialize functions/s3-processor     # -> pom.xml (funqy + junit + aws BOM/deps)
./kalf test functions/s3-processor       # mvn test (downloads deps)
./kalf build functions/s3-processor       # maven build (downloads deps)
./kalf run functions/s3-processor

./kalf emit --eventtype com.amazonaws.s3.ObjectCreated <<< '"a new file in the bucket"'
# "s3 processor got: a new file in the bucket"
```

Trying to compose an extension with a runtime it does not declare
compatibility with fails fast (`kalf create` checks up front; the
materialization preamble's rendering would fail the same way on the
cluster — the operator's build-time validation):

```sh
./kalf create --runtime quarkus-maven --extension acme nope
# ERROR: extension 'acme' does not support runtime 'quarkus-maven'
```

## Notes

- The Go runtime's materialization logic is a small Go program
  (`runtimes/vendor-go/runtime-main/`) compiled into `/bin/materialize`
  and `/bin/create` (mode selected via argv[0]); the
  Quarkus runtime uses a bash dispatcher
  (`runtimes/quarkus-maven/bin/runtime.sh`) with the same entry-point
  names.
- `hi/go` is a minimal image (no sed/awk), so the materialization logic
  is itself written in Go there; the ubi9/openjdk image has a full
  shell, so the Java runtime can be plain bash.
- `.kalfda/` (everything under it: `runtime-lib/`, `managed/`) plus the
  generated root files (`go.mod`, `main.go`, `pom.xml`, ...) are runtime-
  owned, gitignored, and regenerated from scratch on every build.
- The toolkit and extension images carry **OCI labels**
  (`org.kalfda.runtime.*` / `org.kalfda.extension.*`) - the authoritative,
  machine-readable self-descriptions, readable via `podman inspect`
  without executing anything. On the cluster, the importer controller
  would turn these into the Runtime/Extension CRs (see kalfda-plan.md,
  "Installing runtimes and extensions"); the PoC's hand-written
  `runtime.yaml` / `extension.yaml` stand in for those imported CRs.
- The PoC's kalf.yaml uses a flat `key: value` format with a
  comma-separated `extensions:` list; the real kalf.yaml (see
  kalfda-plan.md) is a versioned document with a proper ordered list —
  the PoC parser (`kalf`'s `kalf_yaml_get` and the runtimes' simple
  parsers) is deliberately minimal.
