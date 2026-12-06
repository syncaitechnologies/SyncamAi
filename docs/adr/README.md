# Architecture decision records

Architecture decisions are immutable records: supersede an accepted ADR with a new ADR instead of rewriting its outcome. Proposed decisions may be edited until accepted.

| ADR | Decision | Status |
|---|---|---|
| [ADR-001](ADR-001-model-license.md) | Model and code licensing | Accepted for Apache-only development; legal gate for production |
| [ADR-002](ADR-002-monorepo.md) | Monorepo | Accepted |
| [ADR-003](ADR-003-event-backbone.md) | Event backbone taxonomy | Accepted |
| [ADR-004](ADR-004-edge-agent-go.md) | Go edge agent | Accepted |
| [ADR-005](ADR-005-mvp-engine-scope.md) | Twelve-engine MVP | Accepted |
| [ADR-006](ADR-006-retention.md) | Retention range and presets | Accepted |
| [ADR-007](ADR-007-seed-roles.md) | Five seed roles | Accepted |
| [ADR-008](ADR-008-composite-deployment.md) | Composite MVP deployables | Accepted |
| [ADR-009](ADR-009-supabase-cloudflare-mvp-backend.md) | Temporary Supabase + Cloudflare MVP backend | Accepted |
| [ADR-010](ADR-010-initial-super-admin-bootstrap.md) | Initial Super Admin bootstrap | Accepted; self-service clause superseded by ADR-016 |
| [ADR-011](ADR-011-identity-provider-lifecycle-delivery.md) | Identity-provider lifecycle delivery | Accepted |
| [ADR-012](ADR-012-free-prototype-runtime-access.md) | Restricted free prototype runtime access | Engineering decision; not GA approval |
| [ADR-013](ADR-013-mobile-three-feature-demo.md) | Mobile walkthrough for three AI workflows | Engineering decision; synthetic only |
| [ADR-014](ADR-014-real-phone-camera-prototype.md) | Real local phone camera and proposed three-feature prototype | Camera-capture decision; inference and biometric gates remain |
| [ADR-015](ADR-015-local-person-inference-bridge.md) | Development-only local person-inference bridge | Engineering decision; no production or biometric approval |
| [ADR-016](ADR-016-self-service-workspace-registration.md) | Self-service workspace registration with a 14-day trial | Accepted |
| [ADR-017](ADR-017-metered-live-view.md) | Metered live view per workspace | Accepted |
| [ADR-018](ADR-018-owner-admin-screen.md) | Owner admin screen for client plans and limits | Accepted |
| [ADR-019](ADR-019-feature-switches.md) | Feature switches for the owner and each client | Accepted |
| [ADR-020](ADR-020-anonymous-insights.md) | Anonymous visitor and table insights | Accepted |
| [ADR-021](ADR-021-insights-plan-feature.md) | Visitor and table insights as a plan feature | Proposed |
| [ADR-022](ADR-022-whatsapp-alerts.md) | WhatsApp alerts | Proposed |

Every ADR must state its operational and security consequences. ADR-001 remains a release blocker until legal approval is recorded.

