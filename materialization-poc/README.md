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

## What it demonstrates

1. **A Runtime is a list of named image inputs + a Containerfile** that
   composes them (`runtimes/<name>/runtime.yaml` — the PoC equivalent of
   the Runtime CR). Roles like "toolkit" or "final base" are conventions
   of the runtime's Containerfile, not enforced by the platform:

   - `runtimes/vendor-go/` — a simple runtime: one toolkit image
     (`kalfda-runtime-vendor-go`, built on `hi/go`, carrying the
     materialization/build logic and the managed framework sources) plus the
     final base image.
   - `runtimes/acme-go/` — a **composite runtime**: it *reuses* vendor-go's
     toolkit image unchanged and composes it with an independently
     versioned managed-library image (`kalfda-lib_acme`, built from
     `runtimes/acme-go/images/lib_acme/`). The lib team can bump their
     image without touching the toolkit image or any function repo.

   - `runtimes/quarkus-maven/` — the Java equivalent: a Quarkus/Funqy
     runtime on `ubi9/openjdk-21` (maven included). The function repo
     contains only `kalf.yaml` + a Funqy class
     (`src/main/java/function/Function.java`); materialization generates the
     `pom.xml` with the (runtime-pinned) Quarkus platform version.
   - `runtimes/quarkus-maven-aws/` — a **fragment extension**: composes
     the quarkus-maven toolkit image (reused unchanged) with
     `kalfda-aws_lib`, an image shipping only a declarative dependency
     fragment (`fragment.yaml`, schema `kalfda.org/dependencies/v1alpha1`: BOM
     imports + dependencies). The **base runtime's** `/bin/materialize`
     merges all materialized fragments into the generated `pom.xml`
     (deterministic ordering, dedup by groupId:artifactId, version
     conflicts are hard errors). Extensions are data; runtimes are code.

   The toolkit image's entry points (the runtime contract):
   - `/bin/create` — writes ONLY the git-committable user-owned files
     (`kalf.yaml` + handler stub; the runtime name is passed via
     `KALFDA_RUNTIME_NAME` since composite runtimes share a toolkit
     image). This is exactly what the operator would push to a newly
     provisioned function repository — deliberately *without* any
     materialization.
   - `/bin/materialize` — regenerates all boilerplate: `main.go`, `go.mod`
     with pinned versions (the *only* place versions exist), the managed
     framework library (`.kalfda/runtime-lib`), and — for composite
     runtimes — merges the pre-materialized managed library inputs under
     `.kalfda/managed/<name>/` into the generated `go.mod`.
   - `/bin/build` — compiles the materialized tree into `bin/function`.
   - `/bin/meta` — the runtime image's self-description (name).

2. **The one convention beyond "a Containerfile"**: every runtime's
   Containerfile must expose a targetable **`src` stage** ending with
   the fully-materialized source tree at `/src`, with all managed inputs
   already materialized (the `COPY --from` of library inputs happens
   *inside* the `src` stage, *before* `/bin/materialize` runs — this is
   what makes composite runtimes work both on the cluster and locally).

3. **A function repo contains only user code**
   (`functions/hello-processor/`, `functions/acme-processor/`):
   `handler.go` + `kalf.yaml`. No `go.mod`, no `main()`, no server code, no
   pinned versions — and no copy of managed libraries.

4. **Local dev is the same Containerfile as the cluster build**:
   - `kalf materialize` = `podman build --target src` (context = the
     function checkout, one `--build-arg` per named image input) + export
     of `/src` back into the checkout. The IDE gets the complete tree,
     including managed library sources; local and cluster materialization
     are byte-identical *by construction*.
   - `kalf build` = full build of the same Containerfile (final target).
   - `kalf create` = `/bin/create` (user files only — what the operator
     would seed a newly provisioned git repo with on Function CR creation;
     no materialization, nothing generated is ever committed).

## Usage

```sh
cd materialization-poc
./kalf build-runtime runtimes/vendor-go         # Go runtimes
./kalf build-runtime runtimes/acme-go
./kalf build-runtime runtimes/quarkus-maven     # Java runtimes
./kalf build-runtime runtimes/quarkus-maven-aws

./kalf create --runtime acme-go --eventtype com.acme.OrderShipped my-function
                                          # only kalf.yaml + handler.go (git-ready)
./kalf materialize functions/acme-processor   # materialize into local checkout
./kalf build functions/acme-processor     # build the function image
./kalf run functions/acme-processor       # run it on :8080

curl -H 'Ce-Type: com.acme.OrderShipped' -H 'Ce-Source: test' -d 'hello' localhost:8080/
# {"result":"audit[com.acme.OrderShipped from test]: HELLO"}
#          ^^^^^ from the acme managed library (composite runtime)

# Quarkus/Funqy function with the aws fragment extension merged in:
./kalf materialize functions/s3-processor     # -> pom.xml (funqy + aws BOM/deps)
./kalf build functions/s3-processor       # maven build (downloads deps)
./kalf run functions/s3-processor

curl -X POST -d '"a new file in the bucket"' localhost:8080/onObjectCreated
# "s3 processor got: a new file in the bucket"
```

## Notes

- The Go runtime's materialization logic is a small Go program
  (`runtimes/vendor-go/runtime-main/`) compiled into `/bin/materialize`,
  `/bin/create` and `/bin/meta` (mode selected via argv[0]); the
  Quarkus runtime uses a bash dispatcher
  (`runtimes/quarkus-maven/bin/runtime.sh`) with the same entry-point
  names.
- `hi/go` is a minimal image (no sed/awk), so the materialization logic
  is itself written in Go there; the ubi9/openjdk image has a full
  shell, so the Java runtime can be plain bash.
- `.kalfda/` (everything under it: `runtime-lib/`, `managed/`) plus the
  generated root files (`go.mod`, `main.go`, `pom.xml`, ...) are runtime-
  owned, gitignored, and regenerated from scratch on every build.
