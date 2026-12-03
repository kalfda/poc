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
A system that allows users or their agents to write just the "function" code. A vendor will provide a set of "runtimes", that are images with managed set of dependencies. The system would enable enterprises to ship their own runtimes (toolkit images derived from a vendor runtime) and their own *extensions* - data images adding managed libraries and eventtype templates - which each function composes for itself.

A system will provide connections to external systems and event sources, managing credentials and enforcing rules about what service can connect to what. A tooling will generate boilerplate for specific types of event-processing functions. This system will be extensible, so an enterprise can manage their own type and event sources.

A registry of available runtimes, extensions, eventtypes and invocation modes will be managed on the openshift cluster via CRDs (imported from the images' OCI labels - see "Installing runtimes and extensions").

The platform has four planes, each independently usable and extensible:

* **Build** - runtimes, materialization, Tekton builds (the core of this document; PoC: materialization-poc/, the `build.kalfda.org` API group)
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
$ oc get runtimes.build.kalfda.org
NAME            LANGUAGE   STREAM   DEFAULT
vendor-go-2-0   go         2.0
vendor-go-2-1   go         2.1      true
vendor-java-2-0 java      2.0      true
...

$ oc get extensions.build.kalfda.org
NAME       RUNTIMES               EVENTTYPES
aws-1-0    vendor-go,vendor-java com.amazonaws.s3.*
acme-1-2   vendor-go,vendor-java com.acme.*
...
```

Shows the streams of the vendor-provided runtimes, and Extensions -
the vendor's `aws` extension and the company's own `acme` extension
(both cluster-scoped CRDs on the cluster).

(CR *names* cannot carry the `name:stream` reference syntax - Kubernetes
resource names are DNS subnames, no colons allowed - so **there is one
CR per stream**, named deterministically from the reference with `:`
and `.` mapped to `-`: `vendor-go:2.1` -> the `vendor-go-2-1` CR. The
user-facing `name:stream` syntax is a *reference* syntax, resolved by
the operator and `kalf` to the CR - it is never a CR name. A
`kalfda.org/runtime-name: vendor-go` label groups the streams of one
family for listing and for extension compatibility matching. The
reason for one CR per stream rather than one CR with a `streams[]` map:
everything operational the CR carries - `status.resolvedImages`, input
history, digest pins, `rebuildPolicy: paused` - is per-stream state
(rolling back the poisoned `:2.1` base image must not touch `:2.0`),
and the importer maps image tags to CRs 1:1 (`...go-runtime:2.1` ->
`vendor-go-2-1`). Extensions follow the same scheme: `aws:1.0` -> the
`aws-1-0` CR. The same mangling rule means a runtime family whose name
ends like a stream (`vendor-go-2` with stream `1`) collides with
`vendor-go:2-1` - family names simply must not end in `-{digit}`
suffixes; the importer rejects the ambiguity.)

(Runtime and extension references are `name:stream` - e.g.
`vendor-go:2.1` - where the stream is a floating channel that tracks
patch releases, *not* a pinned version, so "no explicit versions in
function repos" still holds: a function on `vendor-go:2.1` picks up
2.1.x patches automatically, and migrating to `:2.2` is an explicit
kalf.yaml edit at the function owner's pace. A bare name resolves to
the stream whose CR is marked `default: true` - exactly one stream per
family must be. kalf.yaml references runtimes and extensions with
exactly this syntax; the reference resolves to a CR as described above.)

```
$ oc get eventtypes.kalfda.org
TYPE                            COMMON MODES
com.amazonaws.s3.ObjectCreated  sqs
com.amazonaws.s3.ObjectDeleted  sqs
...
com.acme.OrderCreated           http,sqs
com.acme.OrderShipped           http,sqs
...

$ oc get invocationmodes.kalfda.org
NAME       FAMILY   ADAPTER               CREDENTIAL KINDS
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
principle any eventtype can arrive over any invocation mode.

InvocationMode (also cluster-scoped) describes the *invocation
contract*: how a function is invoked - over HTTP, per SQS message, per
Kafka record/batch - whatever the payload (see "Serving and event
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
  transport-neutral, this interface works over *any* invocation mode;
* `http`: the raw HTTP exchange (`Response foo(Request)`) - only
  meaningful with the http invocation mode.

Named eventtypes are delivered in a CloudEvents envelope with `type:`
set to the eventtype name, so `typed` and `cloudevents` compose
naturally. Interfaces are implemented by runtimes - a small closed set
to start with; a CRD can be introduced later if custom interfaces are
ever needed. Note that "http" still appears on both sides of the
interface / invocation-mode divide, and the two roles are orthogonal: as
an *invocation mode* it is how the function is invoked; as an *interface*
it is a handler shape (what user code sees).)

Which runtimes can *parse* which eventtypes - and which handler
interfaces they implement - is a per-runtime support matrix declared in
the Runtime CR, extended per-function by the extensions kalf.yaml selects
(see below). If a runtime (or its composed extensions) does not support a
requested
eventtype, the generic fallback is the `cloudevents` interface (the
generic CloudEvent passed to
the function).

The Runtime CR specifies the images (the toolkit image carrying the
materialization/build logic and the minimal final base image) and the
build Containerfile. Typically it is built on a language toolchain image,
e.g. `registry.access.redhat.com/ubi9/go` for building the sources, some
`vendor.com/kalfda-go-runtime` toolkit image that contains the
materialization logic, and a minimal final base image into which the
built binary is copied.

Extensions are *data images*, not runtimes: an Extension CR points at an
image whose content lives under a well-known root (`/opt/kalfda`) -
typically a dependency fragment and eventtype templates - and declares
which runtimes it is compatible with and which eventtypes it offers
(e.g. the `aws` extension carries the S3 eventtype templates and the AWS
dependency fragments; the `acme` extension carries the acme eventtypes,
libraries and perhaps APIs to internal acme services) - the declaration
itself coming from the extension image's OCI labels, imported into the
CR. Which extensions
a function uses is declared in kalf.yaml - the function, not the
runtime, composes them (two functions on the same runtime can use
different extension sets). There is deliberately no runtime-inheritance
mechanism (`acme-go extending vendor-go` is instead: acme publishes an
Extension; functions on `vendor-go` select it).

The Runtime CR declares, alongside its image inputs and build
Containerfile, three
support lists: `eventTypes` (which payload contracts it can parse /
materialize typed handlers for out of the box - extensions can *add*
more, so a function's effective eventtype support is runtime + kalf.yaml's
extensions, validated at build time), `interfaces` (which handler interfaces
it implements: `typed`, `cloudevents`, `http`), and `modes` (which
invocation modes it implements *natively* - e.g. `sqs: native` vs
`kafka: adapter` - a "native" claim being a passed conformance-suite
version, see "Adapters" and "The mode conformance suite" below); plus
the kalf.yaml and fragment schema versions it understands (see the
authority rule).
None of this is hand-maintained: the CR is an imported projection of the
runtime image's OCI labels (see "Installing runtimes and extensions").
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
apiVersion: build.kalfda.org/v1alpha1
kind: BuildSource
metadata:
  name: foo_processor
  namespace: foobar
spec:
  repository:
    repositoryClaimRef:
      name: foo_processor
    # branch: main               # optional identity branch; unset = the
                                 # repository's observed default branch
---
apiVersion: kalfda.org/v1alpha1
kind: Trigger
metadata:
  name: foo_processor
  namespace: foobar
spec:
  functionRef: foo_processor
  invocationMode: sqs
  source:
    ref: https://sqs.us-east-1.amazonaws.com/123456789012/foo_processor
  credentialRef:
    name: sqs-foo-processor
EOF
```

Which instructs the operator to setup a git repository (may eventually
support various backends; note the separate `git.kalfda.org` API group -
git provisioning is an independent operator, PoC'd separately in git-poc/), perhaps there may be a SourceRepositoryClaimConfiguration or something that would allow users to upload their own gpg public key in advance for all their future repository claims, so the provisioned repositories can be pulled by their key.)

Once provisioned, the BuildSource status gets updated with the repository claim reference (including the Repository's observed `defaultBranch` - the bare repo's HEAD - which the seeded Function's selector builds and tracks - see the Function section: the operator seeds an explicit, user-patchable Function), so the user can see the git clone URL in the BuildSource.

A BuildSource CR can also be created with an existing git repository 
```
  repository:
    url: ...
    authSecretRef:
      name: ...
``` 

Note what the BuildSource spec does *not* contain: no runtime, no
extensions, no handler
interface, no eventtypes, no template configuration, not even a
create-time "seed". That lives in
kalf.yaml, in the repository - see the authority rule below. There are
two ways a new function comes into existence:

* the local flow: `kalf create` writes kalf.yaml + handler stub, the user
  pushes to a (claimed) repository, and a BuildSource CR pointing at the
  repository is applied (as above);
* the console/one-click flow: a `FunctionRequest` CR (see "The function
  lifecycle") does all of it server-side.

The materialization and building process:

The core principle is that the committed source code of a function never contains any explicit versions (no go.mods, pom.xmls ...) and no boilerplate code (e.g. the http server bits). The source code contains a kalf.yaml, which is the *single source of truth* for everything that affects materialization: the runtime reference, the ordered list of extensions, the handler interface, the list of eventtypes (the template configuration), and the function author's own required-config declarations (see "Required configuration" - declarations only, never values).

Authority rule: kalf.yaml is authoritative *because it travels with the code that is actually built* - there is no second copy to disagree with. The operator reads kalf.yaml from the repository and reflects it into the BuildSource CR status (observed runtime, observed extensions, observed interface, observed eventtypes, observed source revision, and the function's effective config contract - see "Required configuration"), Flux-style. Changing the runtime, extensions, interface or eventtypes means editing kalf.yaml and pushing; the platform follows the repo. Per-build and per-deployment overrides (if ever needed) belong to Build and Function respectively - never to the BuildSource CR. Everything that must not trigger a rebuild (concrete source binding, delivery options, credentials) lives in the Trigger, outside the repo entirely.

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
`ConfigurationInvalid`-style error, not a silent mis-materialization. (Same
reasoning as the CRDs' own `apiVersion` - the most authoritative file in
the system should not be the only artifact without one.)

To build the function, the committed source code is copied into the build and the fresh materialization is applied on top of it (the composed Containerfile's `src` stage: `COPY . /src/` then `RUN /bin/materialize /src`) - a function is never built from its committed sources alone.

To develop the functions locally, a CLI tool `kalf` can be used to materialize the tree locally on a checked-out function source (using the kalf.yaml to know which runtime and template config to use)


```
kalf materialize
```
would use the current kubeconfig to fetch and cache the runtime and extension CRs
(to allow offline-usage, the kalf tool may use a local repository of the runtimes and extensions configurations. It should be able to do the materialization itself (by invoking the process as described by the Runtime, using its container images)

kalf tool could also be used to create the function from scratch:
```
kalf create --runtime vendor-go --extension aws --eventtype com.amazonaws.s3.ObjectCreated foo_processor
```
(`--eventtype` is repeatable, once per handled eventtype; `--extension` is
repeatable and ordered; `--interface`
selects typed/cloudevents/http, defaulting to `typed`. The positional
argument names the function *and* the directory created for it,
`./foo_processor` - same shape as the usage synopsis below.)
Would create kalf.yaml and a file for your function code in that directory.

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
onto what the Runtime and Build CRs would eventually carry.)

A runtime's *toolkit image* is an image with a small contract: a set of
well-known entry points, built on top of a
language toolchain image (e.g. `registry.access.redhat.com/hi/go:latest`
- `hi` = Red Hat hardened images, not a typo):

* `/bin/create`  - initialize a new function directory: writes the initial
  *user-owned* files (`kalf.yaml` - recording its `apiVersion`, the
  runtime, the ordered extension list, the handler interface and the
  eventtype list - and one
  handler stub per eventtype, from runtime-owned templates, each with
  its test stub - see "Testing" below). It must refuse to
  overwrite existing user files, and it
  deliberately does NOT materialize - materialization happens at build
  time (or via `kalf materialize`). This is what `kalf create` invokes.

  **Stubs are written once and never rewritten.** A handler stub is
  user-owned code that `/bin/create` writes exactly once, at function
  creation - nothing ever rewrites it afterwards: not materialization
  (runtime-owned files only), not `kalf materialize`'s export
  (manifest-guarded, user files untouchable), not on-cluster seeding.
  The ownership rule is thereby symmetric and complete: *runtime-owned
  files are regenerated on every build; user-owned files are written
  only by `/bin/create`, once.* The consequence is deliberate: a runtime
  upgrading its stub template affects only new functions. Existing
  functions keep compiling because what a stub must satisfy - the
  handler signature - is part of the handler-interface contract
  (`typed`/`cloudevents`/`http`), which is versioned and skew-checked
  like everything else; a runtime wanting an incompatible stub shape is
  a new interface version, and migrating to it is a user-side edit at
  the user's pace. Stubs may go stylistically stale relative to current
  runtime templates - cosmetic by construction, and the alternative
  (platform-owned rewrites of user files) is exactly the two-sources
  problem the authority rule exists to prevent. Corollary: appending an
  eventtype to kalf.yaml does not produce a stub - the user writes the
  new handler themselves (or a future `kalf add-eventtype` runs the same
  once-only, refuse-to-overwrite logic for just that stub); a missing
  handler is a build error naming the eventtype.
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
* `/bin/test`    - expects a fully materialized source tree, runs the
  runtime's managed test runner against the user's tests, exits non-zero
  on failure. Exposed as the `test` stage of the composed Containerfile
  (see "Testing" below).

The important property: all input images (the toolkit image, the final
base image, and the extension images a function composes) are
*platform-owned* state - declared in the Runtime and Extension CRs,
resolved to digests by the platform - exactly like dependency versions.
BuildSources never record them - not in `kalf.yaml` (which names extensions,
never images), not in the BuildSource CR spec. A security update is therefore
always just: rebuild whichever runtime or extension input image changed
(which picks up fresh toolchain/base images and fresh pinned
dependencies) and rebuild the functions. No function repository ever
needs to change.

Building a function is done from a single multi-stage Containerfile that
is *composed at build time from two parts* (the build never depends on
function-specific build instructions):

* a **platform-rendered materialization preamble**, identical for every
  runtime and function: one stage per extension image (copying its
  `/opt/kalfda` content into
  `/src/.kalfda/managed/<order>-<name>/` of the source tree), followed by
  the `src` stage (copy the committed sources on top, then run the
  runtime's `/bin/materialize`). Extensions are data - they never touch a
  Containerfile; the ordering and the copy-root convention are
  platform-owned.
* the **runtime-authored build Containerfile**, concatenated after the
  preamble. Its contract is small: *it may assume a completed `src` stage
  with the fully-materialized tree at `/src`, and defines everything from
  there down* - the build stage(s), the final base image, the artifact
  copy, the entrypoint. This is the part that is genuinely
  language-specific and where runtimes keep full flexibility.

The seam between the two parts ("a `src` stage exists at `/src`;
extension content arrives at `.kalfda/managed/<order>-<name>/`") is a
platform-versioned contract, evolved additively with the same skew
discipline as fragment schemas.

A simple Go runtime's build Containerfile (the whole thing the runtime
author writes):

```
ARG base         # e.g. registry.access.redhat.com/hi/core-runtime

FROM src AS build              # 'src' comes from the platform preamble
RUN /bin/build /src

FROM ${base}                    # only the artifact goes into the
COPY --from=build /src/bin/function /bin/function   # minimal managed base
EXPOSE 8080
USER 1001
ENTRYPOINT ["/bin/function"]
```

An enterprise Java runtime's build Containerfile - built on a vendor
OpenJDK base; its managed libraries are baked into the toolkit image (the
toolkit image *is* the runtime's curated dependency set), and
independently-versioned library teams ship *extensions* that functions
compose via kalf.yaml:

```
ARG base            # e.g. registry.access.redhat.com/ubi9/openjdk-21

FROM src AS build
RUN /bin/build /src

FROM ${base}
COPY --from=build /src/target/quarkus-app /app
EXPOSE 8080
USER 185
ENTRYPOINT ["java", "-jar", "/app/quarkus-run.jar"]
```

And the platform preamble those get concatenated onto, for a function
using two extensions (rendered by the operator / `kalf` from the Runtime
CR, the Extension CRs and kalf.yaml's ordered extension list):

```
ARG toolkit        # from the Runtime CR
ARG ext_aws        # one per extension, named after it, from kalf.yaml's
ARG ext_acme       # ordered list

FROM ${ext_aws} AS ext_aws
FROM ${ext_acme} AS ext_acme

FROM ${toolkit} AS src
COPY . /src/
# Extension inputs are materialized into the source tree *before*
# /bin/materialize runs, so it can merge their dependency fragments
# into the generated pom.xml - and so the "src" target (below) yields
# a complete, IDE-ready tree.
COPY --from=ext_aws /opt/kalfda /src/.kalfda/managed/1-aws
COPY --from=ext_acme /opt/kalfda /src/.kalfda/managed/2-acme
RUN /bin/materialize /src

# ... the runtime's build Containerfile is concatenated here
```

Image inputs are referenced by *name*, never by position (extension
inputs are named after the extension, e.g. `ext_aws`), and input
names must be valid ARG identifiers (e.g. `ext_aws`/`lib_messaging`,
not `lib-messaging` - Containerfile ARG names cannot contain hyphens;
the same rule is why the managed dir is `1-aws`, not `1-aws-lib`).

This guarantees consistency: materialization is a necessary part of every
build (a function is *never* built from its committed sources alone, but
always from fresh-materialized-tree-on-top-of-sources), and the build
steps are fully determined by the current runtime and extension inputs.

There is deliberately **no runtime inheritance mechanism** - neither of
image lists nor of Containerfiles. The earlier design (an `acme-go`
runtime extending `vendor-go-aws`, restating its Containerfile, with
drift linting as the mitigation) is replaced entirely: acme publishes an
`acme` Extension CR; functions on `vendor-go` compose it via kalf.yaml.
The only inheritance that remains is ordinary image inheritance: a
*runtime* extension (see below) derives its toolkit image `FROM` a parent
toolkit.

The extension model: extensions (data) vs. runtime extensions (code)
---------------------------------------------------------------------

(Validated in the PoC: `runtimes/quarkus-maven` + the `extensions/aws`
fragment extension, function-selected via kalf.yaml - see
materialization-poc/.)

**Extensions (data).** An Extension CR points at an image that only adds
managed libraries (BOMs, dependencies, properties, configuration
fragments, event-type templates) - a *declarative fragment* inside its
image, never a script. The base runtime defines a versioned fragment
schema and owns the merge logic in its `/bin/materialize`. Example: an
`aws` extension of a Quarkus/Funqy runtime ships:

```
/opt/kalfda/fragment.yaml      # in the aws extension image

apiVersion: kalfda.org/dependencies/v1alpha1
boms:          # -> merged into the generated <dependencyManagement>
  - io.quarkiverse.amazonservices:quarkus-amazon-services-bom:3.3.3
dependencies:  # -> merged into the generated <dependencies>
              #    (versions managed by the imported BOMs)
  - io.quarkiverse.amazonservices:quarkus-amazon-s3
requiredConfig:  # -> imported into the Extension CR; part of each
               #    function's effective config contract (see
               #    "Required configuration")
  - name: AWS_REGION
    description: AWS region the SDK clients use
```

An Extension is a separate cluster-scoped CRD (not a field of the
Runtime CR), and the *function* selects which extensions it uses, in an
ordered list, in kalf.yaml - two functions on the same runtime can use
different extension sets (smaller dependency surface, faster builds,
less CVE exposure per function). The platform's materialization preamble
copies each selected extension's `/opt/kalfda` content into
`.kalfda/managed/<order>-<name>/` in the `src` stage (see above); the
*base* runtime's `/bin/materialize` then merges every materialized
fragment into the generated `pom.xml`, with centralized, deterministic
semantics:

* entries ordered by `groupId:artifactId` across all fragments
* deduplicated by `groupId:artifactId`
* the same coordinate with different versions in different fragments is
  a *hard error* - never silent last-writer-wins
* fragments declare their schema `apiVersion`; it is validated against
  the base runtime's supported fragment schema version and hard-fails on
  skew, so an old extension image composed with a new base runtime is a
  visible error, not a silent mis-merge
* the kalf.yaml extension list is ordered; ordering only matters for
  same-path content collisions (e.g. two extensions shipping a template
  for the same eventtype - explicit last-wins, documented), never for
  the fragment merge itself

Compatibility is declared on the Extension CR and validated at build
time (a `ConfigurationInvalid` condition with a clear message -
"extension `aws` does not
support runtime `vendor-go`" - rather than a silent mis-materialization):
an Extension lists the runtimes it is compatible with, and the eventtypes
it offers. The `runtimes` entries use the standard reference syntax: a
bare family name (`vendor-go`) matches every stream of the family,
`vendor-go:2.1` matches that stream's CR only - so an extension can be
`vendor-go:2.1`-only when a stream genuinely diverges, without a new
mechanism. Anything finer-grained than stream granularity is not the
compatibility list's business but the fragment schema's (skew check,
as below) - the lists answer "can these be composed at all", the schema
version answers "do the fragments actually merge". The
effective eventtype support of a function is thus runtime + kalf.yaml's
extensions; an eventtype whose template is found in neither is a hard
error that names the extension that would provide it.

Version pinning stays where it belongs: the Quarkus platform version is
pinned by the base runtime's toolkit image, the AWS BOM version by the
`aws` extension image, and neither ever appears in a function repository
(kalf.yaml names extensions, never images or versions - extension images
resolve to digests like runtime inputs, see the rebuild rule below).

Why fragments rather than per-extension grafting scripts: with N
extensions editing the same generated `pom.xml`, script composition order
becomes an emergent, untestable property; idempotency of "fresh materialization
on top of sources" cannot be guaranteed; and every extension would be
able to execute arbitrary code inside every function build. The rule:
**extensions are data; runtimes are code.**

**Runtime extensions (code).** When new materialization *behavior* (not
just new dependencies) is genuinely needed - e.g. generating event-source
glue for SQS - the fix is a new *runtime*: a toolkit image derived
`FROM` a base runtime's toolkit, inheriting its entry points, templates
and fragment merge logic, published as its own Runtime CR that functions
select in kalf.yaml. Runtime authorship is reserved for runtime owners
(the vendor / the enterprise platform team); ordinary library teams ship
Extensions (data) only. Note the consequence: with extensions being
function-selected, a shop's "blessed composition" (previously the
`acme-go` runtime) is no longer a platform mechanism - it is UX: a
console default or a `kalf create` template that pre-fills kalf.yaml's
extension list.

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

Installing runtimes and extensions: image labels + import
----------------------------------------------------------

The facts a Runtime or Extension CR carries (name, language, supported
eventtypes/interfaces/modes, fragment and kalf.yaml schema versions,
compatibility lists, the runtime's named input images and build
Containerfile) have exactly one authoritative home: **OCI image labels**
on the toolkit/extension image. They travel with the artifact they
describe - there is no second, hand-maintained copy to drift - and they
are read with a plain registry manifest/config fetch (or `podman
inspect`), never by executing the image.

The CRs are then **imported projections of the images** - the same
relationship an OpenShift ImageStream has to a registry tag (and where
inputs are imported as ImageStreams, their tag-update events drive the
importer). A small importer controller watches the configured
registries/repositories, reads the labels, and creates/updates the
Runtime and Extension CRs. Publishing a runtime therefore reduces to
"push an image"; the CR follows automatically.

What the resulting CRs look like, concretely - one Runtime CR per
stream and one Extension CR per stream (see the naming rule in the
scenario above), everything label-imported in `spec`, everything
operational in `status`:

```
apiVersion: build.kalfda.org/v1alpha1
kind: Runtime
metadata:
  name: vendor-go-2-1            # the reference `vendor-go:2.1`
  labels:
    kalfda.org/runtime-name: vendor-go   # groups the family's streams
spec:
  stream: "2.1"
  default: true                  # exactly one stream per family; the
                                 # bare reference `vendor-go` resolves
                                 # to this CR
  language: go
  inputs:                        # named, never positional; tag refs
                                 # float - the resolver pins them
    - name: toolkit
      ref: vendor.example/kalfda-go-runtime:2.1
    - name: base
      ref: registry.access.redhat.com/ubi9/ubi-minimal:9.4
  build:
    containerfile: /opt/kalfda/Containerfile   # a well-known path in
                                 # the toolkit image - the Containerfile
                                 # is content, not a label fact; the
                                 # label names the path, the image
                                 # carries the file
  eventTypes: []                 # typed payload contracts it can parse
                                 # out of the box; kalf.yaml's extensions
                                 # add more (validated at build time)
  interfaces: [typed, cloudevents, http]
  modes:                         # native = passes the mode conformance
    - name: http                 # suite, with the suite version recorded;
                                 # a mode absent here (sqs, kafka) means
                                 # the adapter fallback
      native: suite/v1.2
  kalfYamlSchemaVersions: [kalfda.org/function/v1alpha1]
  fragmentSchemaVersion: kalfda.org/dependencies/v1alpha1
  requiredConfig: []             # imported from the toolkit image's
                                 # /opt/kalfda/required-config.yaml
status:
  resolvedImages:
    - name: toolkit
      ref: vendor.example/kalfda-go-runtime@sha256:111...
    - name: base
      ref: registry.access.redhat.com/ubi9/ubi-minimal@sha256:abc...
  inputHistory:                  # last N resolved input sets
    - resolvedAt: "2025-01-10T08:00:00Z"
      images:
        toolkit: sha256:0ff...
        base: sha256:9ab...
  # rebuildPolicy: paused        # the triage brake - spec field, admin-owned
```

```
apiVersion: build.kalfda.org/v1alpha1
kind: Extension
metadata:
  name: aws-1-0                  # the reference `aws:1.0`
  labels:
    kalfda.org/extension-name: aws
spec:
  stream: "1.0"
  default: true
  image: vendor.example/kalfda-ext-aws:1.0   # data image; content
                                 # under /opt/kalfda (fragment.yaml,
                                 # eventtype templates); resolves to a
                                 # digest like any input
  runtimes:                      # reference syntax: a bare family name
    - vendor-go                  # matches every stream of the family;
    - vendor-java                # `vendor-go:2.1` would match one CR
  eventtypes:                    # what this extension offers
    - com.amazonaws.s3.ObjectCreated
    - com.amazonaws.s3.ObjectDeleted
  fragmentSchemaVersion: kalfda.org/dependencies/v1alpha1
  requiredConfig:                # imported from the fragment
    - name: AWS_REGION
      description: AWS region the SDK clients use
status:
  resolvedImage: vendor.example/kalfda-ext-aws@sha256:def...
```

(The `spec` fields above are all label-imported projections - an admin
editing them fights the importer (see below); the fields that matter
operationally are `status` plus the two admin-owned spec exceptions,
`rebuildPolicy` and digest-pinned input refs.)

What the CR adds on top of the labels - the reason it stays the
cluster-side anchor rather than becoming a mere cache - is exactly the
operational state that must not live in a registry:

* `status.resolvedImages` - the tag-to-digest resolution record that the
  rebuild rule, build reproducibility and Build provenance anchor
  on;
* the last-N input history ("the last good digest is a lookup"),
  `rebuildPolicy: paused`, and digest pinning as the rollback mechanism
  (one `oc patch` heals the fleet; retagging a shared registry stream is
  neither scoped to kalfda nor always possible);
* the admin's override point for the input graph (pin just the poisoned
  base image) and the admission gate for which runtimes/extensions may
  execute code inside function builds on this cluster (which repositories
  the importer watches is policy - see "Runtime trust: what executes
  inside builds").

The import direction is one-way: labels -> CR. Edits an admin makes on
the CR that the labels would overwrite (input overrides, digest pins)
are marked and preserved by the importer; a runtime owner changes facts
by shipping a new image, not by editing the cluster.

Local development: the `src` target
----------------------------------

(The PoC initially ran `/bin/materialize` with a volume mount for `kalf
materialize` - but that breaks for functions composing extension
inputs: they
only exist as separate images, reachable solely via multi-stage
`COPY --from` during a build, so a bare `/bin/materialize` run could neither
materialize them into the tree nor merge them into the generated
dependency manifest. The local tree would be incomplete for IDEs. This
has been fixed in the PoC - see materialization-poc/ - via the mechanism
below.)

There is exactly one convention beyond the two-part Containerfile
contract above: the composed Containerfile exposes a targetable stage
named `src` that ends with the fully-materialized source tree at `/src`
- with all managed inputs already materialized (the platform preamble's
`COPY --from` of extension inputs happens *inside* the `src` stage,
before `/bin/materialize` runs). With the split contract, the local
tooling no longer needs a runtime-specific Containerfile at all for the
common case - it renders the same preamble the operator renders and
concatenates the runtime's build Containerfile.

With that, local development needs no separate code path:

* `kalf materialize` = `podman build --target src` of the *composed*
  Containerfile (build context = the
  function checkout, one `--build-arg` per named image input - toolkit,
  base, extensions - resolved
  from the Runtime/Extension CRs / local cache), then export the resulting
  `/src` back over the checkout (`podman create` + `podman cp`). The
  developer's IDE gets the complete tree: user code, generated
  boilerplate, and all managed library sources under `.kalfda/managed/`.
  Because it literally runs the same Containerfile stages the on-cluster
  build runs, local and cluster materialization are byte-identical *by
  construction* - for any runtime/extension composition, without the
  runtime author writing any local-dev-specific logic.
* `kalf create` = run `/bin/create`, which writes *only* the
  git-committable user-owned files: `kalf.yaml` - recording the selected
  runtime and ordered extension list, passed explicitly since the toolkit
  cannot infer them from kalf.yaml alone - and a handler stub with its
  test stub (see "Testing"). It deliberately does NOT materialize:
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

Create safety: what `kalf create` may touch
-------------------------------------------

`kalf create` executes `/bin/create` - runtime-owned, i.e. someone
else's, code - on the developer's machine, so the same paranoia applies
in mirror image: the toolkit's "must refuse to overwrite existing user
files" is a trust claim, not an invariant, and the guards live in `kalf`,
not in the image:

* **Nothing user-owned is mounted writable.** `/bin/create` runs against
  a scratch directory (an anonymous volume / empty temp dir), never
  against a read-write mount of the checkout - so whatever the image
does, it *cannot* touch the developer's tree. The run is additionally
  hardened: no network (create has nothing to fetch), non-root user,
  read-only rootfs where practical.
* **Copy out, validate, then place.** After the run, `kalf` copies the
  produced files out of the scratch dir, validates them - regular files
  only, no symlinks, no path escapes, only the expected shape
  (`kalf.yaml` + handler and test stubs) - and only then writes them into the
target directory, with the CLI itself refusing to overwrite any
  existing path. The no-overwrite guarantee is tooling-enforced, not
  runtime-promised.

The honest limit: the toolkit image is still *executed*, so this is
blast-radius limitation (worst case: a wasted scratch dir), not a trust
boundary - full trust in a runtime is the cluster-side admission
question (which Runtimes get installed at all), not a local one. Note
that on-cluster seeding via a `FunctionRequest` already runs `/bin/create`
in exactly this sandboxed shape - a fresh build workspace, never over a
checkout - so local `kalf create` merely matches the cluster's behavior.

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
kalf create --runtime vendor-go --extension aws \
              --eventtype com.amazonaws.s3.ObjectCreated foo_processor
              # (--eventtype repeatable, --extension repeatable/ordered,
              #  --interface typed|cloudevents|http)
kalf materialize # podman build --target src of the composed
                # Containerfile + export of /src into the checkout
                # (manifest-guarded - see "Export safety" above)
kalf build      # podman build of the composed Containerfile (ARGs
                # resolved from the Runtime/Extension CRs fetched via the
                # kubeconfig, or its local runtime cache)
```

On the cluster, the same contract maps onto the CRs: the Runtime CR
specifies the toolkit/base images and the build Containerfile; Extension
CRs specify extension images; kalf.yaml (in the function repository)
specifies the runtime, the ordered extension list and the template
configuration - never any image versions; each Build records the
resolved inputs it actually used.

Local execution: `kalf run` and `kalf emit`
---------------------------------------------

Running a function locally needs no new machinery either - and no mode
awareness, for a structural reason: in phase 1 the function container is
*always* the plain http wrapper (adapters are the universal fallback;
the wrapper dispatches on `Ce-Type`, whatever the Trigger's invocation
mode will be on the cluster). Every function therefore speaks http on
`:8080` locally, and local execution is two thin commands:

```
kalf run [dir]    # full build of the composed Containerfile (same as
                  # `kalf build`: tests first - layers cached after a
                  # green `kalf test`) + podman run -p 8080:8080

kalf emit --eventtype com.acme.OrderCreated [--file payload.json] \
          [--source local-dev] [--id 42]
                  # POST a CloudEvents envelope to :8080 - exactly the
                  # envelope the adapter/interceptor produces on the
                  # cluster, so local and cluster delivery differ only
                  # in transport, never in payload shape
```

* `kalf emit` exercises the `typed` and `cloudevents` interfaces (named
eventtypes arrive in the envelope, `type:` set to the eventtype name);
  `http`-interface functions see the raw exchange - plain `curl`.
* Configuration follows the Function's shape as flags
  (`--env KEY=VAL`, `--env-file .env.local`) - deliberately never read
  from the cluster (a developer laptop has no business reading the
  cluster's credentials; see "Credentials and policy"). On first run it
  generates a commented `.env` skeleton from the function's merged
  config contract (see "Required configuration") and warns when
  required keys are unset.
* Logs go to stdout; graceful shutdown on Ctrl-C (the wrapper contract's
  observability/shutdown envelope is exercised locally for free).

**Phase-2 mode awareness (native modes).** A native-mode wrapper (an
in-process SQS consumer) does not speak http, so `kalf run` grows two
options then: `--mode http` (force the http wrapper - always available,
since every runtime must implement the http invocation mode for the
adapter fallback; the guarantee that every function stays locally
runnable forever) and `--emulate sqs` (run an emulated source - a
localstack/testcontainers-style container the platform starts and feeds
- for exercising consumer glue: batching, ack-on-success, redelivery).
Emulation is a podman-compose concern and deliberately later; the http
fallback is the contract. (Naming note: `--mode` and `--interface` are
orthogonal and the CLI keeps them apart deliberately - `--interface`
is a *kalf.yaml* concern, the handler shape chosen at `kalf create`
time; `--mode` is a *run* concern, which wrapper `kalf run` starts. An
`http`-interface function is ipso facto in http mode - `kalf run` needs
no `--mode` for it - and `--mode` never changes what user code sees.)

**Hot reload is not MVP.** Fast iteration is `kalf test` (layer-cached)
plus `kalf run`; a hot-reload loop would be a new toolkit entry point
(`/bin/dev` - e.g. Quarkus dev mode), runtime-owned like every other
entry point, if a runtime wants to offer it.

Testing
-------

(User-code testing was conspicuously absent from earlier revisions - and the
platform owns the test story for the same reason it owns the dependency
story: a function repo with managed dependencies but no managed test
framework would push every user and every agent right back to choosing one.)

The scope is *unit tests of user code*. Integration testing of runtimes is
the mode conformance suite's business (see above) and never runs per
function build; integration testing *around builds* is what gate labels
are for (see Function) - unit tests in the build are the floor,
gates certify above it.

**`/bin/create` writes a test stub next to each handler stub** - the same
once-only, refuse-to-overwrite ownership rule (so appending an eventtype
to kalf.yaml means the user writes handler *and* test; a missing or
deleted test is never an error - the stub is encouragement, not
contract). The consequence is deliberate: the test framework is part of
the runtime's managed dependency set (`go test`, JUnit 5 via the managed
BOM, ...), so users and their agents never choose a test framework any
more than they choose an HTTP server, and the CVE/dependency pitch
extends to test dependencies for free.

**Tests are a separate target, not a step inside `/bin/build`.**
`/bin/build` stays pure: materialized tree in, runnable artifact out. The
`test` stage is runtime-authored like the rest of the build part of the
Containerfile (typically two lines - `FROM src AS test` /
`RUN /bin/test /src`), following the same contract style as `src`:

```
kalf test    # podman build --target test of the composed Containerfile;
             # the src stage (materialization) is layer-cached, so
             # iterating on tests re-runs only what changed
```

Same principle as the `src` target: no separate code path, local and
cluster run byte-identical test logic, and the runtime author writes no
local-dev-specific logic.

**Every managed build runs the tests, before push.** The PipelineRun
builds the `test` target before the artifact target; a Build is
not `Succeeded` until its tests pass, and failed tests follow the
existing deployment rule - the Function stays on the last
successful build. This is what makes the rebuild fan-out
self-protecting: a poisoned runtime or extension input that breaks user
code *behaviorally* is invisible to digest comparison, and the fleet's
own unit tests are the only automatic detector - the failure lands in
the same place every other build failure does.

Failed tests surface as a **`TestFailing`** condition on the BuildSource,
distinct from `BuildFailing`, because the triage differs:
`BuildFailing` means the build machinery broke; `TestFailing` means code
under test broke - and the interesting fleet-level case (same source
revision, new input digests, newly failing tests) points at the input,
not the user's code. (A distinct condition is exactly the
at-a-glance mass-breakage signal the conditions list is curated for.)

