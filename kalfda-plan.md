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
* when asking an agent to implement a micro-service, without any additional guardrails, it would choose it's own frameworks and use libraries that would get the job done, but potentially introduce additional 3rd party dependencies.

If we'd want to let developers manage these services in individual git repos, managing hundreds/thousands of such services means thousands of PRs to update dependencies for any new update.

The HTTP server management/scaling/cross-cutting concerns problem
---------------------------------------------------------
Implementing a micro-service in most languages means creating an HTTP server. While in a simplest case it is a few lines of boiler-plate, implementing authentication or observability, or any other cross-cutting-concern functionality would be difficult to manage across hundreds/thousands of services, esp. across multiple programming languages.

Lots of the micro-services don't have to be running all the time, so ideally the services should be able to scale to 0 and be scaled-up only when the events are there to be processed. When many events come at the same time, the system should be able to scale up the specific service automatically.

Events Driven Architecture
--------------------------
When creating a service whose purpose is to process some kind of events, developers have to care about setting up connections to external systems, configuring credentials andwriting the boilerplate of parsing the event formats.

The vision
==========
A system that allows users or their agents to write just the "function" code. A vendor will provide a set of "runtimes", that are images with managed set of dependencies. The system would enable enterprises to build their own runtimes on top of the vendor-provided runtimes, adding their own set of managed libraries.

A system will provide connections to external systems and event sources, managing credentials and enforcing rules about what service can connect to what. A tooling will generate boilerplate for specific types of event-processing functions. This system will be extensible, so an enterprise can manage their own type and event sources.

A registry of available frameworks or event source types will be managed on the openshift cluster via CRDs. 

