Kalfda, a Functions-as-a-Service (FaaS) Platform for Kubernetes/OpenShift
=========================================================================

The Problems
============

The Dependency Management Problem
---------------------------------
You want to create a simple micro-service that processes some events (e.g. processing a file that was uploaded to an S3 bucket).
Building such a service on k8s means dealing with:
* managing the base image (rebuild the app when a new base image version is available, fixing some system library or the core language CVEs (golang system libs updates, Java JDK fixes, ...)
* managing the framework dependencies (update go.mod / yarn / pom.xml / ...) when a CVE in those comes.
* when asking an agent to implement a micro-service, without any additional guardrails, it would choose its own frameworks and use libraries that would get the job done, but potentially introduce additional 3rd party dependencies.

If we'd want to let developers manage these services in individual git repos, managing hundreds/thousands of such services means thousands of PRs to update dependencies for any new update.

The HTTP server management/scaling/cross-cutting concerns problem
---------------------------------------------------------
Implementing a micro-service in most languages means creating an HTTP server. While in a simplest case it is a few lines of boiler-plate, implementing authentication or observability, or any other cross-cutting-concern functionality would be difficult to manage across hundreds/thousands of services, esp. across multiple programming languages.

Lots of the micro-services don't have to be running all the time, so ideally the services should be able to scale to 0 and be scaled-up only when the events are there to be processed. When many events come at the same time, the system should be able to scale up the specific service automatically.

Events Driven Architecture
--------------------------
When creating a service whose purpose is to process some kind of events, developers have to care about setting up connections to external systems, configuring credentials and writing the boilerplate of parsing the event formats.

The vision
==========
A system that allows users or their agents to write just the "function" code. A vendor will provide a set of "runtimes", that are images with managed set of dependencies. The system would enable enterprises to build their own runtimes on top of the vendor-provided runtimes, adding their own set of managed libraries.

A system will provide connections to external systems and event sources, managing credentials and enforcing rules about what service can connect to what. A tooling will generate boilerplate for specific types of event-processing functions. This system will be extensible, so an enterprise can manage their own type and event sources.

A registry of available frameworks or event source types will be managed on the openshift cluster via CRDs. 

(out of scope: A discovery service for event sources, (e.g. actually listing specific SQS queues, kafka topics that are available for the user's functions. Some management tools that allows admins to assign permissions (e.g. manage  IAM Roles for Service Accounts (SQS IAM Policies and Roles with OIDC Trust Policies and creating the k8s service account) for AWS, or manage apache strimzi KafkaTopics and users/roles for in-cluster Kafka)


Scenario:

A developer wants to implement a function (running on an in-house openshift cluster) that processes files stored in an AWS s3 bucket (using an SQS queue)

(we'll assume that the user has ~/.kube/config towards an openshift cluster, context set on their namespace, and their namespace has an "sqs-consumer" serviceaccount that is configured with IRSA)



First let's check what function runtimes are available on the cluster
```
$ oc get runtimes.kalfda.org
RUNTIME             LANGUAGE
vendor-go:2.0       go
vendor-java:2.0     java
vendor-go:2.1       go
vendor-go-aws:2.1   go
acme-go             go
...
```

Shows various versions of a vendor-provided runtimes, and a custom enterprise provided runtime (acme). (these Runtimes are cluster-scoped CRDs on the cluster)

```
$ oc get eventtypes.kalfda.org -l languages.kalfda.org/go=true
TYPE                            RUNTIMES
http                            vendor-go:2.1,vendor-go:2.0
cloudevents                     vendor-go:2.1,vendor-go:2.0
com.amazonaws.s3.ObjectCreated  acme-go,vendor-go-aws:2.1
com.amazonaws.s3.ObjectDeleted  acme-go,vendor-go-aws:2.1
...
com.acme.OrderCreated           acme-go
com.acme.OrderShipped           acme-go
...
```

(Type (or EventType?) is another cluster-scoped CRD)

Available Event types depend on the language runtime (the language "runtime" or an extension has to provides the event type parsing/conversion. If the actual type is not available, it may be possible to use a generic "http" type (where the http request is passed on to the function, or a "cloudevent", where a generic cloudevent is passed on to the function).

The Runtime CR specifies the image (or images), and the instructions (Containerfile?) required to materialize and build a function. Usually it will be a single image, but can be multiple, e.g.

Using registry.access.redhat.com/hi/go:latest for building the go sources, some vendor.com/kalfda-go-runtime image that contains the materialization logic (perhaps in source form, relying on the registry.access.redhat.com/hi/go:latest to build it), and then a registry.access.redhat.com/hi/core-runtime:latest to use as the final runtime image (into which a built binary is copied)

A custom runtime may extend the process to also add custom source modules, libraries or binaries.

Here, the vendor provides the http and cloudevents in the core "vendor-go" runtime, and the AWS extensions in a "vendor-go-aws" runtime (there may perhaps be a mechanism for runtimes to "extend" another runtime (inheriting their images, and just hooking up an additional image containing additional sources and extending the original materialization logic)

The company also maintains its own extension image "acme-go", providing the acme event-type templates and glue and perhaps includes additional libraries (e.g. which perhaps provides APIs to some internal acme services), which is built on top of vendor-go-aws (and thus also supports everything that the base runtime supports.

The cluster-scoped EventTypes CRs may be configured to not list e.g. acme-go for "http" type for whatever reason, or list both the upstream vendor and the company-internal in a specific order (so that the first one would be used by default)

```
oc apply -f <<EOF
---
apiVersion: git.kalfda.org/v1alpha1
kind: RepositoryClaim
metadata:
  name: foo_processor
  namespace: foobar
---
apiVersion: kalfda.org/v1alpha1
kind: Function
metadata:
  name: foo_processor
  namespace: foobar
spec:
  runtime: acme-go
  template:
    eventtype: com.amazonaws.s3.ObjectCreated
  repository:
    repositoryClaimRef:
      name: foo_processor
EOF
```

Which instructs the operator to setup a git repository (may eventually support various backends), perhaps there may be a SourceRepositoryClaimConfiguration or something that would allow users to upload their own gpg public key in advance for all their future repository claims, so the provisioned repositories can be pulled by their key.)

Once provisioned, the Function status gets updated with the repository claim reference, so the user can see the git clone URL in the Function.

A Function CR can also be created with an existing git repository 
```
  repository:
    url: ...
    authSecretRef:
      name: ...
``` 

The `template` field customizes the function generation (by passing the specified parameters to the runtime's materialization process)

The materialization and building process:

The core principle is that the committed source code of a function never contains any explicit versions (no go.mods, pom.xmls ...) and no boilerplate code (e.g. the http server bits). The source code may contain a kalf.yaml, with the same information as on the Function CR (runtime/template config)

To build the function, the committed source code is always copied on top of the fresh runtime-materialized tree.

To develop the functions locally, a CLI tool `kalf` can be used to materialize the tree locally on a checked-out function source (using the kalf.yaml to know which runtime and template config to use)


```
kalf materialize
```
would use the current kubeconfig to fetch and cache the runtime CR
(to allow offline-usage, the kalf tool may use a local repository of the runtimes configurations. It should be able to do the materialization itself (by invoking the process as described by the Runtime, using its container images)

kalf tool could also be used to create the function from scratch:
```
kalf create --runtime acme-go --eventtype com.amazonaws.s3.ObjectCreated foo_processor
```
Would create kalf.yaml and a file for your function code in the current working directory.

While
```
kalf build
```
would build the function locally.

How the materialization and building really works
----------------------------------------------

(The core of this has been validated as a proof-of-concept using only local
podman and Containerfiles - see materialization-poc/ in this repository. It 
needs no operator, no CRDs and no cluster, and the design below maps 1:1
onto what the Runtime and Function CRs would eventually carry.)

A runtime's *toolkit image* is an image with a small contract: a set of
well-known entry points (and self-describing metadata), built on top of a
language toolchain image (e.g. `registry.access.redhat.com/hi/go:latest`):

* `/bin/create`  - initialize a new function directory: writes the initial
  *user-owned* files (`kalf.yaml` and a handler stub from runtime-owned
  templates). It must refuse to overwrite existing user files, and it
  deliberately does NOT materialize - materialization happens at build
  time (or via `kalf materialize`). This is what `kalf create` invokes.
* `/bin/materialize` - expects an existing function source tree
  (with `kalf.yaml`), and (re)generates all boilerplate: the language
  dependency manifest (`go.mod` / `pom.xml` - the *only* place versions
  exist), the `main()`/server wiring, event-type dispatch, and the managed
  framework library sources. It must be idempotent and may only ever write
  *runtime-owned* files (generated files are kept clearly separated, e.g.
  under `.kalfda/` and/or gitignored, so nothing generated is ever
  committed). This is what `kalf materialize` invokes (via the `src`
  build target - see below), so local dev and CI builds use byte-identical
  materialization logic.
* `/bin/build`   - expects a fully materialized source tree and produces a
  runnable artifact (e.g. `bin/function`).
* `/bin/meta`    - prints the runtime's self-description (its name and
  self-identifying metadata). The set of input images is *not* smuggled
  through the image - it is declared declaratively in the Runtime CR
  (see below), so tooling never has to run the image to learn runtime
  facts.

The important property: all input images (the final base runtime image,
the toolkit image, any managed-library images) are *runtime-owned*
state, exactly like dependency versions. Functions never record them - not
in `kalf.yaml`, not in the Function CR spec. A security update is therefore
always just: rebuild whichever runtime input image changed (which picks up
fresh toolchain/base images and fresh pinned dependencies) and rebuild the
functions. No function repository ever needs to change.

Building a function is done from a single multi-stage Containerfile
provided by the Runtime (the build never depends on function-specific
build instructions). A runtime is not necessarily a single image - it is a *graph
of named input images* plus the Containerfile that composes them. The
Runtime CR declares the list of named image inputs; the Containerfile
references them by name (one `ARG` per input). Roles like "toolkit" or
"final base" are conventions of the runtime's Containerfile, not enforced
by the platform.

A simple runtime (single image doing materialize+build, plus a minimal final
base):

```
ARG toolkit      # e.g. vendor.com/kalfda-go-runtime
ARG base         # e.g. registry.access.redhat.com/hi/core-runtime

FROM ${toolkit} AS src            # 1. fresh materialization always applied
COPY . /src/                      #    on top of the committed (boilerplate-
RUN /bin/materialize /src         #    free) function sources

FROM ${toolkit} AS build          # 2. compile with the runtime's build
COPY --from=src /src /src         #    logic
RUN /bin/build /src

FROM ${base}                       # 3. only the artifact goes into the
COPY --from=build /src/bin/function /bin/function   # minimal managed base
EXPOSE 8080
USER 1001
ENTRYPOINT ["/bin/function"]
```

A composite runtime - e.g. an enterprise Java runtime built on a vendor
OpenJDK base, with independently-versioned managed libraries, each
contributing dependency fragments that the materialization merges into the
generated (runtime-owned) root `pom.xml`:

```
ARG base            # e.g. registry.access.redhat.com/ubi9/openjdk-21
ARG toolkit         # vendor.example/kalfda-java-runtime:2.1
ARG lib_messaging   # registry.acme.example/lib-messaging:1.4
ARG lib_persistence # registry.acme.example/lib-persistence:2.0

FROM ${lib_messaging} AS lib_messaging
FROM ${lib_persistence} AS lib_persistence

FROM ${toolkit} AS src
COPY . /src/
# Managed library inputs are materialized into the source tree *before*
# /bin/materialize runs, so it can merge their dependency fragments
# into the generated pom.xml - and so the "src" target (below) yields
# a complete, IDE-ready tree.
COPY --from=lib_messaging /opt/lib /src/.kalfda/managed/messaging
COPY --from=lib_persistence /opt/lib /src/.kalfda/managed/persistence
RUN /bin/materialize /src

FROM ${toolkit} AS build
COPY --from=src /src /src
RUN /bin/build /src

FROM ${base}
COPY --from=build /src/target/quarkus-app /app
EXPOSE 8080
USER 185
ENTRYPOINT ["java", "-jar", "/app/quarkus-run.jar"]
```

Each library team bumps their own image on their own cadence; the
runtime's Containerfile defines *how* the inputs compose, but not *when*.
Image inputs are referenced by *name*, never by position, so the
Containerfile stays stable when inputs are added or removed, and so
extension runtimes can inherit image lists cleanly (see below). Input
names must be valid ARG identifiers (e.g. `lib_messaging`, not
`lib-messaging` - Containerfile ARG names cannot contain hyphens).

This guarantees consistency: materialization is a necessary part of every
build (a function is *never* built from its committed sources alone, but
always from fresh-materialized-tree-on-top-of-sources), and the build
steps are fully determined by the current runtime inputs.

Runtime extensions (e.g. `acme-go` extending `vendor-go-aws`) simply
inherit the parent runtime's image list (adding or overriding entries *by
name*) and its Containerfile, layering additional materialization logic
and/or managed sources on top of the parent's - the same name-based
inheritance semantics as the materialization itself.

The extension model: fragments vs. runtime extensions
-----------------------------------------------------

(Validated in the PoC: `runtimes/quarkus-maven` + the
`runtimes/quarkus-maven-aws` fragment extension - see materialization-poc/.)

Enterprise extensions come in two kinds, and the distinction matters:

**Fragment extensions (data).** An extension that only adds managed
libraries (BOMs, dependencies, properties, configuration fragments,
event-type templates) ships a *declarative fragment* inside its image -
never a script. The base runtime defines a versioned fragment schema and
owns the merge logic in its `/bin/materialize`. Example: an aws extension of
a Quarkus/Funqy runtime ships:

```
/opt/kalfda/fragment.yaml      # in the aws extension image

apiVersion: kalfda.org/dependencies/v1alpha1
boms:          # -> merged into the generated <dependencyManagement>
  - io.quarkiverse.amazonservices:quarkus-amazon-services-bom:3.3.3
dependencies:  # -> merged into the generated <dependencies>
              #    (versions managed by the imported BOMs)
  - io.quarkiverse.amazonservices:quarkus-amazon-s3
```

The extension's Runtime CR composes it with the base runtime's toolkit
image (reused unchanged), materializing the fragment into
`.kalfda/managed/aws_lib/` in the Containerfile's `src` stage. The *base*
runtime's `/bin/materialize` then merges every materialized fragment into
the generated `pom.xml`, with centralized, deterministic semantics:

* entries ordered by `groupId:artifactId` across all fragments
* deduplicated by `groupId:artifactId`
* the same coordinate with different versions in different fragments is
  a *hard error* - never silent last-writer-wins

Version pinning stays where it belongs: the Quarkus platform version is
pinned by the base runtime's toolkit image, the AWS BOM version by the
aws extension image, and neither ever appears in a function repository.

Why fragments rather than per-extension grafting scripts: with N
extensions editing the same generated `pom.xml`, script composition order
becomes an emergent, untestable property; idempotency of "fresh materialization
on top of sources" cannot be guaranteed; and every extension would be
able to execute arbitrary code inside every function build. The rule:
**extensions are data; runtimes are code.**

**Runtime extensions (code).** When an extension genuinely needs new
materialization *behavior* (not just new dependencies) - e.g. generating
event-source glue for SQS - it derives a new toolkit image `FROM` the
base runtime's, inheriting its entry points, templates and fragment
merge logic. Runtime-extension authorship is reserved for runtime owners
(the vendor / the enterprise platform team); ordinary library teams ship
fragment extensions only.

A useful forcing function for the boundary: if two extensions' needs
cannot be expressed as fragments, the fix is to grow the base runtime's
fragment schema (a base-runtime version bump - which the digest-based
rebuild fan-out handles automatically), not to let extensions run code.

The Quarkus/Funqy runtime in the PoC also illustrates how little a
function repo then contains: `kalf.yaml` plus a single Funqy class
(`src/main/java/function/Function.java`, one `@Funq` method per event
type - the method generated by `/bin/create` from the eventtype, e.g.
`com.acme.OrderCreated` -> `onOrderCreated`). Materialization generates
the `pom.xml` (Quarkus BOM + funqy + merged extension fragments),
`application.properties`, `.gitignore`; `/bin/build` runs `mvn package`;
the final stage copies `target/quarkus-app/` into
`ubi9/openjdk-21-runtime` with `java -jar quarkus-run.jar`.

Local development: the `src` target
----------------------------------

(The PoC initially ran `/bin/materialize` with a volume mount for `kalf
materialize` - but that breaks for composite runtimes: the managed library
inputs only exist as separate images, reachable solely via multi-stage
`COPY --from` during a build, so a bare `/bin/materialize` run could neither
materialize them into the tree nor merge them into the generated
dependency manifest. The local tree would be incomplete for IDEs. This
has been fixed in the PoC - see materialization-poc/ - via the mechanism
below.)

There is exactly one convention beyond "the Runtime brings a
Containerfile": every runtime's Containerfile must expose a targetable
stage named `src` that ends with the fully-materialized source tree at
`/src` - with all managed inputs already materialized (see the composite
example above: the `COPY --from` of library inputs happens *inside* the
`src` stage, before `/bin/materialize` runs).

With that, local development needs no separate code path:

* `kalf materialize` = `podman build --target src` (build context = the
  function checkout, one `--build-arg` per named image input, resolved
  from the Runtime CR / local runtime cache), then export the resulting
  `/src` back over the checkout (`podman create` + `podman cp`). The
  developer's IDE gets the complete tree: user code, generated
  boilerplate, and all managed library sources under `.kalfda/managed/`.
  Because it literally runs the same Containerfile stages the on-cluster
  build runs, local and cluster materialization are byte-identical *by
  construction* - for any composite runtime, without the runtime author
  writing any local-dev-specific logic.
* `kalf create` = run `/bin/create`, which writes *only* the
  git-committable user-owned files: `kalf.yaml` - recording the selected
  runtime name, passed explicitly since composite runtimes share a
  toolkit image - and a handler stub. It deliberately does NOT materialize:
  this is exactly the file set the operator pushes to a newly provisioned
  git repository when a Function CR (with a RepositoryClaim) is created -
  nothing generated is ever committed, the tree is always re-materialized
  afterwards (via `kalf materialize` or a build).
* `kalf build` = a full build of the same Containerfile (default/final
  target), with the same ARG resolution.

The local CLI (`kalf`) stays a thin wrapper around podman:

```
kalf create --runtime acme-go --eventtype com.amazonaws.s3.ObjectCreated foo_processor
kalf materialize # podman build --target src of the runtime's
                # Containerfile + export of /src into the checkout (see
                # "Local development: the `src` target" above)
kalf build      # podman build of the runtime's Containerfile (ARGs
                # resolved from the Runtime CR fetched via the
                # kubeconfig, or its local runtime cache)
```

On the cluster, the same contract maps onto the CRs: the Runtime CR
specifies the named image inputs and the Containerfile; the Function CR
only specifies the runtime reference and the template configuration (e.g.
eventtype) - never any image versions.

Building function images on the cluster (Tekton)
--------------------------------------------------

On-cluster builds are implemented with Tekton (the OpenShift Pipelines
operator), driven entirely by the kalfda operator. The user never touches
Tekton resources directly.

The operator ships one cluster-installed Pipeline and its Tasks
(`git-clone`, a buildah task building the runtime's Containerfile, a push
task). For each build of a Function, the operator emits a PipelineRun.
Since the Containerfile lives in the Runtime CR (not in the function's
git repository), the operator renders it and writes it into the shared
build workspace as an explicit step of the PipelineRun; the buildah task
then builds it with one `--build-arg` per named image input. Per run:

* The Function controller resolves the runtime's named image inputs from
  the Runtime CR, resolves each tag to a *digest* at PipelineRun-creation
  time, and pins the PipelineRun parameters to those digests. Tags (e.g.
  `:latest`, `:2.1`) never float inside the build itself, so each build is
  reproducible and the recorded input digests are guaranteed to match what
  was actually pulled.
* The build runs the exact same Containerfile that `kalf build` uses
  locally (byte-identical materialization/build logic, one `ARG` per named
  image input).
* The push step pushes to the configured registry (see below) with an
  immutable tag (e.g. `:<git-sha>` or `:<pipeline-run-name>`) plus a
  floating tag, and reports the resulting image digest as a Tekton result.
* The operator watches the PipelineRun and copies the results into the
  Function CR status. Users get logs and status for free via
  `oc get pipelinerun -l kalfda.org/function=...`.
* Dependency caches (go module cache, maven `~/.m2`, ...) are shared via
  Tekton workspaces backed by PVCs, so repeated builds are fast.
* Build concurrency is bounded by Tekton's concurrency limits; mass
  rebuilds (see below) are paced/batched by the operator.

Rebuild detection via resolved input digests
~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~

The rebuild condition is fully declarative and needs no event plumbing
(events/webhooks are only an optimization to trigger reconciliation
sooner):

* A small runtime-input resolver controller periodically (or on ImageStream
  tag updates, when inputs are imported as ImageStreams) resolves each
  Runtime's image inputs and records the digests in the Runtime CR status:

```
Runtime/acme-java status:
  resolvedImages:
    - name: base
      ref: registry.access.redhat.com/ubi9/openjdk-21@sha256:abc...
    - name: toolkit
      ref: vendor.example/kalfda-java-runtime@sha256:111...
    - name: lib_messaging
      ref: registry.acme.example/lib-messaging@sha256:def...
    - name: lib_persistence
      ref: registry.acme.example/lib-persistence@sha256:456...
```

* The Function CR status records the digests actually used for the current
  build (operator-written build provenance - never user input):

```
Function/foo_processor status:
  lastBuild:
    runtime: acme-java
    image: image-registry.openshift-image-registry.svc:5000/foobar/foo_processor@sha256:789...
    inputs:
      base: sha256:abc...
      toolkit: sha256:111...
      lib_messaging: sha256:def...
      lib_persistence: sha256:456...
```

* Reconcile rule: **rebuild iff `Runtime.status.resolvedImages` differs
  from `Function.status.lastBuild.inputs`** (or the source revision
  changed). This is the CVE/mass-rebuild story: when any single input
  image of a runtime is updated (e.g. the `lib_messaging` team ships a
  patched dependency set, or a new OpenJDK base), every Function built on
  that runtime is automatically identified as outdated and re-built.
  During such mass rebuilds, Functions surface a `BuildOutdated`
  condition so users can see *why* their function is being rebuilt.
* The function's Deployment references the built image by *digest*, so
  `Function.status.lastBuild` doubles as a provenance record: one can
  always tell which exact input images a running function was built from.

(Digest equality is the pragmatic 80% of provenance; full attestation
(SBOMs, build provenance metadata) can be layered on later without
changing this mechanism.)

Build triggers
~~~~~~~~~~~~~~

* Git push: the in-cluster git server (see git-poc) sends a webhook to a
  Tekton EventListener, creating a PipelineRun for the affected Function.
* Runtime input change: detected by the resolver controller via the
  digest comparison above; the operator fans out new PipelineRuns for all
  Functions whose inputs are stale. (This borrows the idea of OpenShift
  ImageStream triggers, but implemented as explicit, observable
  PipelineRuns.)
* Manual: `oc annotate function/foo_processor kalfda.org/rebuild=true`
  (or a `kalf build --remote` convenience command).

Registry selection
~~~~~~~~~~~~~~~~~~

A small `Registry` config CR (or namespace-level annotation) selects the
push target and a push secret:

* Default: the internal OpenShift image registry
  (`image-registry.openshift-image-registry.svc:5000/<function-ns>/<function>`),
  pushing with a robot/builder service account the operator manages in
  the function's namespace. The registry can be exposed via a route if
  external consumers need to pull. (Caveat: not HA by default.)
* External/hosted registries work with a user-supplied
  `~/.dockerconfigjson` push secret referenced from the Registry CR; the
  build task just gets a different destination and secret. Because the
  build is a plain "buildah build + push", the registry choice stays a
  pure configuration concern - runtimes and functions are unaffected.

Alternatives considered and rejected: OpenShift BuildConfigs/s2i (the
Builds operator including s2i and the docker strategy is deprecated in
recent OCP releases; s2i's output-is-the-builder-image model also conflicts
with our multi-stage minimal-base requirement), Shipwright (an attractive
thin layer over Tekton - a possible future swap behind the
Function->PipelineRun seam, but an avoidable extra dependency for now),
and operator-spawned buildah pods (fine for an MVP, but reinvents status,
logs, retries and concurrency that Tekton provides for free).

