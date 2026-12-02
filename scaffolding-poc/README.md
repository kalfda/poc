# kalfda PoC: runtime scaffolding & function builds with plain Containerfiles

Proof-of-concept for the core of the kalfda plan, using only local podman
and Containerfiles — no operator, no CRDs, no cluster.

## What it demonstrates

1. **A Runtime is a list of named image inputs + a Containerfile** that
   composes them (`runtimes/<name>/runtime.yaml` — the PoC equivalent of
   the Runtime CR). Roles like "scaffold" or "final base" are conventions
   of the runtime's Containerfile, not enforced by the platform:

   - `runtimes/vendor-go/` — a simple runtime: one scaffold image
     (`kalfda-runtime-vendor-go`, built on `hi/go`, carrying the
     scaffolding/build logic and the managed framework sources) plus the
     final base image.
   - `runtimes/acme-go/` — a **composite runtime**: it *reuses* vendor-go's
     scaffold image unchanged and composes it with an independently
     versioned managed-library image (`kalfda-lib_acme`, built from
     `runtimes/acme-go/images/lib_acme/`). The lib team can bump their
     image without touching the scaffold image or any function repo.

   - `runtimes/quarkus-maven/` — the Java equivalent: a Quarkus/Funqy
     runtime on `ubi9/openjdk-21` (maven included). The function repo
     contains only `kalf.yaml` + a Funqy class
     (`src/main/java/function/Function.java`); the scaffold generates the
     `pom.xml` with the (runtime-pinned) Quarkus platform version.
   - `runtimes/quarkus-maven-aws/` — a **fragment extension**: composes
     the quarkus-maven scaffold image (reused unchanged) with
     `kalfda-aws_lib`, an image shipping only a declarative dependency
     fragment (`fragment.yaml`, schema `kalfda.io/dependencies/v1`: BOM
     imports + dependencies). The **base runtime's** `/bin/scaffold`
     merges all materialized fragments into the generated `pom.xml`
     (deterministic ordering, dedup by groupId:artifactId, version
     conflicts are hard errors). Extensions are data; runtimes are code.

   The scaffold image's entry points (the runtime contract):
   - `/bin/create` — writes ONLY the git-committable user-owned files
     (`kalf.yaml` + handler stub; the runtime name is passed via
     `KALFDA_RUNTIME_NAME` since composite runtimes share a scaffold
     image). This is exactly what the operator would push to a newly
     provisioned function repository — deliberately *without* any
     scaffolding.
   - `/bin/scaffold` — regenerates all boilerplate: `main.go`, `go.mod`
     with pinned versions (the *only* place versions exist), the managed
     framework library (`.kalfda/runtime-lib`), and — for composite
     runtimes — merges the pre-materialized managed library inputs from
     `.kalfda-managed/<name>/` into `.kalfda/managed/<name>/` + the
     generated `go.mod`.
   - `/bin/build` — compiles the scaffolded tree into `bin/function`.
   - `/bin/meta` — the runtime image's self-description (name).

2. **The one convention beyond "a Containerfile"**: every runtime's
   Containerfile must expose a targetable **`scaffold` stage** ending with
   the fully-scaffolded source tree at `/src`, with all managed inputs
   already materialized (the `COPY --from` of library inputs happens
   *inside* the scaffold stage, *before* `/bin/scaffold` runs — this is
   what makes composite runtimes work both on the cluster and locally).

3. **A function repo contains only user code**
   (`functions/hello-processor/`, `functions/acme-processor/`):
   `handler.go` + `kalf.yaml`. No `go.mod`, no `main()`, no server code, no
   pinned versions — and no copy of managed libraries.

4. **Local dev is the same Containerfile as the cluster build**:
   - `kalf refresh` = `podman build --target scaffold` (context = the
     function checkout, one `--build-arg` per named image input) + export
     of `/src` back into the checkout. The IDE gets the complete tree,
     including managed library sources; local and cluster scaffolding are
     byte-identical *by construction*.
   - `kalf build` = full build of the same Containerfile (final target).
   - `kalf create` = `/bin/create` (user files only — what the operator
     would seed a newly provisioned git repo with on Function CR creation;
     no scaffolding, nothing generated is ever committed).

## Usage

```sh
cd scaffolding-poc
./kalf build-runtime runtimes/vendor-go         # Go runtimes
./kalf build-runtime runtimes/acme-go
./kalf build-runtime runtimes/quarkus-maven     # Java runtimes
./kalf build-runtime runtimes/quarkus-maven-aws

./kalf create --runtime acme-go --eventtype com.acme.OrderShipped my-function
                                          # only kalf.yaml + handler.go (git-ready)
./kalf refresh functions/acme-processor   # scaffold into local checkout
./kalf build functions/acme-processor     # build the function image
./kalf run functions/acme-processor       # run it on :8080

curl -H 'Ce-Type: com.acme.OrderShipped' -d 'hello' localhost:8080/
# {"result":"audit[com.acme.OrderShipped from test]: HELLO"}
#          ^^^^^ from the acme managed library (composite runtime)

# Quarkus/Funqy function with the aws fragment extension merged in:
./kalf refresh functions/s3-processor     # -> pom.xml (funqy + aws BOM/deps)
./kalf build functions/s3-processor       # maven build (downloads deps)
./kalf run functions/s3-processor

curl -X POST -d '"a new file in the bucket"' localhost:8080/onObjectCreated
# "s3 processor got: a new file in the bucket"
```

Note: the Java function class lives at
`src/main/java/function/Function.java` in the function repo (maven source
layout); like `handler.go` in the Go runtimes, it is the only
user-maintained source file.

## The Runtime CRD mapping

| Runtime CRD field      | PoC equivalent                                        |
|------------------------|-------------------------------------------------------|
| named image inputs     | `runtime.yaml` `images:` (name → local image tag)     |
| containerfile          | `runtime.yaml` `containerfile:` (ARG per input name)  |
| resolved input digests | `Runtime.status.resolvedImages` (cluster-side; PoC    |
|                        | resolves tags from runtime.yaml directly)             |

Notes:
- Input names must be valid ARG identifiers (`lib_acme`, not `lib-acme` —
  Containerfile ARG names cannot contain hyphens).
- On the cluster, the operator resolves image inputs from the Runtime CR
  to digests at PipelineRun-creation time and runs the same Containerfile
  via Tekton; `Function.status.lastBuild.inputs` records the digests used
  (see kalfda-plan.md, "Building function images on the cluster").
- The final base image is deliberately *not* in `kalf.yaml`. Like
  dependency versions, it is runtime-managed state: bumping it is just
  rebuilding the runtime's input image, without touching any function
  repository.
- `hi/go` is a minimal image (no sed/awk), so the scaffold logic is itself
  a compiled Go binary — compiled during the runtime image build.