(out of scope: A discovery service for event sources, (e.g. actually listing specific SQS queues, kafka topics that are available for the user's functions. Some management tools that allows admins to assign permissions (e.g. manage  IAM Roles for Service Accounts (SQS IAM Policies and Roles with an OIDC Trust Policies and creating the k8s service account) for AWS , or manage apache strimzi KafkaTopics and users/rolesfor in-cluster Kafka)


Scenario:

Developer want to implement a function (running on an in-house openshift cluster) that processes files stored in an AWS s3 bucket (using an SQS queue)

(we'll assume that the user has ~/.kube/config towards an openshift cluster, context set on their namespace, and their namespace has an "sqs-consumer" serviceaccount that is configured with IRSA)



First let's check what function runtimes are avaliable on the cluster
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

The Runtime CRD specifies the image (or images), and the instructions (Containerfile?) required to scaffold and build a function. Usually it will be a single image, but can be multiple, e.g.

Using registry.access.redhat.com/hi/go:latest for building the go sources, some vendor.com/kalfda-go-runtime image that contains the scaffolding logic (perhaps in source for, relaying on the registry.access.redhat.com/hi/go:latest to build it), and then then a registry.access.redhat.com/hi/core-runtime:latest to use as the final runtime image (into which a built binary is copied)

A custom runtime may extend the process to also add custom source modules, libraries or binaries.

Here, the vendor provids the http and cloudevents in the core "vendor-go" runtime, and the AWS extensions in a "vendor-go-aws" runtime (there may pehraps be a mechanism for runtimes to "extend" another runtime (inheriting their images, and just hooking up an additional image containing additional sources and extending the original scaffolds)

The company also maintains its own extension image "acme-go", providing a scaffold for the acme events and perhaps includes additional libraries (e.g. which perhaps provides APIs to some internal acme services), which is built on top of vendor-go-aws (and thus also supports everyting that the base runtime supports.

The cluster-scoped EventTypes CRs may be configured to not list e.g. acme-go for "http" type for whatever reason, or list both the upstream vendor and the company-internal in a specific order (so that the first one would be used by default)

```
oc apply -f <<EOF
---
apiVersion: git.kalfda.org
kind: RepositoryClaim
metadata:
  name: foo_processor
  namespace: foobar
---
apiVersion: kalfda.org
kind: Function
metadata:
  name: foo_processor
  namespace: foobar
spec:
  language: go
  runtime: acme-go
  scaffold:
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

The `scaffold` field customizes the scaffolding to be done in the git repository (by passing the specified parameters to the runtimes' scaffolding process)

The scaffolding and building process:

The core principle is that the comitted source code of a function never contains any explicit versions (no go.mods, pom.xmls ...) and no boilerplate code (e.g. the http server bits). The source coude may contain a kalf.yaml, with the same information as on the Function CRD (language/runtime/scaffold config)

To build the function, the comitted source code is always copied on top of the fresh runtime-generated scaffold.

To develop the functions locally, a CLI tool `kalf` can be used to build the scaffold locally on a checked-out function source (using the kalf.yaml to know which runtime and scaffolding config to use)


```
kalf refresh
```
would use the current kubeconfig's to fetch and cache the runtime CRD
(to allow offline-usage, the kalf tool may use a local repository of the runtimes configurations. It should be able to do the scaffolding itself (by invoking the process as described by the Runtime , using its container images)

kalf tool could also be used to create the scaffolding from scratch:
```
kalf create --language go --runtime acme-go --eventtype com.amazonaws.s3.ObjectCreated foo_processor
```
Would scaffold the function in the current working directory.

While
```
kalf build
```
would build the function locally.

How the scaffolding and building really works
----------------------------------------------

(The core of this has been validated as a proof-of-concept using only local
podman and Containerfiles - see scaffolding-poc/ in this repository. It 
needs no operator, no CRDs and no cluster, and the design below maps 1:1
onto what the Runtime and Function CRs would eventually carry.)

A Runtime is an image with a small contract: a set of well-known entry
points (and self-describing metadata), built on top of a language toolchain
image (e.g. `registry.access.redhat.com/hi/go:latest`):

* `/bin/create`  - initialize a new function directory: writes the initial
  *user-owned* files (`kalf.yaml` and a handler stub from runtime-owned
  templates) and then runs the scaffold. It must refuse to overwrite
  existing user files. This is what `kalf create` invokes.
* `/bin/scaffold` - refresh mode: expects an existing function source tree
  (with `kalf.yaml`), and (re)generates all boilerplate: the language
  dependency manifest (`go.mod` / `pom.xml` - the *only* place versions
  exist), the `main()`/server wiring, event-type dispatch, and the managed
  framework library sources. It must be idempotent and may only ever write
  *runtime-owned* files (generated files are kept clearly separated, e.g.
  under `.kalfda/` and/or gitignored, so nothing generated is ever
  committed). This is what `kalf refresh` invokes (with the source tree
  volume-mounted), so local dev and CI builds use byte-identical
  scaffolding logic.
* `/bin/build`   - expects a fully scaffolded source tree and produces a
  runnable artifact (e.g. `bin/function`).
* `/bin/meta`    - prints the runtime's self-description (its name and the
  final base runtime image) from a `runtime.yaml` inside the image. Tooling
  uses this so it never has to hardcode or cache runtime facts.

The important property: the final base runtime image (e.g.
`registry.access.redhat.com/hi/core-runtime:latest`) is *runtime-owned*
state, exactly like dependency versions. Functions never record it - not in
`kalf.yaml`, not in the Function CR. A security update is therefore always
just: rebuild the runtime image (which picks up fresh toolchain/base images
and fresh pinned dependencies) and rebuild the functions. No function
repository ever needs to change.

Building a function is a single generic, runtime-agnostic multi-stage
Containerfile, parameterized with the runtime image (resolved via the
Runtime CR / `kalf.yaml` `runtime:` field) and the base image (resolved from
the runtime itself):

```
ARG RUNTIME_IMAGE   # e.g. vendor.com/kalfda-go-runtime
ARG BASE_IMAGE      # e.g. registry.access.redhat.com/hi/core-runtime

FROM ${RUNTIME_IMAGE} AS scaffold   # 1. fresh scaffold always applied on
COPY . /src/                        #    top of the committed (boilerplate-
RUN /bin/scaffold /src              #    free) function sources

FROM ${RUNTIME_IMAGE} AS build      # 2. compile with the runtime's build
COPY --from=scaffold /src /src      #    logic
RUN /bin/build /src

FROM ${BASE_IMAGE}                  # 3. only the artifact goes into the
COPY --from=build /src/bin/function /bin/function   # minimal managed base
```

This guarantees consistency: the scaffolding is a necessary part of every
build (a function is *never* built from its committed sources alone, but
always from fresh-scaffold-on-top-of-sources), and the build steps are fully
determined by the current runtime image.

Runtime extensions (e.g. `acme-go` extending `vendor-go-aws`) are simply
runtime images whose Containerfile `FROM`s the base runtime image and adds
extra scaffolding logic and/or managed sources, inheriting its entry points.

The local CLI (`kalf`) stays a thin wrapper around podman with the images
above:

```
kalf create --runtime acme-go --eventtype com.amazonaws.s3.ObjectCreated foo_processor
kalf refresh   # podman run -v $(pwd):/src <runtime-image> /bin/scaffold /src
kalf build     # podman build -f Containerfile.function (with ARGs from above)
```

On the cluster, the same contract maps onto the CRs: the Runtime CR
specifies the scaffold/build image(s), the base runtime image and scaffold
parameters; the Function CR only specifies the runtime reference and the
scaffold configuration (e.g. eventtype) - never any image versions.

