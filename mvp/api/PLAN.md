# api — CRDs, label-import script, digest resolver

The contract layer everything else builds against. Schema freeze is
the long pole of the MVP: get this right first.

## Scope

1. **CRD schemas** (`build.kalfda.org` + `kalfda.org` groups):
   - `Runtime` (build.kalfda.org): streams, named inputs, build
     Containerfile path, `eventTypes`/`interfaces`/`modes` support
     lists, `kalfYamlSchemaVersions`, `fragmentSchemaVersion`,
     `requiredConfig`; status: `resolvedImages`, input history
   - `Extension` (build.kalfda.org): image, runtime compatibility
     (reference syntax incl. bare family names), eventtypes,
     `fragmentSchemaVersion`, `requiredConfig`; status: `resolvedImage`
   - `BuildSource` (build.kalfda.org): repository ref (claim or URL +
     authSecretRef), optional identity `branch`; status: observed
     kalf.yaml (runtime, extensions, interface, eventtypes, config
     contract), `sourceRevision`, conditions
   - `Build` (build.kalfda.org): managed + imported flavors, immutable
     after creation except status/labels; status: provenance (source
     revision, observed kalf.yaml, input digests, image digest,
     PipelineRun ref)
   - `Function` (kalfda.org): `sourceRef`, `buildRef`/
     `buildSelector`, `config`, `credentials`, `minScale`; status:
     roll log ring, resolved build/digest, conditions
   - `Trigger`, `InvocationMode`, `Credential` (kalfda.org)
2. **The attempt-set index**: Build labels
   (`build.kalfda.org/source`, `build.kalfda.org/input-set` — a stable
   hash of the resolved input digest set) enabling the "no attempt
   exists for (source revision, input digests)" lookup without scans.
3. **Label-import script** (replaces the importer controller in MVP):
   read OCI labels from a toolkit/extension image manifest, emit the
   Runtime/Extension CR YAML, `oc apply`. Validates stream-name
   mangling and `default: true` (exactly one per family).
4. **Digest resolver controller**: watch Runtime/Extension CRs,
   resolve tag refs to digests into status, keep last-N input history,
   poll backstop (15 min default). Digest-pinned spec refs pass
   through untouched.
5. **Stream name mangling decision** — must be final before schema
   freeze. The plan's `:`/`.`→`-` mapping has the `vendor-go-2` family
   vs `vendor-go:2-1` collision; either accept the reserved-suffix
   rule with script-side rejection, or pick a collision-free mangling
   (e.g. doubled separator `--`). Unchangeable later.

## Out of scope

Importer *controller* (script only), signed-image verification at
import, registry webhooks (poll backstop suffices), Runtime/Extension
deletion semantics beyond "no finalizers" (per plan).

## Interfaces provided

- Go types / generated clients for all CRDs (shared module other
  components import)
- The label schema (documented) — runtimes and the CLI depend on it
- `kalfda.org/*` condition vocabulary

## Done criteria

- CRDs apply cleanly to an OpenShift cluster; RBAC for all consumers
- Script imports the PoC's vendor-go/quarkus-maven toolkits and aws/acme
  extensions, round-tripping the PoC's runtime.yaml/extension.yaml
  facts into CRs
- Resolver flips a tag; `status.resolvedImages` updates within one
  poll interval; history grows
- Attempt-set labels documented with a worked example

## Risks

- Mangling decision (above) — schedule the decision, not the debate
- Over-modeling: resist fields no MVP consumer reads (keep `modes`
  present but honor nothing)
