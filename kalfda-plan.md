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

TODO: How does the scaffolding and building really works?
Perhaps the Runtime is just two Containerfiles (one for scaffolding and one for building, or perhaps to ensure consistency, the scaffolding is a necessary part of building?), with some runtime contract on the images used (e.g. an executable /bin/scaffold that would expect a workdir with the function sources would apply the current scaffolding? (updating the go.mods/pom.xmls with current versions and the boilerplate code... ), where the build part would be independent, and expect a fully-scaffolded (or just plain buildable) source code.

The important thing is that the runtimes configuration be static enough, so that the actual security updates are all coming by the nature of just using current images (that are somehow used in the Runtime configuration) / and rebuilding whenever the images are updated.

Can we have 

Using registry.access.redhat.com/hi/go:latest for building the go sources, then some
vendor.com/kalfda-go-runtime image that contains the scaffolding logic (perhaps in source for, relaying on the registry.access.redhat.com/hi/go:latest to build it), 
and then then a registry.access.redhat.com/hi/core-runtime:latest to use as the final runtime image (into which a built binary is copied)


