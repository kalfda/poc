# git-plane — repository provisioning (promoted from git-poc/)

The independent git.kalfda.org operator: RepositoryClaim -> Repository,
plus the push-notification path. Deferrable in full — see "fallback"
at the end.

## Scope

1. **Promote git-poc/**: RepositoryClaim/Repository CRs, the
   in-cluster git server backend, clone-URL reporting into Repository
   status, observed `defaultBranch` (bare repo HEAD)
2. **BuildSource integration**: BuildSource accepts a
   `repositoryClaimRef`; the build-operator reads the observed
   default branch when no identity branch is declared
3. **Webhook -> operator endpoint**: the git server posts pushes to
   an operator-served, authenticated endpoint (shared secret / SA
   token), network-restricted to the git server's namespace.
   Hint-only: the operator re-reads actual refs and reconciles from
   observation; the webhook's claimed SHA is never trusted
4. **Push polling backstop** (new in MVP, unspecified in the plan):
   periodic ref re-read per Repository (e.g. 5 min) so a
   webhook-less or failed-webhook deployment still reconciles —
   mirroring the resolver's backstop philosophy: staleness delays
   detection, never correctness
5. **Fallback mode (MVP escape hatch)**: BuildSource with an external
   `url` + `authSecretRef` works with no git-plane at all — the spec
   supports it today. If timeline pressure hits, ship the walking
   skeleton on external repos and promote git-poc as the first
   post-MVP increment.

## Out of scope

GPG/public-key preconfiguration flows (SourceRepositoryClaim
Configuration), multiple git backends, PR/branch UI flows, repository
deletion cascades beyond owner refs.

## Interfaces consumed / provided

- Consumes: git-poc codebase; nothing from the build plane (the
  planes are deliberately independent)
- Provides: Repository CRs with clone URLs and default branch;
   the webhook hint to the build-operator's reconcile

## Done criteria

- RepositoryClaim -> Repository with a clone URL; `git push` works
   against the provisioned repo
- Push to the identity branch -> webhook -> build-operator reconcile
   within seconds; webhook killed -> polling backstop reconciles
   within its interval
- Forged webhook (wrong secret): rejected; replayed/valid-but-stale
   webhook naming a nonexistent SHA: no-op, no error surfaced
- Renaming the default branch does not redefine a BuildSource that
   pinned its identity branch
- External-URL BuildSource builds identically (fallback path green)

## Risks

- In-cluster git server operational maturity at fleet scale — MVP
  fleet is small; the external-URL fallback is the pressure valve
- Webhook secret management: keep it operator-namespace-local and
  document rotation
