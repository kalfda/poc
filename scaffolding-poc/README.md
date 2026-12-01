# kalfda PoC: runtime scaffolding & function builds with plain Containerfiles

Proof-of-concept for the core of the kalfda plan, using only local podman and
Containerfiles — no operator, no CRDs, no cluster.

## What it demonstrates

1. **A Runtime is just an image** (`runtimes/vendor-go/`), built on top of
   `registry.access.redhat.com/hi/go:latest`. It ships:
   - `/bin/create` — initialize a new function directory: writes the initial
     user files (`kalf.yaml` from the runtime's self-description
     (`runtime.yaml`: runtime name, default base image) plus a `handler.go`
     stub from a runtime-owned template), then runs the scaffold.
   - `/bin/scaffold` — refresh mode: reads the function's `kalf.yaml` and
     generates all boilerplate: `main.go` (HTTP server wiring + event-type
     dispatch), `go.mod` with pinned versions (the *only* place versions
     exist), and the managed framework library (`.kalfda/runtime-lib`).
   - `/bin/build` — compiles the scaffolded tree into `bin/function`.
   Both entry points are built from one Go source and dispatch on argv[0]:
   `create` must write *user-owned* files (and refuses to overwrite them),
   while `scaffold` only ever writes *runtime-owned* files - a useful
   separation of contracts for the runtime author.
   - The managed framework sources (event contract, HTTP server
     boilerplate). A security/CVE update is just: rebuild the runtime image
     (which picks up a fresh `hi/go`) and rebuild functions.

2. **A function repo contains only user code** (`functions/hello-processor/`):
   `handler.go` + `kalf.yaml`. No `go.mod`, no `main()`, no server code, no
   pinned versions.

3. **Building is always scaffold-on-top-of-sources** via one generic
   Containerfile (`Containerfile.function`) parameterized with
   `RUNTIME_IMAGE`/`BASE_IMAGE` ARGs:
   ```
   scaffold stage:  COPY sources → /bin/scaffold
   build stage:     /bin/build
   final stage:     binary copied into registry.access.redhat.com/hi/core-runtime
   ```

## Usage

```sh
cd poc
./kalf build-runtime runtimes/vendor-go      # build the runtime image
./kalf create --eventtype com.acme.OrderShipped my-function  # create a new function
./kalf build functions/hello-processor       # build a function image
./kalf run functions/hello-processor         # run it on :8080
./kalf refresh functions/hello-processor     # scaffold into a local checkout (for IDE/dev)

curl -H 'Ce-Type: com.acme.OrderCreated' -d 'hello' localhost:8080/
# {"result":"processed com.acme.OrderCreated event (5 bytes): HELLO"}
```

## The Runtime CRD mapping

What a Runtime CR would contain, and its PoC equivalent:

| Runtime CRD field    | PoC equivalent                                |
|----------------------|-----------------------------------------------|
| scaffold image       | `kalfda-runtime-vendor-go` (RUNTIME_IMAGE ARG)|
| builder image        | same image, provides `/bin/build`             |
| base runtime image   | runtime-owned (`runtime.yaml`, via `/bin/meta`) — never pinned by functions |
| scaffold params      | `kalf.yaml` (eventtype, ...)                  |

Note: the final base image is deliberately *not* in `kalf.yaml`. Like
dependency versions, it is runtime-managed state: bumping it is just
rebuilding the runtime image, without touching any function repository.
`kalf build` asks the runtime image for it via `/bin/meta`.

Runtime *extensions* (e.g. `acme-go` on top of `vendor-go-aws`) would map to a
runtime image whose Containerfile `FROM`s the base runtime image and adds
extra scaffolding/sources.

## Notes / caveats

- `hi/go` is a minimal image (no sed/awk), so the scaffold logic is itself a
  compiled Go binary — compiled during the runtime image build.
- Generated files are written to the source root (`go.mod`, `main.go`,
  `.gitignore`, `.kalfda/`) so the plain Go toolchain works for local dev;
  the scaffold manages a `.gitignore` so nothing generated is committed.
- `kalf refresh` runs the runtime image with a volume mount, so local dev and
  CI builds use byte-identical scaffolding logic.
