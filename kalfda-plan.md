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

The platform has four planes, each independently usable and extensible:

* **Build** - runtimes, materialization, Tekton builds (the core of this document; PoC: materialization-poc/)
* **Git** - provisioning of function repositories (PoC: git-poc/, the `git.kalfda.org` API group)
* **Serving & event delivery** - running functions, scaling them (including to zero), delivering events to them (KEDA, Triggers - see "Serving and event delivery" below)
* **Credentials & policy** - who may consume what (the `Credential` CR seam; the admin tooling that creates IAM roles / Kafka users on top of it is out of scope)


(out of scope for now:

* a discovery service for event sources - actually listing the specific SQS queues / kafka topics that are available for the user's functions;
* admin management tooling that assigns permissions - e.g. managing IAM Roles for Service Accounts (SQS IAM policies and roles with OIDC trust policies, creating the k8s service account) for AWS, or managing Apache Strimzi KafkaTopics and users/roles for in-cluster Kafka. The `Credential` CR (see "Credentials and policy" below) is the seam where such tooling will plug in.)



Scenario:

A developer wants to implement a function (running on an in-house openshift cluster) that processes files stored in an AWS s3 bucket (using an SQS queue)

(we'll assume that the user has ~/.kube/config towards an openshift cluster, context set on their namespace, and that an admin has created a `Credential` CR named `sqs-foo-processor` (kind `aws-irsa`) permitting access to the SQS queue - see "Credentials and policy" below)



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
$ oc get eventtypes.kalfda.org
TYPE                            COMMON TRIGGERS
com.amazonaws.s3.ObjectCreated  sqs
com.amazonaws.s3.ObjectDeleted  sqs
...
com.acme.OrderCreated           http,sqs
com.acme.OrderShipped           http,sqs
...

$ oc get triggerkinds.kalfda.org
KIND       MODE     ADAPTER               CREDENTIAL KINDS
http       http     -                     -
sqs        queue    kalfda-sqs-adapter    aws-irsa
kafka      queue    kalfda-kafka-adapter  strimzi-user,sasl-plain
```

EventType is a cluster-scoped CRD describing a *named payload contract*:
the event schema and how it maps onto a type-safe handler argument in each
language (`com.acme.OrderCreated` -> a Go struct / a Java record, handler
stub `onOrderCreated`). The naming follows CloudEvents on purpose: an
EventType value *is* a CloudEvents `type` value, and dispatch happens on
the CloudEvents type (`Ce-Type` header routing, as the PoC does).
`commonTriggers` is only a UX default for `kalf create` inference - in
principle any eventtype can arrive over any trigger kind.

TriggerKind (also cluster-scoped) describes the *delivery contract*: how
events of any eventtype are carried to a function (see "Serving and event
delivery" below).

(Naming note: earlier revisions also registered `http` and `cloudevents`
as eventtypes. They are not eventtypes - they say nothing about the
payload - but *handler interfaces*: the shape of what is handed to user
code. The interface is a separate, per-function axis declared in
kalf.yaml (not a registry entry):

* `typed` (default): one type-safe handler per eventtype
  (`OrderCreated onOrderCreated(OrderCreated)`);
* `cloudevents`: a generic CloudEvent in, CloudEvent out
  (`CloudEvent foo(CloudEvent)`) - since the CloudEvents envelope is
  transport-neutral, this interface works over *any* trigger kind;
* `http`: the raw HTTP exchange (`Response foo(Request)`) - only
  meaningful with the http trigger kind.

Named eventtypes are delivered in a CloudEvents envelope with `type:`
set to the eventtype name, so `typed` and `cloudevents` compose
naturally. Interfaces are implemented by runtimes - a small closed set
to start with; a CRD can be introduced later if custom interfaces are
ever needed. Note that "http" still appears on both sides of the
interface / trigger-kind divide, and the two roles are orthogonal: as a
*trigger kind* it is a transport (how events arrive); as an *interface*
it is a handler shape (what user code sees).)

Which runtimes can *parse* which eventtypes - and which handler
interfaces they implement - is a per-runtime support matrix declared in
the Runtime CR (see below). If a runtime does not support a requested
eventtype, the generic fallback is the `cloudevents` interface (the
generic CloudEvent passed to
the function).

The Runtime CR specifies the image (or images), and the instructions (Containerfile?) required to materialize and build a function. Usually it will be a single image, but can be multiple, e.g.

Using registry.access.redhat.com/hi/go:latest for building the go sources, some vendor.com/kalfda-go-runtime image that contains the materialization logic (perhaps in source form, relying on the registry.access.redhat.com/hi/go:latest to build it), and then a registry.access.redhat.com/hi/core-runtime:latest to use as the final runtime image (into which a built binary is copied)

A custom runtime may extend the process to also add custom source modules, libraries or binaries.

Here, the vendor provides the handler interfaces and the core eventtype
templates in the core "vendor-go" runtime, and the AWS event-type
templates and glue in a "vendor-go-aws" runtime (there may perhaps be a mechanism for runtimes to
"extend" another runtime (inheriting their images, and just hooking up an
additional image containing additional sources and extending the original
materialization logic)

The company also maintains its own extension image "acme-go", providing the acme event-type templates and glue and perhaps includes additional libraries (e.g. which perhaps provides APIs to some internal acme services), which is built on top of vendor-go-aws (and thus also supports everything that the base runtime supports.

The Runtime CR declares, alongside its image inputs and Containerfile, three
support lists: `eventTypes` (which payload contracts it can parse /
materialize typed handlers for), `interfaces` (which handler interfaces
it implements: `typed`, `cloudevents`, `http`), and `triggers` (which
delivery modes it implements *natively* - e.g. `sqs: native` vs
`kafka: adapter` - a "native" claim being a passed conformance-suite
version, see "Adapters" and "The mode conformance suite" below); plus
the kalf.yaml schema versions it understands (see the authority rule).
A runtime can be great at parsing S3 events without implementing
any SQS consumer glue - the adapter fills that gap.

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
  repository:
    repositoryClaimRef:
      name: foo_processor
---
apiVersion: kalfda.org/v1alpha1
kind: Trigger
metadata:
  name: foo_processor
  namespace: foobar
spec:
  functionRef: foo_processor
  triggerKind: sqs
  source:
    ref: https://sqs.us-east-1.amazonaws.com/123456789012/foo_processor
  credentialRef:
    name: sqs-foo-processor
EOF
```

Which instructs the operator to setup a git repository (may eventually
support various backends; note the separate `git.kalfda.org` API group -
git provisioning is an independent operator, PoC'd separately in git-poc/), perhaps there may be a SourceRepositoryClaimConfiguration or something that would allow users to upload their own gpg public key in advance for all their future repository claims, so the provisioned repositories can be pulled by their key.)

Once provisioned, the Function status gets updated with the repository claim reference, so the user can see the git clone URL in the Function.

A Function CR can also be created with an existing git repository 
```
  repository:
    url: ...
    authSecretRef:
      name: ...
``` 

Note what the Function spec does *not* contain: no runtime, no handler
interface, no eventtypes, no template configuration, not even a
create-time "seed". That lives in
kalf.yaml, in the repository - see the authority rule below. There are
two ways a new function comes into existence:

* the local flow: `kalf create` writes kalf.yaml + handler stub, the user
  pushes to a (claimed) repository, and a Function CR pointing at the
  repository is applied (as above);
* the console/one-click flow: a `FunctionRequest` CR (see "Function
  lifecycle") does all of it server-side.

The materialization and building process:

The core principle is that the committed source code of a function never contains any explicit versions (no go.mods, pom.xmls ...) and no boilerplate code (e.g. the http server bits). The source code contains a kalf.yaml, which is the *single source of truth* for everything that affects materialization: the runtime reference, the handler interface, and the list of eventtypes (the template configuration).

Authority rule: kalf.yaml is authoritative *because it travels with the code that is actually built* - there is no second copy to disagree with. The operator reads kalf.yaml from the repository and reflects it into the Function CR status (observed runtime, observed interface, observed eventtypes, observed source revision), Flux-style. Changing the runtime, interface or eventtypes means editing kalf.yaml and pushing; the platform follows the repo. Per-build and per-deployment overrides (if ever needed) belong to FunctionBuild and FunctionDeployment respectively - never to the Function CR. Everything that must not trigger a rebuild (concrete source binding, delivery options, credentials) lives in the Trigger, outside the repo entirely.

kalf.yaml is parsed by three consumers that version independently of each
other - the operator, the runtime's `/bin/materialize`, and the `kalf`
CLI - so the file carries an `apiVersion` (e.g.
`kalfda.org/function/v1alpha1`), written by `/bin/create`, with skew
handling following the established pattern (the fragment schema): every
consumer validates the declared version against what it supports and
hard-fails on a *newer* version it does not understand ("this function
requires tooling that understands function/v1beta1") - never best-effort
parsing of a schema it half-knows. Unknown fields within a *supported*
version are ignored (additive evolution must not break old consumers). A
runtime declares which kalf.yaml schema versions it supports, alongside
its other support lists (see the toolkit contract below); an old runtime
composed with a function declaring a newer schema is a visible
`BuildFailing`-style error, not a silent mis-materialization. (Same
reasoning as the CRDs' own `apiVersion` - the most authoritative file in
the system should not be the only artifact without one.)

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
(`--eventtype` is repeatable, once per handled eventtype; `--interface`
selects typed/cloudevents/http, defaulting to `typed`.)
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
onto what the Runtime and FunctionBuild CRs would eventually carry.)

A runtime's *toolkit image* is an image with a small contract: a set of
well-known entry points (and self-describing metadata), built on top of a
language toolchain image (e.g. `registry.access.redhat.com/hi/go:latest`):

* `/bin/create`  - initialize a new function directory: writes the initial
  *user-owned* files (`kalf.yaml` - recording its `apiVersion`, the
  runtime, the handler interface and the eventtype list - and one handler
  stub per eventtype, from runtime-owned templates). It must refuse to
  overwrite existing user files, and it
  deliberately does NOT materialize - materialization happens at build
  time (or via `kalf materialize`). This is what `kalf create` invokes.
* `/bin/materialize` - expects an existing function source tree
  (with `kalf.yaml`), and (re)generates all boilerplate: the language
  dependency manifest (`go.mod` / `pom.xml` - the *only* place versions
  exist), the `main()`/server wiring, event-type dispatch, and the managed
  framework library sources. It must be idempotent, may only ever write
  *runtime-owned* files (generated files are kept clearly separated, e.g.
  under `.kalfda/` and/or gitignored, so nothing generated is ever
  committed), and must *prune* stale runtime-owned files - paths generated
  by an older runtime version but no longer generated now - before
  regenerating (otherwise such files survive `COPY . /src/` and leak into
  builds; the same pruning applies when `kalf materialize` exports `/src`
  back over a checkout, and the build context must exclude generated paths
  via a runtime-provided ignore list). Pruning (and export safety, below)
  requires the runtime to declare its file set: `/bin/materialize` must
  write a *manifest* of runtime-owned paths (e.g. `.kalfda/manifest`, an
  internal, never-committed file) on every run, and prune exactly the
  previous manifest's entries before regenerating - that is how it knows
  what an older runtime version generated. This is what `kalf materialize`
  invokes (via the `src` build target - see below), so local dev and CI builds use byte-identical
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

Runtime extensions (e.g. `acme-go` extending `vendor-go-aws`) inherit the
parent runtime's image list, adding or overriding entries *by name*.
Containerfile inheritance is deliberately *not* text-level composition:
an extension carries a full Containerfile that re-states the parent's
stages (as in the PoC) - duplication, but explicit and reviewable.
Platform tooling will lint extensions against their declared base runtime
(image-input compatibility, the `src`-stage contract, fragment schema) and
flag drift when the base's Containerfile changes. If the duplication
proves painful in practice, a declarative Containerfile-composition
mechanism (named insertion points in the base) is the planned evolution -
but it is not needed for the MVP.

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
* fragments declare their schema `apiVersion`; the resolver validates it
  against the base runtime's supported fragment schema version and
  hard-fails on skew, so an old extension image composed with a new base
  runtime is a visible error, not a silent mis-merge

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
  git repository when seeding it via a `FunctionRequest` -
  nothing generated is ever committed, the tree is always re-materialized
  afterwards (via `kalf materialize` or a build).
* `kalf build` = a full build of the same Containerfile (default/final
  target), with the same ARG resolution.

Export safety: what `kalf materialize` may touch
-----------------------------------------------

Exporting the materialized `/src` back over a live checkout is the one
step of local development that can destroy user work, so it gets explicit
invariants. The rule is that export safety is *tooling's* problem, not the
runtime's: runtime images are someone else's code and cannot be trusted
to be careful with a developer's working tree - the guards live in `kalf`
(and, on-cluster, don't apply at all, since builds materialize into a
fresh build workspace, never over a checkout).

* **Touch only what the manifest owns.** The export copies back only the
  paths listed in the runtime-owned manifest (see `/bin/materialize`
  above), plus deletions of stale manifest entries. It never copies the
  whole `/src` tree blindly: a whole-tree copy would resurrect user-deleted
  files and overwrite anything else the runtime happened to leave in
  `/src`.
* **Refuse to clobber modified files.** If a path in the manifest has
  local modifications relative to the last export (or is untracked and not
  in the manifest), `kalf` refuses and reports the conflict, requiring
  `--force` to proceed. Generated files are readable for IDE support but
  not user-editable; an attempted overwrite of a user-modified generated
  file is a loud error, never a silent regeneration.
* **Snapshot before the first write.** Before overwriting or pruning
  anything, `kalf` snapshots the affected paths (a local tarball, or a
  `git stash` of the generated-and-ignored set) so a mistake is
  recoverable. The snapshot is kept for the last N materializations.
* **Help, don't surprise, on dirty trees.** `kalf materialize` works on a
dirty tree (user code is never touched), but the dirty state of any
manifest-owned path triggers the refusal above.

Two supporting conventions make the ownership visible rather than
implicit:

* every generated file carries a header comment (`Code generated by
  <runtime>. DO NOT EDIT.` - as the PoC's templates already do), so the
  contract is legible in any editor, with or without tooling;
* the manifest is a stable, documented format, so an IDE extension (a
  natural later addition) can mark runtime-owned files read-only, show
  diffs of what the next `kalf materialize` would change, and otherwise
  guard the generated set before the CLI ever has to refuse.

The local CLI (`kalf`) stays a thin wrapper around podman:

```
kalf create --runtime acme-go --eventtype com.amazonaws.s3.ObjectCreated foo_processor
              # (--eventtype repeatable, --interface typed|cloudevents|http)
kalf materialize # podman build --target src of the runtime's
                # Containerfile + export of /src into the checkout
                # (manifest-guarded - see "Export safety" above)
kalf build      # podman build of the runtime's Containerfile (ARGs
                # resolved from the Runtime CR fetched via the
                # kubeconfig, or its local runtime cache)
```

On the cluster, the same contract maps onto the CRs: the Runtime CR
specifies the named image inputs and the Containerfile; kalf.yaml (in the
function repository) specifies the runtime and template configuration -
never any image versions; each FunctionBuild records the resolved inputs
it actually used.

Building function images on the cluster (Tekton)
--------------------------------------------------

On-cluster builds are implemented with Tekton (the OpenShift Pipelines
operator), driven entirely by the kalfda operator. The user never touches
Tekton resources directly.

The operator ships one cluster-installed Pipeline and its Tasks
(`git-clone`, a buildah task building the runtime's Containerfile, a push
task). For each FunctionBuild, the operator emits a PipelineRun.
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
  immutable tag (e.g. `:<git-sha>` or `:<pipeline-run-name>`); there is no
  floating tag - FunctionDeployments reference builds by digest, and old
  tags are reclaimed by FunctionBuild garbage collection (see "Function
  lifecycle"). The push step reports the resulting image digest as a
  Tekton result.
* The operator watches the PipelineRun and copies the results into the
  FunctionBuild CR status. Users get logs and status for free via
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

* Each FunctionBuild CR records the digests actually used for that build
  (operator-written build provenance - never user input):

```
FunctionBuild/foo_processor-8f2ab status:
  functionRef: foo_processor
  sourceRevision:
    sha: abc123...
    kalf:                       # kalf.yaml as observed at build time
      runtime: acme-java
      interface: typed
      eventtypes:
        - com.acme.OrderCreated
  image: image-registry.openshift-image-registry.svc:5000/foobar/foo_processor@sha256:789...
  inputs:
    base: sha256:abc...
    toolkit: sha256:111...
    lib_messaging: sha256:def...
    lib_persistence: sha256:456...
  pipelineRun: foo_processor-8f2ab
```

* Reconcile rule: **rebuild iff `Runtime.status.resolvedImages` differs
  from the inputs of the Function's latest successful build on that
  source revision**
  (or the source revision changed). This is the CVE/mass-rebuild story:
  when any single input image of a runtime is updated (e.g. the
  `lib_messaging` team ships a patched dependency set, or a new OpenJDK
  base), every Function built on that runtime is automatically identified
  as outdated and a new FunctionBuild is created. During such mass
  rebuilds, Functions surface a `BuildOutdated` condition so users can see
  *why* their function is being rebuilt.
* Failed builds never roll the implicit FunctionDeployment: it stays on
  the Function's latest *successful* build. When a new runtime input
  breaks functions (template drift, schema skew, behavioral
  incompatibility), the failure signal is a distinct `BuildFailing`
  condition on the Function - *outdated* means healthy-but-stale,
  *failing* means the new inputs broke the rebuild - so operators can
  tell a mass rebuild in progress from a mass breakage at a glance.

Bad inputs: rollback and blast-radius control
~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~

A poisoned runtime input (bad base image, broken managed library) is the
scariest operation in the system, so the recovery paths are explicit:

* **Digest pinning in the Runtime CR is the rollback mechanism.** The
  resolver's only job is tag-to-digest resolution; a spec input referenced
  *by digest* passes straight through into `status.resolvedImages`. Pin
  the poisoned input back to its last good digest:

```
# find the last good input set - it is in the FunctionBuilds
oc get functionbuilds -l kalfda.org/function=foo_processor \
   -o jsonpath='{range .items[*]}{.status.inputs}{"\n"}{end}'

# pin the poisoned input back
oc patch runtime acme-go --type merge -p '{"spec":{"inputs":[{"name":"lib_messaging","ref":"registry.acme.example/lib-messaging@sha256:def..."}]}}'
```

  Every function whose latest successful build used exactly that digest
  is instantly *current* - zero rebuilds, deployment untouched,
  `BuildOutdated` clears. Functions that already rebuilt on the bad digest
  get rebuilt *back* (correct, but a second mass rebuild - the same
  pacing/batching applies). No special "rollback mode" exists anywhere:
  the reconcile rule is declarative, so reverting is just setting the
  desired state back.
* **Input history is recorded.** The resolver keeps the last N resolved
  input sets in the Runtime CR status, so "the last good digest" is a
  lookup, not archaeology (the FunctionBuild provenance is the fallback).
* **Rebuild pause.** A `spec.rebuildPolicy: paused` on the Runtime halts
  the fan-out while triaging - otherwise an un-pinned, still-bad input
  keeps re-poisoning the fleet on every resolve.
* **Per-function escape hatch (bridging only).** A FunctionBuild can pin
  input overrides (see its spec) for a function that cannot tolerate the
  new inputs yet. The Function honestly stays `BuildOutdated` - this
  fights the platform's grain and is a bridge, not a policy.
* **Proactive guidance for runtime owners: ship versions as new Runtime
  CRs (or new tags), never mutate a shared runtime's inputs in place.**
  `acme-go:2.1` stays frozen; a patched runtime is a new version, and
  functions migrate via kalf.yaml at their own pace - the digest rule
  already isolates them, and rollback becomes a GitOps-level revert of
  the Runtime CR change. Pinning is the reactive path; this is the
  preventive one.
* The FunctionDeployment references the built image by *digest*, so the
  FunctionBuild CR doubles as a provenance record: one can always tell
  which exact input images a running function was built from.

(Digest equality is the pragmatic 80% of provenance; full attestation
(SBOMs, build provenance metadata) can be layered on later without
changing this mechanism.)

Build triggers
~~~~~~~~~~~~~~

* Git push: the in-cluster git server (see git-poc) sends a webhook to a
  Tekton EventListener, creating a FunctionBuild (and its PipelineRun) for
  the affected Function.
* Runtime input change: detected by the resolver controller via the
  digest comparison above; the operator fans out new FunctionBuilds for
  all Functions whose inputs are stale. (This borrows the idea of OpenShift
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
On the serving side: Knative Serving/Eventing (rejected for now - one
substrate, KEDA, covers both http triggers (HTTP add-on via the
supported CMA operator, scale-to-zero) and queue triggers (native
scalers), and Knative Eventing's broker/channel machinery is avoidable
given adapters + Triggers; on OpenShift, Knative is available as the
supported OpenShift Serverless operator and its activator plays the same
cold-start buffering role as the HTTP add-on's interceptor, so the
difference is less "extra components" than "extra object model" - it
remains a possible future swap behind the Trigger->workload seam).

Function lifecycle: Function, FunctionBuild, FunctionDeployment
==============================================================

(Earlier revisions carried runtime/template config on the Function CR,
which forced a "kalf.yaml vs Function CR - who wins?" rule. The fix was
to stop using one CRD for three jobs: the logical function, its builds,
and its deployments.)

**`Function`** - the logical function. Its spec is minimal: just the
repository reference (RepositoryClaim or existing URL). Everything
materialization-related is read from kalf.yaml in the repo and reflected
into Function.status (observed runtime, interface, eventtypes, source
revision) -
Flux-style, single source of truth.

**`FunctionRequest`** - a one-shot, declarative "create this function for
me" request, for flows that have no local checkout (a console plugin's
"create function" button, or `kalf create --remote`):

```
apiVersion: kalfda.org/v1alpha1
kind: FunctionRequest
metadata:
  name: foo_processor
  namespace: foobar
spec:
  seed:
    runtime: acme-go
    interface: typed            # default; see handler interfaces above
    eventtypes:
      - com.amazonaws.s3.ObjectCreated
```

The operator creates the RepositoryClaim, waits for the repository,
seeds it by invoking the runtime's `/bin/create`, and creates the
Function pointing at the claim; status reports the created Function and
the clone URL. After completion the request is an inert record (deleting
it deletes nothing) - the same request/realization split as
RepositoryClaim -> Repository, one level up. The local flow never touches
it: `kalf create` + push + apply a Function works exactly as before.

(`kalf create --remote` is thin sugar over this CR and nothing more: it
renders and `oc apply`s a FunctionRequest with the given
`--runtime`/`--interface`/`--eventtype` flags, then reports the clone URL
from the request's status. It does not build, push or clone anything
itself - everything happens server-side, exactly as for the console
plugin. Both flows produce byte-identical CRs, so the CLI and the
console are guaranteed to converge on the same result.)

**`FunctionBuild`** - an immutable record of one build. Created by the
operator (on push, runtime-input change, manual rebuild annotation) or,
directly by users/CI for candidate builds. The spec is a disjunction of
two flavors:

```
apiVersion: kalfda.org/v1alpha1
kind: FunctionBuild
metadata:
  name: foo_processor-8f2ab
  namespace: foobar
spec:
  functionRef: foo_processor
  source:
    ref: main                  # managed build: branch / PR / tag;
                               # resolved at build time
  # runtime inputs default to the function's (kalf.yaml-declared) runtime;
  # optionally pinned/overridden here for candidate testing
  ---
  # imported build (image built elsewhere - see "Multi-cluster builds
  # and promotion" below): a manifest-only record; no PipelineRun
  image: registry.prod.example/foobar/foo_processor@sha256:789...
  # optional provenance, supplied by the promotion pipeline (best-effort,
  # not operator-guaranteed):
  provenance:
    sourceRevision: abc123...
    inputs: { base: sha256:abc..., toolkit: sha256:111... }
```

For a managed build, the operator emits the PipelineRun and its status
carries the full provenance (source revision, observed kalf.yaml,
resolved input digests, resulting image digest, PipelineRun reference).
For an imported build, the operator's job reduces to verifying
pullability (digest resolution, optionally a verification Task) and
reflecting it into status. This is where CI/CD lands naturally:

* **Branch/PR builds**: a FunctionBuild with `source.ref: feature-x` - no
  deployment implied, image tagged immutably per build.
* **Runtime-input rebuilds**: the operator fans out new FunctionBuilds for
  every function whose latest build has stale inputs (see the rebuild
  rule above).
* **Cross-cluster promotion**: an imported FunctionBuild with a pinned
  `image:` digest - see below.
* **Build history**: `oc get functionbuilds -l kalfda.org/function=...`.

**Registry garbage collection** is managed through FunctionBuild
lifecycle: the operator finalizes FunctionBuilds (deleting the registry
tag) according to policy. The retention rationale is worth stating,
because it is narrower than in a traditional CI system: a FunctionBuild
is essentially the pair *(source revision, resolved input digests)*
plus the PipelineRun that turned it into an image - and that pair is a
*recipe*: a new FunctionBuild pinned to the same source SHA and the same
input digests recreates the artifact. The point of automatic builds is
to track current code and current runtime inputs, so any build that is
not current in that regard is a deletion candidate. The only value old
images hold beyond their recipe is *fast rollback* when current builds
are broken - so retention is exactly a rollback window, nothing more:

* **Always retain** any build whose digest is referenced by a
  FunctionDeployment (cluster-wide, scaled-to-zero deployments included)
  - the existing rule, unchanged.
* **Always retain** the last N successful builds per function (N small,
  e.g. 5-10): "roll back to the previous working build" almost always
  means the one just before the current, not the one from six weeks ago.
* **Everything else** - successful but superseded by newer code or newer
  runtime inputs - is reclaimable after a grace window (keep last M
  days). Gate labels grant *no* special retention: a slow gating
  pipeline that must certify a specific superseded build sets an
  explicit expiring pin on it (`kalfda.org/keep-until: <timestamp>`) when
  it starts, rather than the fleet paying for it.

One caveat to state plainly: rebuild-as-rollback is conceptually
available (same source + same input digests -> the artifact again), but
only byte-reproducible builds yield the *same digest* (Go builds mostly
are, with care; JVM/Maven builds generally are not). So rolling back to
a retained build is instant and digest-stable; rolling back to an
already-GC'd build means a rebuild with a *new* digest - the
FunctionDeployment must be updated to the new digest, and digest
diffing across environments will show a change. Enterprises wanting
stronger guarantees turn the knobs (N, M), not the structure.

The mechanics deserve precision, because
tags and digests are different registry objects:

* The finalizer deletes **tags and the FunctionBuild CR only - never
  manifests** - deliberately: digests may be aliased across builds
  (retried PipelineRuns, reproducible builds) and deleting a manifest
  breaks every reference to it. Manifest/blob reclamation is the
  registry's own unreferenced-GC mechanism, which is safe precisely
  because digests referenced by live FunctionDeployments remain
  referenced.
* The reference check scans **all FunctionDeployments cluster-wide by
  the recorded image digest** (not buildRef name, not namespace-local) -
  a digest-indexed lookup, not a per-cycle scan, since GC at fleet scale
  runs often - and treats a scaled-to-zero deployment as deployed - a
  pruned image under a zero-scale deployment is a delayed outage that
  surfaces as a cold-start pull failure.
* Digest references may outlive FunctionBuild CRs (a deployment whose
  build record aged out); `FunctionDeployment.status` digest records
  are the authoritative "is this image still needed" source.

**Multi-cluster builds and promotion.** Builds and deployments need not
live on the same cluster: an enterprise topology may use a dedicated
build cluster, a stage cluster and a prod cluster - sharing one
registry, or not, with promotion pipelines that may copy images between
registries. The FunctionBuild CR is the seam this hangs on (same CRD,
two flavors - managed and imported, see above). Two registry topologies,
with different rules:

* **Shared registry across clusters**: digest references work unchanged,
  but a build cluster's GC cannot see other clusters'
  FunctionDeployments. Retention policy on the build cluster must
  therefore assume invisible external consumers (conservative
  keep-windows), or builds must be flagged as externally referenced by
  the promotion pipeline.
* **Copy-on-promote (the robust pattern)**: the promotion pipeline copies
  the image into the destination cluster's registry and creates an
  imported FunctionBuild referencing the *local* digest. Each cluster's
  GC is then self-contained - the digest prod depends on lives in prod's
  registry, protected by prod's own reference checks. A straight OCI
copy preserves the manifest digest, so "the same immutable artifact"
  stays literally true; retagging or schema-converting mirrors change
  the digest and are forbidden (or must be recorded as a distinct
  artifact).

Imported builds are also where full attestation (signatures, SBOMs)
becomes necessary rather than nice-to-have - "trust me, this digest is
good" is all the destination cluster has. That stays future work; the
CR shape does not block on it.

**`FunctionDeployment`** - the running workload:

```
apiVersion: kalfda.org/v1alpha1
kind: FunctionDeployment
metadata:
  name: foo_processor
  namespace: foobar
spec:
  functionRef: foo_processor
  buildRef: foo_processor-8f2ab     # explicit promotion (by digest)
  # or: buildSelector:              # gated auto-roll (semantics below)
  #   branch: main
  #   requiresLabels:               # gate labels set by test pipelines
  #     - kalfda.org/gate-test-foo=passed
  #     - kalfda.org/gate-test-bar=passed
  minScale: 0
  # resource overrides, ...
```

This is what makes promotion real: the *same* FunctionBuild digest can be
deployed to a staging namespace, soak-tested, then promoted to production
by creating/updating a FunctionDeployment there - the same immutable
artifact crosses environments, no rebuild, no inter-environment drift.
The same holds across clusters (build cluster -> stage cluster -> prod
cluster): the destination cluster records an imported FunctionBuild
pointing at the digest (see "Multi-cluster builds and promotion").
Blue-green/canary is later expressible as two FunctionDeployments of one
Function with different buildRefs plus a traffic split. It also separates
"what runs" (FunctionDeployment: KEDA objects, the Trigger's wiring
target, replica policy) from "what was built" (FunctionBuild).

The two promotion styles have deliberately different standing:

* `buildRef` is the *promotion mechanism* - an immutable reference to one
  FunctionBuild (and thereby an image digest) - and the pattern every
  environment that matters should use. It is what makes the
  cross-environment immutability story above real, and it is what a
  promotion pipeline (or a human, or a GitOps PR) writes: the platform's
  only job is recording the transition (see the roll log below) and, if
  needed, guarding who may write `buildRef` in a given namespace (plain
  RBAC; the convention is that pipelines write it via server-side apply
  under a dedicated field manager, optionally with a
  `kalfda.org/promotion-reason` annotation for the audit trail).
* `buildSelector` is *gated auto-roll* - a dev/test convenience where the
  deployment auto-rolls to the latest build of the branch that satisfies
  a set of **gate labels**. Independent test pipelines run against builds
  and label them on success (`kalfda.org/gate-test-foo=passed`, ...);
  the selector's `requiresLabels` lists the labels a build must carry to
  be promotable. The gate is therefore explicit and composable, owned by
  the pipelines rather than by the platform - but its semantics are
  pinned down:

  - it only ever selects builds in `Succeeded` state carrying all
    required labels; failed, in-progress or uncertified builds never
    roll; ties are broken deterministically (creation timestamp, then
    name);
  - it only ever rolls *forward*: a gate label being removed from the
    currently-deployed build (a re-run test that failed) never rolls the
    workload back - it surfaces a `GateRevoked` condition on the
    deployment so the uncertified running build is visible, and the next
    certified build rolls when it lands;
  - the resolved FunctionBuild and its image digest are recorded in
    `FunctionDeployment.status`, and every roll is appended to the
    **roll log** (below), so "what is running" is always readable from
    the CR, not reconstructed from history;
  - it can be frozen (`kalfda.org/freeze=true` annotation) without
    deleting the deployment - freezing is the rollback path for
    selector-based deployments, and the thing to do during incident
    triage so a newly-certified build cannot move the workload
    mid-investigation;
  - the roll-forward decision is made by comparing the *recorded* last
    build in status against the current best match - never by
    re-resolving "latest matching" twice within one reconcile.

Gate labels are ordinary FunctionBuild labels, so the trust model is
plain label-write RBAC: whoever may label builds in the namespace may
certify them. If gates are a real security boundary, restrict the
`kalfda.org/gate-*` label namespace to designated service accounts (e.g.
via an admission policy); a CRD-structured certification field with
server-side-apply provenance is a possible later hardening, not MVP.

**The roll log.** Every transition of "what is running" - selector roll,
explicit `buildRef` promotion, phase-1 implicit roll, rollback - is
appended to a capped ring in `FunctionDeployment.status` (e.g. the last
20 entries):

```
status:
  rolls:
    - at: "2025-01-14T10:03:11Z"
      from: { digest: sha256:789..., build: foo_processor-8f2ab }
      to:   { digest: sha256:abc..., build: foo_processor-91c3d }
      via: buildSelector | buildRef | implicit | rollback
      decidedBy: kalfda/promotion-controller
      reason: "gates satisfied: test-foo, test-bar"
```

`via` and `decidedBy` are the incident-triage fields: they distinguish
selector rolls from pipeline promotions from manual rollbacks. For
external `buildRef` writes the operator observes the spec change but not
the writer; `decidedBy` is filled from the server-side-apply field
manager (or the `kalfda.org/promotion-reason` annotation convention).
The ring is capped to keep status bounded - full history lives in the
API server audit log and the FunctionBuild CRs; the ring only answers
"what happened recently, and why".

Note the trap the roll log and the gate design close: "staging was green
on Tuesday" does not by itself mean prod will run what staging ran - a
selector re-resolves as new builds land. Staging-to-prod promotion of
the *same* artifact requires `buildRef`; the selector is for
environments where "recent and certified" is good enough.

Per-build overrides (e.g. a pinned runtime input for testing) belong to
FunctionBuild; per-deployment overrides (resources, minScale) belong to
FunctionDeployment; the Function CR stays override-free - every override
re-opens the two-sources problem.

Phase 1: the operator creates FunctionBuilds and maintains one implicit
FunctionDeployment per Function (latest successful build of the default
branch - the degenerate gate-less selector, recorded in the roll log);
explicit FunctionDeployments, gate labels and user/CI-created candidate
builds come in phase 2, without schema changes.

Serving and event delivery
==========================

(The serving side deliberately reuses the same two principles as the build
side: a strict code/config split, and platform-owned machinery around a
thin runtime-owned contract.)

The handler contract
--------------------

User code is a mode-agnostic `handle(event) -> result` function. Everything
that wraps it - an HTTP server, an SQS consumer loop, a Kafka consumer - is
runtime-owned generated code (materialization output). Each mode's wrapper
must emit the same observability envelope (metrics labels, tracing,
structured log format, graceful shutdown - see "Observability" below),
so cross-cutting concerns stay
uniform across modes and languages even though the transport differs.

Modes
-----

Modes are per-transport, not per-family: `http`, `sqs` and `kafka` are
*separate* modes (SQS visibility-timeout/delete-on-success and Kafka
consumer-group/offset-commit semantics are different logic, not a config
flag). A mode is a triple:

* wrapper code (materializer-generated glue around the handler),
* serving machinery (the KEDA scaler configuration for the mode),
* ack/batch semantics (the mode's delivery contract).

Mode configuration (queue URL, topic, consumer group, batch size, ...) is
read from the environment at runtime: changing which queue a function
consumes, or its delivery options, is a config update and a pod roll -
*never* a rebuild. This is why the concrete source binding never lives in
kalf.yaml or in the build.

Observability
-------------

The observability story is OpenTelemetry, and it deliberately introduces
no new contract of its own - it composes two existing standards with the
platform's code/config split:

* **The operator-runtime contract is the OTel SDK environment-variable
  specification** (versioned by the OTel spec itself, honored natively by
  every language SDK): the operator sets `OTEL_EXPORTER_OTLP_ENDPOINT`,
  `OTEL_EXPORTER_OTLP_PROTOCOL`, sampling policy and propagators on the
  function pod - alongside the mode configuration env vars above. Backend
  or collector changes are a config update and at most a pod roll - never
  a rebuild, same rule as mode config.
* **Runtime-owned wrappers use the OTel SDK directly** - the one place
  where per-language instrumentation is supposed to be written once, by
  the runtime owner. Wrappers must NOT rely on agent auto-injection
  (the OpenTelemetry operator's `Instrumentation` CR), which would
  double-instrument; wrappers set `OTEL_SERVICE_NAME` / resource
  attribute defaults and emit the mode's observability envelope (the
  uniform spans, metrics labels and structured log fields defined in each
  mode's contract, asserted by the mode conformance suite).
* **Collector topology is a platform concern**, mapped onto the
  OpenTelemetry operator's CRDs where an enterprise runs one: a sidecar
  collector on localhost (`:4317`/`:4318`, the SDK defaults) or a
  namespace/cluster gateway selected by the endpoint env var - the same
  configuration-concern-only shape as registry selection. An optional
  `Instrumentation` CR may exist for functions wanting agent-level
  extras; the env-var contract still governs the envelope.

TriggerKind
-----------

Cluster-scoped CRD describing the *delivery contract* - how events of any
eventtype are carried to functions:

```
apiVersion: kalfda.org/v1alpha1
kind: TriggerKind
metadata:
  name: sqs
spec:
  mode: queue
  adapter: kalfda-sqs-adapter:1.2   # fallback when the runtime lacks native mode support
  kedaScaler: aws-sqs-queue
  delivery:
    semantics: at-least-once
    defaultRetry: { maxAttempts: 5, backoff: 30s }
    dlq: <function>-dlq        # naming convention; admin-provisioned for now
  credentialKinds: [aws-irsa]
```

(Naming note: FaaS platforms usually call the per-function *binding* a
"trigger"; the cluster-scoped contract one level up is our addition,
hence TriggerKind. Also note the name collision with Tekton's Triggers
(used for build webhooks above) - different API groups (`kalfda.org` vs
`triggers.tekton.org`), but user-facing docs should always say "kalfda
Trigger" in mixed contexts.)

Trigger
-------

Namespaced, per-function binding - the join point between a function
and a concrete source, carrying its delivery policy:

```
apiVersion: kalfda.org/v1alpha1
kind: Trigger
metadata:
  name: foo_processor
  namespace: foobar
spec:
  functionRef: foo_processor
  triggerKind: sqs
  source:
    ref: https://sqs.us-east-1.amazonaws.com/123456789012/foo_processor
  credentialRef:
    name: sqs-foo-processor
  delivery:
    maxAttempts: 3
```

(There is deliberately no `eventtypes` or `interface` field on the
Trigger: which eventtypes the function handles - and through which
interface - is kalf.yaml's business - the wrapper dispatches on the event
content, as the PoC's `Ce-Type` routing already does. The Trigger is
purely about *where events come from and how they are delivered*.)

Trigger.status records the resolved serving state - the emitted KEDA
object, native vs adapter mode, the resolved credential and the effective
delivery policy - the serving-side provenance that mirrors the
FunctionBuild CR on the build side.

Phase 1 allows one Trigger per function (one function handles multiple
*eventtypes* by dispatching inside the wrapper - the dispatch machinery
is already shaped for it: Funqy's multi-`@Funq` classes, the Go
runtime's type-keyed dispatch table); the CRD shape leaves room for
many-to-many (shared sources, competing consumers) without a schema
break.

Adapters
--------

When the selected runtime does not implement a mode natively, the operator
deploys the function with the plain `http` wrapper plus a platform-owned
*adapter* sidecar for the transport (one generic image per transport,
written once by the vendor, identical across all runtimes and languages):
it polls the source (with the function pod's credentials), POSTs each
event to the function container on localhost:8080, and acks on 2xx (e.g.
deletes the SQS message once the function responded successfully).

* Adapters are the *reference implementation* of each mode's contract;
  "native support for mode X" means "passes the mode-X conformance suite"
  (payload schema at the handler, ack-on-2xx, redelivery policy, batch
  size, deadline) - testable, not aspirational.
* Adapters are phase 1: they give every runtime SQS/Kafka support with
  zero per-runtime work. Native modes (in-process consumer, no localhost
  hop, batch control) are later per-runtime optimizations; the adapter
  remains the universal fallback.
* The adapter image is overridable per TriggerKind, so an enterprise can
  substitute one that enforces internal authz or DLQ conventions - the
  platform's natural policy enforcement point, outside both runtimes and
  function repos.

The mode conformance suite
--------------------------

Each mode's *contract* is specified once, as a per-mode contract document:
the payload shape at the handler, ack semantics, redelivery policy,
batching, deadline behavior, and the observability envelope (metrics
labels, tracing, structured log format) - the TriggerKind CR sketches the
knobs; the contract doc is the prose. The conformance suite is the
contract's executable form, and it is what makes "native support" a
verifiable claim rather than the runtime author's assertion:

* The suite ships *with the reference adapter* (same repo, same release
  cadence) as a versioned container image: it deploys a probe function in
  the mode under test against an emulated source (e.g. an SQS-compatible
  test queue) and asserts every contract item - including the
  observability envelope, which is part of each mode's contract.
* "Native support for mode X" in the Runtime CR means "passes the mode-X
  suite", with the passed suite version recorded alongside the claim
  (skew handled like fragment schema versions: an old claim against a
  newer suite is a visible error, not a silent pass).
* Runtime authors run the suite in their CI against candidate runtimes;
  that is the MVP. Platform-side certification - the operator (or an
  admin tool) running the suite against installed Runtime CRs before
  honoring `native`, falling back to the adapter otherwise - is a later
  hardening step, not MVP.
* Enterprise-substituted adapter images (per TriggerKind) are certified
  against the same suite, so a policy-enforcing adapter provably still
  honors the delivery contract.

Serving machinery: KEDA everywhere
----------------------------------

One autoscaling substrate for all modes; Knative is deliberately not used:

* `http` triggers (which covers all handler interfaces - `http`,
  `cloudevents`, or any named eventtype delivered over http): Deployment
  + an `InterceptorRoute` (routing + request-rate/concurrency scaling
  metric) + a plain core `ScaledObject` with an `external-push` trigger
  pointing at the HTTP add-on's external scaler - scaling to zero. (The
  HTTP add-on is delivered by the supported Custom Metrics Autoscaler
  operator, CMA 2.20+; its older `HTTPScaledObject` API is gone - the
  current API is exactly this InterceptorRoute + ScaledObject pair.)
  Traffic flows route/ingress -> the add-on's interceptor proxy
  (cluster-central, `openshift-keda` namespace) -> the function's
  service; requests are held by the interceptor during cold start.
* `sqs`/`kafka` triggers: Deployment + KEDA ScaledObject (the
  `aws-sqs-queue` / `kafka` scalers), scaling to zero on queue depth /
  consumer lag.

Accepted property (not a bug): with scale-to-zero, the first event after
idle waits for the pod to start - but the honest budget is more than
"~seconds": it is the KEDA scaler poll interval (the *dominant* term -
KEDA's default `pollingInterval` is 30s; the operator tunes it lower on
the ScaledObjects it generates, since functions are the entire point of
the cluster, trading poll load against activation latency across the
fleet), plus image pull (mitigated by design: the build story produces
minimal final-base images), plus runtime init (near-instant for Go,
seconds for JVM - the enterprise Java runtime is a first-class citizen,
so this term is real).

The default is nonetheless `minScale: 0`, deliberately: **queue semantics
make cold start a latency cost, never a correctness cost** - the SQS
message waits in the queue (Kafka lag accumulates) until the consumer
exists, and at-least-once delivery is untouched. Contrast the http mode,
where the interceptor must hold requests in memory during cold start.
Queues are the *safer* place for scale-to-zero, and the platform's
economic pitch ("lots of services don't have to run all the time")
depends on 0 being the fleet-wide default. `minScale: 1` per
FunctionDeployment is the documented escape hatch for latency-sensitive
consumers; KEDA's activation threshold (activate from zero only once N
messages are queued) is a noise-reduction knob for chatty queues.

Platform prerequisites: Tekton (OpenShift Pipelines), the Custom Metrics
Autoscaler operator (KEDA) with its HTTP add-on, and the in-cluster git
server.

The HTTP add-on is the youngest of these dependencies, so its blast
radius is worth naming: only http-trigger *scale-to-zero* depends on it
(queue modes use core, long-supported KEDA scalers), and it sits behind
the Trigger->workload seam - if it proves insufficient, swapping the
http mode's machinery (e.g. for Knative Serving / OpenShift Serverless,
whose scale-to-zero is its most mature feature, but which brings the
whole Serving object model we would mostly ignore) is an
implementation change behind that seam, not a contract change. (Note
that Knative is not free of always-on request-path components either -
its activator plays the same cold-start buffering role as the
interceptor.) A per-cluster choice between the two fits the same
precedent as overridable adapter images per TriggerKind.

Delivery semantics: retry and DLQ
---------------------------------

"Retry policy" is three different things, with three homes:

* transport-native redelivery (an SQS queue's own redrive policy): owned
  by whoever provisions the source;
* adapter/wrapper-level retry (how often the event is (re)delivered to
  the handler, backoff, what counts as failure): defaults on the
  TriggerKind, overridable per Trigger;
* handler-level retries (in-process, around the user's code): part of the
  mode/wrapper contract.

Trigger-level overrides are expressed in semantic terms (`maxAttempts`,
`dlq: true`) - not transport terms - so the same override means the same
thing on SQS and Kafka; the operator projects it onto the right mechanism
for the transport. DLQs follow a platform convention (`<function>-dlq`)
so cleanup and monitoring are uniform; like sources, they are bind-only
for now - created by the admin tooling (via the same Credential/seam),
with platform provisioning a possible later exception to bind-only.

Sources are *bind-only* in phase 1: the platform never creates queues or
topics, it only binds functions to existing ones (the Credential CR below
is the seam for future provisioning tooling).

Credentials and policy
----------------------

Credentials are referenced by name, never inlined, and never flow through
the Function CR, kalf.yaml, or the build:

```
apiVersion: kalfda.org/v1alpha1
kind: Credential
metadata:
  name: sqs-foo-processor
  namespace: foobar          # admin-managed
spec:
  kind: aws-irsa
  roleArn: arn:aws:iam::123456789012:role/foo_processor
  permittedSources:
    - https://sqs.us-east-1.amazonaws.com/123456789012/foo_processor
```

* For IRSA-style identities, the operator's only action is to copy the
  role-ARN annotation onto the function's serviceaccount (nothing is
  stored at all). Secret-based kinds (`sasl-plain`, `mtls`,
  `strimzi-user`, ...) resolve to a mounted Secret instead. Credential
  kinds are extensible, mirroring the fragment-extension model.
* Admission/reconcile check: a Trigger's `credentialRef` is only valid if
  the credential's `permittedSources` covers the requested source ref;
  otherwise the Function surfaces a `SourceUnauthorized` condition. This
  is the "enforcing rules about what can connect to what" requirement,
  and it lives in the operator - not in runtimes or adapters.
* Rotation never rebuilds: IRSA stores nothing; secret-based credentials
  are "update the Secret, roll the pod".

Phased rollout
--------------

1. `http` mode + adapters for `sqs`/`kafka` (no per-runtime work at all),
   Deployment+KEDA serving, bind-only sources.
2. Native modes per runtime (conformance-tested), mode-aware local
   execution via `kalf run`.
3. `file`/Job mode (read event from a path, run as a Kubernetes Job /
   Tekton step) when a concrete large-object / long-running use case
   demands it - deliberately last: least shared machinery, most distinct
   operational story.

Function status conditions (inventory)
--------------------------------------

`BuildOutdated` (input digests stale), `BuildFailing` (rebuild against
current runtime inputs is failing - see "Bad inputs" above),
`SourceUnauthorized` (credential
does not permit the source), `GateRevoked` (a gate label was removed
from the currently-deployed build - see the buildSelector semantics
above), plus Trigger-status conditions for delivery health. (Observed kalf.yaml config is reflected in Function status, not
as a condition - there is nothing to drift against.) Keep this list
curated - conditions are the platform's user-facing contract.