Two deliberate non-features:

* **No skip knob.** Neither the operator's fan-out rebuilds nor seeded
  seeded Functions may skip tests - the fleet-protection property (see
  above) is the point of running them. If iterating on build mechanics
  ever demands it, the narrow honest shape is a `skipTests` flag on
  *user-created* candidate builds only, never on operator-created
  ones; not MVP.
* **No test-result aggregation.** Test output lives in the build logs
  (`oc get pipelinerun -l build.kalfda.org/source=...`); the Build
  status carries pass/fail, not reports. Dashboards can be layered on
  PipelineRun results later without touching the contract.

Building function images on the cluster (Tekton)
--------------------------------------------------

On-cluster builds are implemented with Tekton (the OpenShift Pipelines
operator), driven entirely by the kalfda operator. The user never touches
Tekton resources directly.

The operator ships one cluster-installed Pipeline and its Tasks
(`git-clone`, a buildah task building the composed Containerfile, a push
task). For each Build, the operator emits a PipelineRun.
The Containerfile is composed at PipelineRun-creation time - the
platform-rendered materialization preamble (from the Runtime CR, the
Extension CRs and kalf.yaml's ordered extension list) concatenated with
the runtime's build Containerfile - and written into the shared build
workspace as an explicit step of the PipelineRun; the buildah task
then builds it with one `--build-arg` per named image input. Per run:

* The BuildSource controller resolves the runtime's and the function's
  extensions' image inputs, resolves each tag to a *digest* at
  PipelineRun-creation time, and pins the PipelineRun parameters to those
  digests. Tags (e.g. `:latest`, `:2.1`) never float inside the build
  itself, so each build is reproducible and the recorded input digests
  are guaranteed to match what was actually pulled.
* The build runs the exact same composed Containerfile that `kalf build`
  uses locally (byte-identical materialization/build logic, one `ARG`
  per named image input).
* The push step pushes to the configured registry (see below) with an
  immutable tag (e.g. `:<git-sha>` or `:<pipeline-run-name>`); there is no
  floating tag - Functions reference builds by digest, and old
  tags are reclaimed by Build garbage collection (see "The
  function lifecycle"). The push step reports the resulting image digest as a
  Tekton result.
* The operator watches the PipelineRun and copies the results into the
  Build CR status. Users get logs and status for free via
  `oc get pipelinerun -l build.kalfda.org/source=...`. On completion
  (success or failure) the operator also emits a Kubernetes **Event** on
  the Build (`BuildSucceeded` / `BuildFailed`, carrying the
  function, source revision and image digest): humans get `oc describe`
  timelines for free, and gate pipelines get cheap trigger plumbing - a
  Tekton EventListener can watch Events instead of maintaining a
  Build watch (see "Integration/e2e testing: gate pipelines").
* Dependency caches (go module cache, maven `~/.m2`, ...) are shared via
  Tekton workspaces backed by PVCs, so repeated builds are fast.
* Build concurrency is bounded by Tekton's concurrency limits; mass
  rebuilds (see below) are paced/batched by the operator.

Rebuild detection via resolved input digests
~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~

The rebuild condition is fully declarative and needs no event plumbing
(events/webhooks are only an optimization to trigger reconciliation
sooner):

* The resolver/importer controller (see "Installing runtimes and
  extensions") resolves each
  Runtime's and each Extension's image inputs and records the digests in
  the respective CR status. Cadence - event-first, poll as backstop:
  ImageStream tag updates (where inputs are imported as ImageStreams)
  and registry webhooks (where offered) drive resolution immediately;
  periodic polling is the backstop for refs with no event source,
  defaulting to 15 minutes; and a BuildSource reconcile may request a
  fresh resolution on demand, rate-limited per CR (e.g. at most once a
  minute) so reconciles right after a tag move do not wait for the poll.
  Mass-rebuild pacing (below) already batches fan-out, so a resolver
  noticing a fleet-wide change all at once does not become a PipelineRun
  stampede. The invariant that makes the cadence safe to leave tunable:
  *staleness of `status.resolvedImages` only delays rebuild detection -
  it never affects build correctness*, because every PipelineRun
  resolves tags to digests fresh at creation time and Build
  records what was actually pulled. A stale resolver cannot produce a
  wrong build, only a late one. Resolved input status looks like:

```
Runtime/vendor-java status:
  resolvedImages:
    - name: base
      ref: registry.access.redhat.com/ubi9/openjdk-21@sha256:abc...
    - name: toolkit
      ref: vendor.example/kalfda-java-runtime@sha256:111...

Extension/aws status:
  resolvedImage: vendor.example/kalfda-java-aws-ext@sha256:def...
```

* Each Build CR records the digests actually used for that build
  (operator-written build provenance - never user input):

```
Build/foo_processor-8f2ab status:
  sourceRef: foo_processor
  sourceRevision:
    sha: abc123...
    kalf:                       # kalf.yaml as observed at build time
      runtime: vendor-java
      extensions: [aws, acme]   # ordered, as declared in kalf.yaml
      interface: typed
      eventtypes:
        - com.acme.OrderCreated
  image: image-registry.openshift-image-registry.svc:5000/foobar/foo_processor@sha256:789...
  inputs:                       # resolved runtime + extension inputs
    runtime:
      base: sha256:abc...
      toolkit: sha256:111...
    extensions:
      aws: sha256:def...
      acme: sha256:456...
  pipelineRun: foo_processor-8f2ab
```

* Reconcile rule: **rebuild iff no Build attempt exists for the exact
  pair *(source revision, resolved input digests)*** - the comparison is
  against the *set* of prior attempts (an immutable-Build lookup by
  source and SHA), not just the newest one, and "attempt" covers both
  outcomes:
  - a **successful** build for exactly the pair exists -> nothing to
    do: the desired artifact already exists (the selector can roll to
    it), and re-running its PipelineRun could only produce a new digest
    for the same recipe. This is what makes input flip-flops and,
    crucially, digest-pinning rollbacks (see "Bad inputs" below)
    genuinely free - reverting an input to its last good digest makes
    every function whose successful build used that digest instantly
    current, zero rebuilds;
  - only a **failed** build for the pair exists -> the attempt has had
    its chance and is not retried while nothing changes (no backoff
    machinery, no retry budget - the full statement lives in the
    coalescing rule in "Build triggers" below);
  - no attempt at all -> create a Build.
  Note the resulting condition pair is honest, not
  contradictory: `BuildOutdated` (the *running* build - the latest
  successful one - has stale inputs) and `BuildFailing` (the rebuild
  against current inputs was attempted and failed) can both be set on
  the same source at once. This is
  the CVE/mass-rebuild story:
  when any single input image is updated (e.g. the `aws` extension team
  ships a patched dependency set, or a new OpenJDK base), every BuildSource
  built with it is automatically identified
  as outdated and a new Build is created. Note that an extension
  update fans out only to the functions that actually use it - a
  consequence of extensions being function-selected. During such mass
  rebuilds, BuildSources surface a `BuildOutdated` condition so users can see
  *why* their function is being rebuilt.
* Failed builds never roll any Function (seeded or
  user-created): it stays on
  the BuildSource's latest *successful* build. When a new runtime input
  breaks functions (template drift, schema skew, behavioral
  incompatibility), the failure signal is a distinct `BuildFailing`
  condition on the BuildSource - *outdated* means healthy-but-stale,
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
# find the last good input set - it is in the Builds
oc get builds -l build.kalfda.org/source=foo_processor \
   -o jsonpath='{range .items[*]}{.status.inputs}{"\n"}{end}'

# pin the poisoned input back (runtime or extension - wherever it lives;
# note the CR names: one CR per stream, see the naming rule above)
oc patch extension aws-1-0 --type merge -p '{"spec":{"image":"vendor.example/kalfda-java-aws-ext@sha256:def..."}}'
oc patch runtime vendor-java-2-0 --type merge -p '{"spec":{"inputs":[{"name":"base","ref":"registry.access.redhat.com/ubi9/openjdk-21@sha256:abc..."}]}}'
```

  Every function whose latest successful build used exactly that digest
  is instantly *current* - zero rebuilds, deployment untouched,
  `BuildOutdated` clears - *provided that successful build is still
  retained* (it is, within the last-N / grace-window retention policy -
  see "Registry garbage collection"). BuildSources that already rebuilt
  on the bad digest also need no rebuild-back while their earlier good
  build survives retention: the existence check is against the set of
  attempts, so returning to the old digests finds the old success and
  stops there; only if the good build has been reclaimed does the
  revert become a genuine rebuild (with a *new* digest - the
  rebuild-as-rollback caveat below). No special "rollback mode" exists
  anywhere: the reconcile rule is declarative, so reverting is just
  setting the desired state back.
* **Input history is recorded.** The resolver keeps the last N resolved
  input sets in the Runtime / Extension CR status, so "the last good
digest" is a lookup, not archaeology (the Build provenance is the
fallback).
* **Rebuild pause.** A `spec.rebuildPolicy: paused` on the Runtime (or
  Extension) halts the
  fan-out while triaging - otherwise an un-pinned, still-bad input
  keeps re-poisoning the fleet on every resolve.
* **Per-source escape hatch (bridging only).** A Build can pin
  input overrides (see its spec) for a source that cannot tolerate the
  new inputs yet. The BuildSource honestly stays `BuildOutdated` - this
  fights the platform's grain and is a bridge, not a policy.
* **Proactive guidance for runtime and extension owners: ship versions
  as new images and new stream tags, never mutate a shared
  runtime's or extension's inputs in place.**
  `vendor-go:2.1` stays frozen; a patched runtime is a new image, imported
  as a new version, and
  functions migrate via kalf.yaml at their own pace - the digest rule
  already isolates them, and rollback becomes a GitOps-level revert of
  the Runtime CR change. Pinning is the reactive path; this is the
  preventive one.
* The Function references the built image by *digest*, so the
  Build CR doubles as a provenance record: one can always tell
  which exact input images a running function was built from.

(Digest equality is the pragmatic 80% of provenance; full attestation
(SBOMs, build provenance metadata) can be layered on later without
changing this mechanism.)

Missing or invalid runtime/extension configuration
~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~

Runtime and Extension CRs are referenced *softly* from kalf.yaml (by
name), and cluster-side state can disappear or change under a function:
the named runtime or extension was uninstalled; an extension that is
not compatible with the runtime; an eventtype (or interface, or kalf.yaml
schema version) the runtime - with the function's composed extensions -
does not support. None of these are code problems, and none of them are
the rebuild machinery's business, so they get their own signal:

* the BuildSource surfaces a **`ConfigurationInvalid`** condition, naming
  the exact problem ("runtime `vendor-go` not found", "extension `aws`
  does not support runtime `quarkus-maven`", "eventtype
  `com.acme.OrderCreated` not provided by `vendor-go` or its composed
  extensions"), distinct from `BuildFailing` - the operator can tell a
  mass code breakage from a runtime uninstall at a glance;
* an existing Function **keeps running** on its last
  successful build - a missing runtime blocks new builds, it never
  stops a running workload (same rule as failed builds); the condition
  is the remedy pointer, not a demolition order;
* deliberately, there are **no finalizers** on Runtime/Extension CRs
  blocking deletion while dependents exist - dependency checks at
  deletion time are a scalability trap (every runtime uninstall would
  have to scan the fleet), and a blocked deletion would make the cure
  (removing a bad runtime) harder than the disease. `oc get buildsources
  -o jsonpath=... | grep ConfigurationInvalid` (or a simple label
  selector the operator maintains) is the "who is affected" lookup;
* the operator *may* create Builds for a `ConfigurationInvalid`
  function and let them fail fast in validation, so the failure shows up
  in the same place as every other build failure - but the condition is
  the authoritative state, set before any build is attempted.

Build triggers
~~~~~~~~~~~~~~

Who creates a Build, and why (make this explicit, because push
handling depends on it):

* **The BuildSource controller (operator)** - for push-driven builds of
  *identity branches* (below) and for runtime/extension-input rebuild
  fan-out.
* **Users/CI directly** - candidate builds: a Build with
  `source.ref: feature-x`, PR builds, pinned-input test builds. Applying
  the CR *is* the API; no push automation is involved.
* **Manual** - `oc annotate function/foo_processor kalfda.org/rebuild=true`
  (or a `kalf build --remote` convenience command).

**Git push: the webhook triggers reconciliation; it never creates
Builds.** The in-cluster git server (see git-poc) posts to an
operator-served webhook endpoint (not to a Tekton EventListener applying
CRs from a TriggerTemplate): branch-filtering and coalescing decisions
belong in the operator, where conditions and reconciliation already
live, not in Tekton-internal config - and webhooks are, deliberately,
only an optimization to trigger reconciliation sooner (the same
philosophy as the rebuild rule). Tekton stays dumb: it only ever runs
PipelineRuns for Builds that already exist.

**Webhook trust: an optimization, so it is treated like one.** The
endpoint authenticates the git server (a shared secret or
service-account token) and is network-restricted to the git server's
namespace - but it is trusted *nowhere else*: the operator never acts
on the webhook's claimed branch or SHA, treating the event as nothing
more than a hint to re-read the repository's actual refs and reconcile
from observation. A webhook naming a nonexistent SHA is a no-op, not
an error worth surfacing; a forged or replayed webhook (the residual
risk if the secret leaks) can cause at most a wasted reconcile. Who
may push to the repositories - the git server's own access control -
is the git plane's business (see git-poc/), deliberately not restated
here.

**Which branches build: the identity branch, and nothing else.**
A BuildSource builds its identity branch (declared
`spec.repository.branch`, or the observed repo default when unset):

* a push to the identity branch -> the operator creates (or supersedes)
  a Build for that exact SHA;
* a push to any other branch -> nothing; candidate builds of other
  refs are the users/CI flow above (a Build with `source.ref:
  feature-x`), and sustained feature work is a separate ephemeral
  BuildSource (see "The identity branch");
* `buildRef`-pinned Functions (the promotion mechanism) contribute
  nothing to push-triggered builds - a pinned Function is explicitly
  not tracking.

There is deliberately no `branch` in `buildSelector`: the selector
auto-rolls through the source's identity branch only, so "which branch
builds" has exactly one home (the BuildSource) and no precedence
question to drift. The shape this gives up - deploying a feature
branch *of the same source* alongside its mainline, sharing config
and trigger topology - is served by the ephemeral-BuildSource pattern
instead, at the cost of re-declared wiring; if that proves a common
workflow rather than a phase-2 hypothetical, `buildSelector.branch`
is the additive extension point. (Canary *within* a branch is
unaffected: two Functions of one BuildSource with different
`buildRef`s plus a traffic split.)

**Coalescing (rapid push loops).** The operator tracks, per
BuildSource, the desired state - the pair *(latest pushed SHA of its
identity branch, currently resolved input digests)*. Reconcile rule:

* if a **successful** build already exists for exactly that pair
  (same SHA, same resolved input digests), do nothing - the desired
  artifact exists, and the selector resolves to it;
* if a build is in flight for an older SHA, let it finish (no
  cancellation churn) and queue the newer SHA - at most one pending
  build per source exists at a time, so a push loop produces one build
  of the final SHA, not N PipelineRuns;
* **a failed attempt for the current pair is never retried while the
  desired state is unchanged.** Re-running it would only reproduce the
  failure and burn a PipelineRun, so the condition (`BuildFailing` /
  `TestFailing`) is the standing state. A new attempt happens only
  when the desired pair actually changes - a new push (new SHA), a
  further runtime/extension input change (new digests) - or on the
  manual rebuild annotation (`kalfda.org/rebuild=true`), which is the
  explicit "try again" escape hatch (and the intended path after
  pinning an input back to a digest whose attempt failed: the failed
  attempt is not silently re-run). Because the existence check is
  against the set of attempts, not the newest one, an input tag
  flipping A -> B -> A is fully free once a successful (SHA, A) build
  exists: flipping back creates no build, rolls nothing, and churns no
  conditions - the only remaining cost of flip-flopping inputs is the
  resolver's own resolution traffic;
* a build is only *wanted* while its source exists; in-flight builds
  of a deleted source are left to complete (their images are
  immutable-tagged and GC-able), but no new ones are created.

* Runtime input change: detected by the resolver controller via the
  digest comparison above; the operator fans out new Builds for
  all BuildSources whose inputs are stale. (This borrows the idea of OpenShift
  ImageStream triggers, but implemented as explicit, observable
  PipelineRuns.)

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
BuildSource->PipelineRun seam, but an avoidable extra dependency for now),
and operator-spawned buildah pods (fine for an MVP, but reinvents status,
logs, retries and concurrency that Tekton provides for free).
On the serving side: Knative Serving/Eventing (rejected for now - one
substrate, KEDA, covers both http mode (HTTP add-on via the
supported CMA operator, scale-to-zero) and queue modes (native
scalers), and Knative Eventing's broker/channel machinery is avoidable
given adapters + Triggers; on OpenShift, Knative is available as the
supported OpenShift Serverless operator and its activator plays the same
cold-start buffering role as the HTTP add-on's interceptor, so the
difference is less "extra components" than "extra object model" - it
remains a possible future swap behind the Trigger->workload seam).

Runtime trust: what executes inside builds
~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~

Stated plainly: a runtime's toolkit image - its `/bin/*` entry points
and its build Containerfile - is code that executes inside *every
function build* of that runtime, and its final stage defines what runs
in *every serving namespace* of its functions. Installing a runtime is
therefore a bigger trust grant than it looks: closer to installing an
operator than to adding a base image. (The local counterpart of this
admission is already handled - see create/export safety above, whose
honest limit was stated there too.) The threat model, and what the
platform does about each part:

* **What a malicious runtime can reach.** The full function source tree
  (code exfiltration), the network during builds (egress), and the
  shared dependency caches - the nastiest channel: poisoning a cache
  artifact (a module, a jar) persists *across functions and builds*, a
  one-time write that later builds consume as if trustworthy. And
  indirectly, the running workloads: the final stage is runtime-authored,
  so the produced function image can do anything the function's
  serviceaccount permits.
* **What it cannot reach, by construction (already true - just worth
  stating).** The registry push secret is held by the buildah task and
  never passed into build `RUN` steps. Extensions are data - they never
  execute, whatever their content. At serving time the Credential model
  scopes the blast radius: a poisoned function image runs with exactly
  what *its own* function was granted (one IRSA role, the namespace's
  secrets), never the platform's or other functions' credentials.
* **The primary boundary is admission, not sandboxing.** A runtime
  cannot be sandboxed away from the sources it must read, so trust is
  granted once, at install: which runtime/extension repositories the
  importer watches is cluster policy (see "Installing runtimes and
  extensions"), with signed images verified at import. "Which runtimes
  may execute code inside function builds" is an admin decision with an
  admin-shaped operation - the same shape as installing operators.
* **Per-runtime build isolation (phase 1, because it is nearly free).**
  Each runtime's PipelineRuns run under a per-runtime Tekton service
  account, and dependency caches are per-runtime PVCs. The cache split
  costs nothing in hit rate - caches do not overlap across runtimes
  anyway (a Go module cache is useless to a Maven build) - while closing
  the cross-function persistence channel: a poisoned cache can only
  ever be consumed by builds of the *same* runtime, which already had
  the runtime's trust. The per-runtime service account scopes a
  compromised runtime's build-time reach to its own policies.
* **Egress policy on build pods.** NetworkPolicy limiting build egress
  to the push registry and the configured dependency mirrors. The
  honest limit: a runtime can still encode data in dependency-fetch
  requests (which mirror, which module name, how often), so this raises
  the cost of exfiltration rather than eliminating it.
* **Forensics already exist.** Every Build records the exact
  input digests it used, so "which functions ran the poisoned runtime,
  and when" is the same digest-indexed lookup the rebuild fan-out uses -
  no new mechanism, just a new consumer of the provenance records.

Deliberately not built: sandboxing runtimes away from function sources
(they must read them to build), and trusting runtime self-descriptions
over cluster policy (the image labels describe; the importer and its
admission configuration decide).

The function lifecycle: BuildSource, Build, Function
==============================================================

(Naming note: the vocabulary is chosen so the user-facing word lands
on the user-facing object. `Function` is what users create, configure
and watch run - the rollout. `BuildSource` is the identity that owns
the build stream: a repository plus a branch, the home of the observed
kalf.yaml state. `Build` is one immutable build record. Two
consequences worth knowing up front: `oc get functions` counts
*rollouts*, not identities - staging and prod Functions of one codebase
are two rows, a canary a third ("how many distinct functions do we
run" is `oc get buildsources`); and the build-plane kinds (`Runtime`,
`Extension`, `BuildSource`, `Build`) live in the `build.kalfda.org`
API group, mirroring the `git.kalfda.org` precedent of one group per
plane.)

(Earlier revisions carried runtime/template config on a single CR,
which forced a "kalf.yaml vs CR - who wins?" rule. The fix was
to stop using one CRD for three jobs: the source identity, its builds,
and its deployments.)

**`BuildSource`** - the identity that owns a build stream. Its spec is
minimal: the repository reference (RepositoryClaim or existing URL)
and an optional `branch` - the *identity branch*. Everything
materialization-related is read from kalf.yaml in the repo and reflected
into BuildSource.status (observed runtime, observed extensions, interface,
eventtypes, source revision) -
Flux-style, single source of truth.

**The identity branch.** `spec.repository.branch` selects the branch
the BuildSource's observed kalf.yaml is read from and that its Builds
track. Unset, it defaults to the repository's observed `defaultBranch`
(the bare repo's HEAD, reported by the git plane's Repository status
and reflected into BuildSource status Flux-style) - so the repo's HEAD
resolves the identity only for sources that don't declare one, and
renaming a default branch never silently redefines a BuildSource that
pinned its identity. Sustained work on a `feature-x` branch is a
separate, ephemeral BuildSource (same repository, `branch: feature-x`)
with its own Builds and gate labels, deleted on merge; the pattern's
costs are real and named: config and credentials are re-declared
(shared config via `envFrom` ConfigMaps), observed state is reconciled
per source, and merged-and-forgotten sources keep building on every
input change - `oc get buildsources` plus the observed `sourceRevision`
is the zombie hunt.

**Monorepos (multiple functions per repository).** Deliberately out of
scope for MVP - one function, one repository - but worth pinning down,
because the CR shape already half-allows it (two BuildSources may reference
the same RepositoryClaim; nothing in the schema prevents it). What is
missing is path scoping and change detection, and the naive version of
each is a trap: with N sources tracking a monorepo branch and every
push rebuilding all of them, an *unchanged* source gets a new
Build and - since builds are not byte-reproducible - a new image
digest, which a `buildSelector` Function rolls to. Unnecessary
rebuilds are not just cost; they are unprompted production rolls.

The extension path, when monorepo support is demanded:

* the BuildSource spec gains a `repository.path` (the function's root
  within the repo), and kalf.yaml gains an opt-in `sourcePaths:` list -
  the function's source footprint (its root plus shared libs it
  imports). Push handling becomes Flux-style path filtering: rebuild a
  function only if the observed-to-new diff touches its footprint. The
  default must stay conservative (no `sourcePaths` declared: any push
  rebuilds, as today) - defaulting to the function root alone would
  silently miss shared-library changes.
* the `src`-stage contract generalizes one notch: build context = the
  repo root, `COPY . /src/` unchanged, `/bin/materialize /src/<path>`, generated
  files staying under the function root; `kalf materialize` exports
  only the function subtree.
* what deliberately does *not* change: **Build stays
  per-source.** The tempting "build them all in one pipeline"
  optimization is the wrong shape at the record level - the build record
  is the unit of provenance, promotion and gating (`buildRef` pins one
  digest, gate labels certify one build, input-digest fan-out targets
  sources individually), and one shared record would couple failure
  domains (one source's failing gate blocking the others' rolls). The
  real savings it promises - one clone, warm caches - are mostly already
  captured by the shared Tekton cache workspaces, and "compile the shared
  library once" contradicts the model (each function materializes its
  own tree and ships its own image). If batching ever matters at fleet
  scale, the BuildSource -> PipelineRun seam allows it as an implementation
  detail - one PipelineRun with per-source tasks, each still recording
  its own Build and pushing its own immutable tag - a scheduling
  optimization, not a schema change.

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
    runtime: vendor-go
    extensions: [aws]            # ordered; part of the seeded kalf.yaml
    interface: typed            # default; see handler interfaces above
    eventtypes:
      - com.amazonaws.s3.ObjectCreated
```

The operator creates the RepositoryClaim, waits for the repository,
seeds it by invoking the runtime's `/bin/create`, and creates the
BuildSource pointing at the claim *and its seeded Function*
(see the Function section); status reports the created
BuildSource, the seeded Function, and the
clone URL. After completion the request is an inert record (deleting
it deletes nothing) - the same request/realization split as
RepositoryClaim -> Repository, one level up. The local flow never touches
it: `kalf create` + push + apply a BuildSource works exactly as before.

(`kalf create --remote` is thin sugar over this CR and nothing more: it
renders and `oc apply`s a FunctionRequest with the given
`--runtime`/`--extension`/`--interface`/`--eventtype` flags, then reports the clone URL
from the request's status. It does not build, push or clone anything
itself - everything happens server-side, exactly as for the console
plugin. Both flows produce byte-identical CRs, so the CLI and the
console are guaranteed to converge on the same result.)

**`Build`** - an immutable record of one build. Created by the
operator (on push, runtime-input change, manual rebuild annotation) or,
directly by users/CI for candidate builds. The spec is a disjunction of
two flavors:

```
apiVersion: build.kalfda.org/v1alpha1
kind: Build
metadata:
  name: foo_processor-8f2ab
  namespace: foobar
spec:
  sourceRef: foo_processor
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

* **Branch/PR builds**: a Build with `source.ref: feature-x` - no
  deployment implied, image tagged immutably per build.
* **Runtime-input rebuilds**: the operator fans out new Builds for
  every function whose latest build has stale inputs (see the rebuild
  rule above).
* **Cross-cluster promotion**: an imported Build with a pinned
  `image:` digest - see below.
* **Build history**: `oc get builds -l build.kalfda.org/source=...`.

**Registry garbage collection** is managed through Build
lifecycle: the operator finalizes Builds (deleting the registry
tag) according to policy. The retention rationale is worth stating,
because it is narrower than in a traditional CI system: a Build
is essentially the pair *(source revision, resolved input digests)*
plus the PipelineRun that turned it into an image - and that pair is a
*recipe*: a new Build pinned to the same source SHA and the same
input digests recreates the artifact. The point of automatic builds is
to track current code and current runtime inputs, so any build that is
not current in that regard is a deletion candidate. The only value old
images hold beyond their recipe is *fast rollback* when current builds
are broken - so retention is exactly a rollback window, nothing more:

* **Always retain** any build whose digest is referenced by a
  Function (cluster-wide, scaled-to-zero Functions included)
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
Function must be updated to the new digest, and digest
diffing across environments will show a change. Enterprises wanting
stronger guarantees turn the knobs (N, M), not the structure.

The mechanics deserve precision, because
tags and digests are different registry objects:

* The finalizer deletes **tags and the Build CR only - never
  manifests** - deliberately: digests may be aliased across builds
  (retried PipelineRuns, reproducible builds) and deleting a manifest
  breaks every reference to it. Manifest/blob reclamation is the
  registry's own unreferenced-GC mechanism, which is safe precisely
  because digests referenced by live Functions remain
  referenced.
* The reference check scans **all Functions cluster-wide by
  the recorded image digest** (not buildRef name, not namespace-local) -
  a digest-indexed lookup, not a per-cycle scan, since GC at fleet scale
  runs often - and treats a scaled-to-zero deployment as deployed - a
  pruned image under a zero-scale deployment is a delayed outage that
  surfaces as a cold-start pull failure.
* Digest references may outlive Build CRs (a Function whose
  build record aged out); `Function.status` digest records
  are the authoritative "is this image still needed" source.

**Multi-cluster builds and promotion.** Builds and Functions need not
live on the same cluster: an enterprise topology may use a dedicated
build cluster, a stage cluster and a prod cluster - sharing one
registry, or not, with promotion pipelines that may copy images between
registries. The Build CR is the seam this hangs on (same CRD,
two flavors - managed and imported, see above). Two registry topologies,
with different rules:

* **Shared registry across clusters**: digest references work unchanged,
  but a build cluster's GC cannot see other clusters'
  Functions. Retention policy on the build cluster must
  therefore assume invisible external consumers (conservative
  keep-windows), or builds must be flagged as externally referenced by
  the promotion pipeline.
* **Copy-on-promote (the robust pattern)**: the promotion pipeline copies
  the image into the destination cluster's registry and creates an
  imported Build referencing the *local* digest. Each cluster's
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

**`Function`** - the running workload:

```
apiVersion: kalfda.org/v1alpha1
kind: Function
metadata:
  name: foo_processor
  namespace: foobar
spec:
  sourceRef: foo_processor
  buildRef: foo_processor-8f2ab     # explicit promotion (by digest)
  # or: buildSelector:              # gated auto-roll of the identity
  #   requiresLabels:               # branch (semantics below)
  #     - kalfda.org/gate-test-foo=passed
  #     - kalfda.org/gate-test-bar=passed
  minScale: 0
  # runtime configuration (plain values + admin-managed credentials -
  # see "Credentials and policy": never kalf.yaml, never the BuildSource CR,
  # never inline secrets)
  config:
    env:
      - name: TARGET_BUCKET
        value: orders-export
      - name: API_TOKEN
        valueFrom:
          secretKeyRef: { name: foo_processor-api, key: token }
    envFrom:
      - configMapRef: { name: foo_processor-config }
  credentials:
    - name: s3
      credentialRef: { name: foo_processor-aws }
  # resource overrides, ...
```

This is what makes promotion real: the *same* Build digest can be
deployed to a staging namespace, soak-tested, then promoted to production
by creating/updating a Function there - the same immutable
artifact crosses environments, no rebuild, no inter-environment drift.
The same holds across clusters (build cluster -> stage cluster -> prod
cluster): the destination cluster records an imported Build
pointing at the digest (see "Multi-cluster builds and promotion").
Blue-green/canary is later expressible as two Functions of one
BuildSource with different buildRefs plus a traffic split. It also separates
"what runs" (Function: KEDA objects, the Trigger's wiring
target, replica policy) from "what was built" (Build).

**Functions are explicit from day 1 - the operator seeds, it
does not own.** On BuildSource creation the operator seeds one
Function (a degenerate gate-less `buildSelector` on the source's
identity branch, `minScale: 0`, owner-referenced to the
BuildSource), so the simple flow stays zero-config - but it is a
first-class, user-visible, user-patchable CR from the first release,
never operator-private state. This is not just hygiene: it is where
function-owned configuration (below) lives, so there is no phase in
which a running function has no user-owned home for its `config`,
`credentials` or `minScale`. Field ownership is server-side-apply
discipline from day one: the operator's field manager writes only what
it seeds (`sourceRef`, the selector, the ownerReference); `config`,
`credentials`, `minScale` and `buildRef` are user-owned fields the
operator never writes. Phase 2 then adds *more* Functions (canary,
gates) - not a migration of an implicit object into
an explicit one; the schema and the ownership rules never change.
Deleting the BuildSource cascades to its seeded Function; deleting just
the Function stops serving while builds and history remain - a
visible decision, not a surprise.

The two promotion styles have deliberately different standing:

* `buildRef` is the *promotion mechanism* - an immutable reference to one
  Build (and thereby an image digest) - and the pattern every
  environment that matters should use. It is what makes the
  cross-environment immutability story above real, and it is what a
  promotion pipeline (or a human, or a GitOps PR) writes: the platform's
  only job is recording the transition (see the roll log below) and, if
  needed, guarding who may write `buildRef` in a given namespace (plain
  RBAC; the convention is that pipelines write it via server-side apply
  under a dedicated field manager, optionally with a
  `kalfda.org/promotion-reason` annotation for the audit trail).
  `buildRef` is deliberately *not* gated on build state: pinning a
  `TestFailing` (or even `BuildFailing`-adjacent) build is an explicit,
  recorded decision - perhaps to debug the very failure - and blocking
  it would take the escape hatch away exactly when it is needed. The
  Build's conditions are visible on the CR; the human or
  pipeline doing the pinning's job is to look at them. (Selector rolls
  are the opposite rule by design: they only ever pick `Succeeded`
  builds - see below.)
* `buildSelector` is *gated auto-roll* - a dev/test convenience where the
  Function auto-rolls to the latest successful build of the source's
  identity branch that satisfies
  a set of **gate labels**. Independent test pipelines run against builds
  and label them on success (`kalfda.org/gate-test-foo=passed`, ...);
  the selector's `requiresLabels` lists the labels a build must carry to
  be promotable. (Which branch builds is not the selector's business -
  that is the BuildSource's identity branch; see "Build triggers".)
  The gate is therefore explicit and composable, owned by
  the pipelines rather than by the platform - but its semantics are
  pinned down:

  - it only ever selects builds in `Succeeded` state carrying all
    required labels; failed, in-progress or uncertified builds never
    roll; ties are broken deterministically (creation timestamp, then
    name);
  - it only ever rolls *forward*: a gate label being removed from the
    currently-deployed build (a re-run test that failed) never rolls the
    workload back - it surfaces a `GateRevoked` condition on the
    Function so the uncertified running build is visible, and the next
    certified build rolls when it lands;
  - the resolved Build and its image digest are recorded in
    `Function.status`, and every roll is appended to the
    **roll log** (below), so "what is running" is always readable from
    the CR, not reconstructed from history;
  - it can be frozen (`kalfda.org/freeze=true` annotation) without
    deleting the Function - freezing is the rollback path for
    selector-based Functions, and the thing to do during incident
    triage so a newly-certified build cannot move the workload
    mid-investigation;
  - the roll-forward decision is made by comparing the *recorded* last
    build in status against the current best match - never by
    re-resolving "latest matching" twice within one reconcile.

Gate labels are ordinary Build labels, so the trust model is
plain label-write RBAC: whoever may label builds in the namespace may
certify them. If gates are a real security boundary, restrict the
`kalfda.org/gate-*` label namespace to designated service accounts (e.g.
via an admission policy); a CRD-structured certification field with
server-side-apply provenance is a possible later hardening, not MVP.

**Integration/e2e testing: gate pipelines.** The gate machinery is
deliberately owned by pipelines, not the platform - and it needs no
platform extension to use. An integration/e2e pipeline is just another
Kubernetes client of the Build API (a Tekton pipeline triggered
by a build landing, or any CI system with cluster credentials):

1. *Discover* - watch Builds for the function
   (`-l build.kalfda.org/source=...`) in `Succeeded` state, not yet carrying
   the pipeline's gate label. Unit tests already ran in-build (see
   "Testing"), so the pipeline's business is everything above them.
   Operator fan-out rebuilds (runtime input changes) arrive through the
   same door - a poisoned input that passes unit tests but breaks
   integration behavior is still caught before any selector rolls.
2. *Test* - the build's status records the immutable image digest; the
   natural e2e shape needs no platform "test mode": create a throwaway
   `Function` in a sandbox namespace with `buildRef` pinned to
   the build under test, plus whatever Triggers drive it, run the suite
   against it, delete both. (A test deployment of the candidate digest
   *is* the test environment - the same promotion mechanism, exercised
   one namespace early.)
3. *Certify* - on success, label the build
   (`oc label build/foo-8f2ab kalfda.org/gate-e2e=passed`).
   Labels are metadata, not spec: labeling does not violate Build
   immutability, and it is a patch, so pipelines certifying different
   gates concurrently do not conflict. On failure, remove the label - if
   that build is currently deployed, the existing `GateRevoked` semantics
   apply (visible, never a rollback).
4. The selector does the rest - the next reconcile rolls to the newest
   `Succeeded` build carrying all `requiresLabels`; a label arriving
   after a missed roll needs no special "catch-up" path, the next
   reconcile picks it up.

Known frictions, stated honestly: a pipeline may test a build that newer
pushes supersede (wasted work, not a correctness problem - the pipeline
can re-check for a newer build before labeling); and the freeze
annotation (`kalfda.org/freeze=true`) holds the *roll* but not the
labeling, so a frozen deployment accumulates certified builds that roll
when unfrozen - which is usually what triage wants. If gates are a real
security boundary, the label-write RBAC restriction above is the
enforcement point; the platform adds nothing to this flow on purpose -
the operator's build-completion Events (see the Tekton section) are the
one convenience it provides (cheaper triggering than maintaining a
Build watch); anything a pipeline needs beyond that (a
certification CRD with provenance) is a later hardening, not a missing
primitive.

**The roll log.** Every transition of "what is running" - selector roll,
explicit `buildRef` promotion, a roll of the seeded Function, rollback - is
appended to a capped ring in `Function.status` (e.g. the last
20 entries):

```
status:
  rolls:
    - at: "2025-01-14T10:03:11Z"
      from: { digest: sha256:789..., build: foo_processor-8f2ab }
      to:   { digest: sha256:abc..., build: foo_processor-91c3d }
      via: seed | buildSelector | buildRef | rollback
      decidedBy: kalfda/promotion-controller
      reason: "gates satisfied: test-foo, test-bar"
```

`via` and `decidedBy` are the incident-triage fields: they distinguish
selector rolls from pipeline promotions from manual rollbacks. For
external `buildRef` writes the operator observes the spec change but not
the writer; `decidedBy` is filled from the server-side-apply field
manager (or the `kalfda.org/promotion-reason` annotation convention).
The ring is capped to keep status bounded - full history lives in the
API server audit log and the Build CRs; the ring only answers
"what happened recently, and why".

Mass rebuilds are also where the roll log meets write amplification: a
fleet-wide input change rolls every affected deployment at once, and
each roll is a status write. The operator's mass-rebuild pacing (see
"Rebuild detection") exists for exactly this shape and covers both
costs with one mechanism: PipelineRuns *and* the resulting deployment
reconciles are emitted in bounded waves, not all-at-once, so the API
server sees a paced stream of small writes rather than a burst. Writes
are also naturally self-limiting: only Functions that actually roll
are written, and a rebuild that fails tests or validation rolls
nothing.

Note the trap the roll log and the gate design close: "staging was green
on Tuesday" does not by itself mean prod will run what staging ran - a
selector re-resolves as new builds land. Staging-to-prod promotion of
the *same* artifact requires `buildRef`; the selector is for
environments where "recent and certified" is good enough.

Per-build overrides (e.g. a pinned runtime input for testing) belong to
Build; per-deployment overrides (resources, minScale) belong to
Function; the BuildSource CR stays override-free - every override
re-opens the two-sources problem.

Phase 1: the operator creates Builds and seeds one explicit
Function per BuildSource (latest successful build of the source's
identity branch - the degenerate gate-less selector, recorded
in the roll log as `via: seed`); additional user-created
Functions, gate labels and user/CI-created candidate builds
come in phase 2, without schema changes - the seeded Function is
already a full citizen, so there is no implicit-to-explicit migration
to survive.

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

Modes are per-transport, not per-family (the InvocationMode CR's
`family` field groups modes that share machinery - `http` vs `queue` -
but does not merge them): `http`, `sqs` and `kafka` are
*separate* modes (SQS visibility-timeout/delete-on-success and Kafka
consumer-group/offset-commit semantics are different logic, not a config
flag). Each mode corresponds to one InvocationMode CR. A mode is a
triple:

* wrapper code (materializer-generated glue around the handler),
* serving machinery (the KEDA scaler configuration for the mode),
* ack/batch semantics (the mode's delivery contract).

Mode configuration (queue URL, topic, consumer group, batch size, ...) is
read from the environment at runtime: changing which queue a function
consumes, or its delivery options, is a config update and a pod roll -
*never* a rebuild. This is why the concrete source binding never lives in
kalf.yaml or in the build. BuildSource-owned configuration (target
buckets, feature flags, data-access credentials) follows the same rule
and lives on the Function - see "Credentials and policy".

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

InvocationMode
--------------

Cluster-scoped CRD describing the *invocation contract* - how a function
is invoked, whatever the payload:

```
apiVersion: kalfda.org/v1alpha1
kind: InvocationMode
metadata:
  name: sqs
spec:
  family: queue
  adapter: kalfda-sqs-adapter:1.2   # fallback when the runtime lacks native mode support
  kedaScaler: aws-sqs-queue
  delivery:
    semantics: at-least-once
    defaultRetry: { maxAttempts: 5, backoff: 30s }
    dlq: <trigger>-dlq         # naming convention; admin-provisioned for now
  credentialKinds: [aws-irsa]
```

(Naming note: FaaS platforms usually call the per-function *binding* a
"trigger"; that name is kept for the namespaced, per-function CR below.
The cluster-scoped contract one level up - *how* a function is invoked
(over HTTP, per queue message, ...) - is the InvocationMode. The name is
deliberately more general than "event transport": an http function
serving a REST endpoint is not processing events at all, and the
event-ness of a payload is the EventType/handler-interface business, not
the invocation mode's. This also removes the near-collision with
Tekton's Triggers - "kalfda Trigger" no
longer needs disambiguation in mixed contexts, since the cluster-scoped
vocabulary no longer mentions triggers at all. The build webhook is
operator-served anyway - see "Build triggers" - so not even the
webhook path mixes the two vocabularies.)
Trigger
-------

Namespaced, per-function binding - the join point between a running
Function and a concrete source, carrying its delivery policy.
`functionRef` points at the **Function** (the rollout), not the
BuildSource: events are delivered to a running workload, and the
Function *is* that workload - which makes the wiring target an
explicit spec edge rather than an operator-guessed relationship. (A
BuildSource with no live Function has nothing to deliver to; the
operator surfaces that as a Trigger condition rather than guessing.)

```
apiVersion: kalfda.org/v1alpha1
kind: Trigger
metadata:
  name: foo_processor
  namespace: foobar
spec:
  functionRef: foo_processor
  invocationMode: sqs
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
Build CR on the build side.

Phase 1 allows one Trigger per function (one function handles multiple
*eventtypes* by dispatching inside the wrapper - the dispatch machinery
is already shaped for it: Funqy's multi-`@Funq` classes, the Go
runtime's type-keyed dispatch table); the CRD shape leaves room for
many-to-many (shared sources, competing consumers) without a schema
break.

HTTP triggers
-------------

Queue-mode triggers bind a function to a source that exists
independently of the platform; an http trigger is the degenerate case -
the Trigger *is* the source. The shape follows from that:

```
apiVersion: kalfda.org/v1alpha1
kind: Trigger
metadata:
  name: orders-api
  namespace: foobar
spec:
  functionRef: foo_processor
  invocationMode: http
  # no source: nothing external to bind to. An optional path prefix
  # routes only requests under it to the function (useful when phase-2
  # multiple Triggers share one function):
  # source:
  #   path: /orders
```

* **No source, no credentialRef.** `source` is omitted (or carries only
  the optional `path`), and `credentialRef` is absent: Trigger
  credentials exist to let the function *reach* a source, and in http
  mode there is nothing to reach. `permittedSources` and the whole
  Credential check simply do not apply. (The function's *outbound*
  identities - reading the S3 bucket it was called about - are
  Function `credentials`, same as any mode.)
* **The route is derived, not declared.** The operator emits the
  InterceptorRoute (see "Serving machinery") named after the Trigger,
  and the resulting URL - derived from Trigger name, namespace and the
  cluster's ingress domain - is recorded in Trigger.status alongside
  the usual resolved serving state. No spec field names a hostname;
  collision-free by construction, and the URL is observed state like
  everything else the platform derives.
* **Delivery semantics are synchronous.** There is no retry, no DLQ, no
  `delivery` block: a response *is* the delivery outcome, and retry
  policy belongs to the caller (the client, the gateway, whatever fronted
  the route). This is why the InvocationMode's `delivery` knobs exist
  only for queue modes. Scale-to-zero makes the first request slow, not
  lost - the interceptor holds it during cold start (see "Serving
  machinery"); `minScale: 1` is the escape hatch.
* **Payload contract is the handler interface's business.** `typed` and
  `cloudevents` interface functions expect CloudEvents envelopes
  (`Ce-Type` dispatch - external callers must send one; `kalf emit` is
  the local reference for the exact shape); `http`-interface functions
  see the raw exchange, path, headers and all. The optional `source.path`
  prefix matters only for the latter - and for routing, never for
  dispatch.

**Caller authentication: phase 1 delivers none, deliberately.** The
"cross-cutting concerns are managed" pitch is about what runs *inside*
the function container - the observability envelope, graceful shutdown,
the wrapper itself. Caller-facing authn is a property of the *route*, and
enterprises already own route-shaped machinery for it: their gateway,
their OAuth proxy, their service mesh, their cluster ingress policy. The
platform does not reinvent that layer; the InterceptorRoute is ordinary
cluster ingress, so whatever fronts the cluster's routes fronts http
functions, and `NetworkPolicy`/ingress policy remain the boundaries for
who may reach the route at all. The Trigger CRD deliberately leaves
room for an `auth` field (a platform-managed authn layer in front of the
route - pluggable, in the spirit of overridable adapter images) if and
when a concrete demand exists; it is not MVP, and the honest phase-1
statement is: an http trigger with no gateway in front is an
unauthenticated endpoint in the function's namespace.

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
* The adapter image is overridable per InvocationMode, so an enterprise can
  substitute one that enforces internal authz or DLQ conventions - the
  platform's natural policy enforcement point, outside both runtimes and
  function repos.

The mode conformance suite
--------------------------

Each mode's *contract* is specified once, as a per-mode contract document:
the payload shape at the handler, ack semantics, redelivery policy,
batching, deadline behavior, and the observability envelope (metrics
labels, tracing, structured log format) - the InvocationMode CR sketches the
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
* Enterprise-substituted adapter images (per InvocationMode) are certified
  against the same suite, so a policy-enforcing adapter provably still
  honors the delivery contract.

**Extensions and the suite.** Composed extension sets are *not*
conformance-tested, deliberately: extensions are data (fragments,
library sources, eventtype templates) and cannot affect serving behavior
- the wrapper that the suite exercises is runtime-owned code either way.
Validation of a composed runtime + extensions stays at build time
(compatibility lists, fragment schema skew, eventtype coverage - see
"Missing or invalid runtime/extension configuration"), where failures
are already precise and per-function. A runtime passing the mode-X
suite therefore passes it for every extension composition a function may
choose.

Serving machinery: KEDA everywhere
----------------------------------

One autoscaling substrate for all modes; Knative is deliberately not used:

* `http` triggers (which covers all handler interfaces - `http`,
  `cloudevents`, or any named eventtype delivered over http; see "HTTP
  triggers" for the Trigger shape and the derived route): Deployment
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
Function is the documented escape hatch for latency-sensitive
consumers; KEDA's activation threshold (activate from zero only once N
messages are queued) is a noise-reduction knob for chatty queues.

Platform prerequisites: Tekton (OpenShift Pipelines), the Custom Metrics
Autoscaler operator (KEDA) with its HTTP add-on, and the in-cluster git
server.

The HTTP add-on is the youngest of these dependencies, so its blast
radius is worth naming: only http-mode *scale-to-zero* depends on it
(queue modes use core, long-supported KEDA scalers), and it sits behind
the Trigger->workload seam - if it proves insufficient, swapping the
http mode's machinery (e.g. for Knative Serving / OpenShift Serverless,
whose scale-to-zero is its most mature feature, but which brings the
whole Serving object model we would mostly ignore) is an
implementation change behind that seam, not a contract change. (Note
that Knative is not free of always-on request-path components either -
its activator plays the same cold-start buffering role as the
interceptor.) A per-cluster choice between the two fits the same
precedent as overridable adapter images per InvocationMode.

Delivery semantics: retry and DLQ
---------------------------------

"Retry policy" is three different things, with three homes:

* transport-native redelivery (an SQS queue's own redrive policy): owned
  by whoever provisions the source;
* adapter/wrapper-level retry (how often the event is (re)delivered to
  the handler, backoff, what counts as failure): defaults on the
  InvocationMode, overridable per Trigger;
* handler-level retries (in-process, around the user's code): part of the
  mode/wrapper contract.

Trigger-level overrides are expressed in semantic terms (`maxAttempts`,
`dlq: true`) - not transport terms - so the same override means the same
thing on SQS and Kafka; the operator projects it onto the right mechanism
for the transport. DLQs follow a platform convention (`<trigger>-dlq`,
named after the Trigger - not the function - so the convention survives
the phase-2 many-Triggers-per-function shape; on today's one-Trigger-
per-function default the names coincide)
so cleanup and monitoring are uniform; like sources, they are bind-only
for now - created by the admin tooling (via the same Credential/seam),
with platform provisioning a possible later exception to bind-only.

Sources are *bind-only* in phase 1: the platform never creates queues or
topics, it only binds functions to existing ones (the Credential CR below
is the seam for future provisioning tooling).

Credentials and policy
----------------------

Credentials are referenced by name, never inlined, and never flow through
the BuildSource CR, kalf.yaml, or the build:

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
  otherwise the Trigger surfaces a `SourceUnauthorized` condition (its
  natural home: next to the `credentialRef` that caused it - the
  BuildSource never sees the Trigger). This
  is the "enforcing rules about what can connect to what" requirement,
  and it lives in the operator - not in runtimes or adapters.
* Rotation never rebuilds: IRSA stores nothing; secret-based credentials
  are "update the Secret, roll the pod".

**BuildSource-owned configuration and data access.** A function processing
an S3 event typically needs more than the queue: it must *read the
bucket* (and call other internal systems). That is runtime
configuration, and the established rules decide where it lives almost by
themselves: never in kalf.yaml (nothing that differs between staging and
prod, or rotates, may trigger a rebuild - the same rule as mode
configuration), never in the BuildSource CR (override-free), never inline
in any spec (secrets in CRs are an etcd/audit-log/`oc get` anti-pattern).
Its home is the **Function** (see its spec above):

* `config.env` / `config.envFrom` for plain values - bucket names,
  feature flags, log levels - including raw `secretKeyRef`/
  `secretRef` entries for arbitrary secrets (API tokens, internal
  service credentials). A config change is a pod roll, never a rebuild,
  and staging/prod Functions of one BuildSource legitimately differ here
  - which is exactly why it cannot live in the repo. (Why raw Secret
  refs are allowed rather than routing everything through Credentials:
  see the trust model below.)
* `credentials` for *external-system identities* - through the
  Credential CR, where the policy seam, the admin tooling and the
  rotation story live (`aws-irsa`, `sasl-plain`, `mtls`, `strimzi-user`,
  ...). A Credential here would be pure ceremony for anything else:
  with `permittedFunctions` defaulting to namespace-open, a
  `secret`-kind Credential adds no policy over the Secret it wraps.

**Required configuration: the declared contract.** Config *values* live
on the Function (above); a function's *config contract* - which
keys must exist for the code to work - is coupled to the code and is
declared where the code is. The declaration is minimal by design: a
name, a required flag, and a description. No values, no defaults, no
constraints exist in the schema at all - structurally, not just by
policy - so the declaration can never re-open the staging-vs-prod /
rotation rule that keeps values out of kalf.yaml. Three owners
contribute, each in its own territory:

* **kalf.yaml `config:`** - the function author's own declarations
  (`TARGET_BUCKET`, feature flags, ...), reflected into BuildSource status
  with the other observed kalf.yaml fields;
* **the runtime** - a well-known static file in the toolkit image
  (`/opt/kalfda/required-config.yaml`), imported into the Runtime CR by
  the importer like every other runtime fact (registry fetch, never
  execution);
* **extensions** - a `requiredConfig:` section in the fragment, imported
  into the Extension CR alongside compatibility and eventtype facts,
  riding the existing fragment-schema skew machinery.

The operator merges the three at reconcile time - names are unioned and
deduplicated, never conflicting (a key declared by both the user and an
extension is redundant, not a collision) - and reflects the *effective
config contract* into BuildSource status, so it is available before any
build exists. Description precedence is documentation-only: the user's
description wins when present (the function author knows what their
code does with the value); otherwise any contributing source's,
tie-broken by kalf.yaml's extension order, then the runtime. Nothing
operational consumes descriptions - they feed `kalf run` skeletons and
console forms only, so even a "wrong" merge pick changes no behavior.

Validation: a Function missing a required key (no
`config.env` value, `secretKeyRef`, or `envFrom` source for it) surfaces
a `ConfigurationInvalid` condition on the Function and blocks the
*roll* - never the running workload - the same rule as
`CredentialInvalid`. The check is a floor, not a type system: it
verifies that a declared key has *some* source, nothing about the
value's semantics. `kalf run` consumes the same merged contract for its
`.env` skeleton and missing-key warnings (see "Local execution").

**Why the Credential CR is reused for data access (not just Triggers).**
The CR's essence is not "trigger source permission" but *admin-managed
identity plus a permission envelope* - the Trigger is simply its first
consumer. For IRSA the reuse reflects reality: the role-ARN annotation
lands on the function's serviceaccount, and whether that role may read
a bucket is IAM policy; the platform's `permittedSources` governs only
*source binding*. So the same Credential can serve both a Trigger and a
Function when the admin's role covers both - the common case:
the `foo_processor` role grants SQS consume *and* S3 read; one grant,
both uses checked. The permission model generalizes one notch:

```
spec:
  kind: aws-irsa
  roleArn: arn:aws:iam::123456789012:role/foo_processor
  permittedSources: [...]    # Trigger-side (existing)
  permittedFunctions: []     # default: any function in this namespace -
                             # namespace-scoped trust, like Secrets; a
                             # list restricts to named functions
```

Secret-kind credentials (`sasl-plain`, `mtls`, ...) are resolved by the
operator into a mounted Secret at
`/var/run/kalfda/credentials/<name>/`, with the path exported as
`KALFDA_CREDENTIAL_<NAME>_PATH` - files, not env values (the standard
secrets-as-volumes-not-env hygiene); rotation follows the existing rule
(update the Secret, roll the pod).

**The trust model for raw Secret refs.** Allowing them is the standard
Kubernetes deal, not a new hole: creating a workload that mounts a
Secret has never required read-Secret RBAC (a Pod creator can mount any
Secret in the namespace by name - kubelet, or here the operator, does
the mounting). A Function creator therefore has exactly the
power a Pod creator has, and trust is namespace-scoped, like Pods. The
Credential CR is accordingly not a *security* wrapper for opaque
secrets - it is the *policy and tooling* seam for external-system
identities (source permissions, IRSA, provisioned Kafka users).
Enterprises that want the Credential path to be the only one restrict
raw Secret refs - on Functions and Pods alike - via
admission policy: a cluster-policy concern the platform deliberately
does not re-implement.

Two constraints worth stating rather than hiding:

* the AWS IRSA annotation is single-valued: two `aws-irsa` credentials
  on one function is a `CredentialInvalid` error on the Function -
  the fix is admin-side (compose the IAM policies into one role), not
  platform-side;
* a missing or non-permitted Credential surfaces `CredentialInvalid`
  and blocks the *roll* to the new revision - never the running
  workload (the same rule as failed builds).

Local development: `kalf run` takes the same shape as flags
(`--env KEY=VAL`, `--env-file .env.local`) - deliberately not read from
the cluster, since a developer laptop has no business reading the
cluster's credentials; committed `.env`-style files carry non-secret
defaults at the owner's discretion.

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

BuildSource status conditions (inventory)
--------------------------------------

BuildSource status conditions:

* `BuildOutdated` (input digests stale),
* `BuildFailing` (rebuild against current runtime inputs is failing -
  see "Bad inputs" above),
* `TestFailing` (the build's unit tests are failing - see "Testing"
  above; same source revision plus new input digests plus newly failing
  tests points at a poisoned input),
* `ConfigurationInvalid` (kalf.yaml names a runtime/extension/eventtype
  that is missing or incompatible - see "Missing or invalid
  runtime/extension configuration" above).

(All four are properties of the build stream, which is why they live on
the CR that owns it - not on any particular Function rollout.)

Function status conditions:

* `ConfigurationInvalid` (a required config key has no source - see
  "Required configuration"),
* `GateRevoked` (a gate label was removed from the currently-deployed
  build - see the buildSelector semantics above),
* `CredentialInvalid` (a referenced Credential is missing, not permitted
  for the function, or conflicts with another of the same kind - see
  "Credentials and policy").

Trigger status conditions:

* `SourceUnauthorized` (the Trigger's credential does not permit its
  source - see "Credentials and policy"),
* delivery health (adapter vs native mode, credential resolution,
  source health).

(Observed kalf.yaml config
is reflected in BuildSource status, not as a condition - there is nothing
to drift against.) Keep these lists curated - conditions are the
platform's user-facing contract, and which CR each lives on is part of
that contract.

