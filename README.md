# ZeloDroid

**A self-hosted, ARM-based virtual Android cloud-mobile platform with isolated profiles, persistent per-device state, Appium automation, CLI and REST API control, parallel execution, and per-profile storage.**

---

## What This Repository Is

This repository contains the complete design and execution blueprint for **ZeloDroid** — an isolated Android cloud-profile platform built on ARM64 Redroid. Anyone reading this for the first time should understand the following: the documentation is split into **five interlocking files**, and each file has a distinct role. A new developer, a project manager, or a future contributor can read this README and immediately know where to begin.

The five files are:

| # | File | Role | Who Reads It |
|---|---|---|---|
| 1 | `ZeloDroid_Windows_First_Product_Plan.md` | Commercial scope, delivery phases, licensing, Windows-first user experience | Product owners, business leads, engineering leads |
| 2 | `ZeloDroid_Technical_Backbone.md` | Anti-detect architecture, the 130-signal coverage matrix, and the Redroid build | Lead engineer, architect |
| 3 | `ZeloDroid_Execution_Playbook.md` | A 79-task build matrix with source types, dependencies, and verification criteria | Project manager, dev lead |
| 4 | `ZeloDroid_Apps_and_Automation_Addendum.md` | Apps Tab, CLI, REST API, automation, and evidence policy | Frontend and API developers |
| 5 | `ZeloDroid_Fleet_Engineering_Addendum.md` | Gateway and phone containers, virtual cable, identity injection, SLO framework, and P0 incident procedure | Backend and DevOps engineers |

**The recommended read order is 1 → 2 → 3 → 4 → 5.** Each file builds on the one before it, so a reader who skips ahead will miss important context.

---

## What ZeloDroid Is

ZeloDroid is a **subscription-based isolated Android cloud-profile platform**. It is designed for multi-profile management, Android app testing, Appium automation, and per-profile environment configuration. The platform runs on four layers:

- A **Windows-first application** that serves as the primary operator and admin console (built with Tauri 2 and React)
- A **Firebase web service** that handles license activation, user authentication, download distribution, documentation, and account services
- An **ARM64 Redroid runtime** that hosts isolated Android profiles on private servers or cloud workers
- A **control plane** written in Go, with PostgreSQL for state and a realtime event stream for operator dashboards

Each profile is a fully isolated Android environment. It has its own storage, its own network identity, its own device configuration, and its own encrypted state. Profiles are portable across servers through encrypted snapshots, so a customer can replace a physical server and continue from the last valid checkpoint.

---

## What Each File Contains

### File 1 — `ZeloDroid_Windows_First_Product_Plan.md`

**What it does:** This file defines what ZeloDroid is, commercially and operationally.

**What a reader will find inside:** Twenty-one sections that cover the executive product definition, target use cases, the profile isolation model, brand identity, high-level architecture diagrams, Firebase web-service routes, Windows operator and admin screens, the dual licensing model (client license and admin setup license), private ARM64 server mode, GitHub Actions 15-minute temporary mode, portable profile architecture, realtime state events, subscription and usage metering, the environment-configuration policy center, the six-layer isolation model, repository structure, technical stack, a Phase 0–9 roadmap, MVP acceptance criteria, and the final product statement.

**The key sections for developers are:** Section 6 (Windows app screens), Section 7 (licensing), Section 16 (technical stack), and Section 17 (the roadmap).

---

### File 2 — `ZeloDroid_Technical_Backbone.md`

**What it does:** This file holds the engineering architecture and the detection-signal coverage matrix.

**What a reader will find inside:** Seven parts that describe the Redroid anti-detect stack from top to bottom — Ubuntu host, network layer, Redroid runtime, root and hooking systems, the Play Integrity compatibility layer, and the application layer. The file then breaks the build into four technical phases (Host and Network, Container and Root, GPU and Sensors, Play Integrity compatibility). It also includes a three-table competitive comparison (MoreLogin, GeeLark, and the ZeloDroid stack), a **130-signal detection coverage matrix** across seven categories (Hardware, Software/OS, Network, Behavior, Account, Integrity, Advanced Forensic), maintenance protocols for attestation certificate lifecycle and behavioral shielding, and a verification checklist.

**The key sections for developers are:** Part 3 (Phases 1–4), Part 5 (the 130 signals), and Part 6 (maintenance protocols).

---

### File 3 — `ZeloDroid_Execution_Playbook.md`

**What it does:** This file translates the architecture into a buildable task list.

**What a reader will find inside:** Five parts that cover source classification (S1 through S5), **79 tasks (T-001 to T-079)** spread across nine categories (Frontend, Backend, Database, Runtime, Network, Module Integration, Configuration, Deployment, Documentation), seven integration sequences, a nineteen-row component-to-task cross-reference, and a sourcing policy summary.

**Each task includes:** A task ID, category, component name, source type, source detail (a repository URL, "AI assistant", or "manual engineer"), the steps required, the placement path in the repository, the dependencies, and a verification criterion.

**The source types are:**

- **S1** — AI-assisted generation (UI, backend, database, documentation)
- **S2** — A public open-source repository (cloned at a pinned version and integrated)
- **S3** — System administration (operating system, kernel, container, storage, network)
- **S4** — Cloud service provisioning (Firebase console, proxy provider console)
- **S5** — Manual engineering (calibration, tuning, certificate rotation)

**The key sections for developers are:** Part 2 (the task matrix), Part 3 (build sequences), and Part 4 (the cross-reference table).

---

### File 4 — `ZeloDroid_Apps_and_Automation_Addendum.md`

**What it does:** This file defines the operator-facing surfaces of the platform.

**What a reader will find inside:** Eleven parts that cover the Apps Tab (a curated social media library with 57 apps, a custom app upload area, and a per-profile app state panel), the automation surface (Appium workflows, three levels of parallel execution, and structured JSON and JUnit reports), snapshot, log, and evidence policy (three evidence modes), the CLI (eight command groups), the REST API (nine endpoint groups plus service-account key management), account binding, capability declaration, and purpose tagging, the device lease model with three parallel scopes and a parent-child run hierarchy, an **explicit exclusions section** (no ADB exposure, no physical-device connectors, no iOS support), an integration map, and five supplementary specifications (CLI script execution, auto-generated SDKs, a GitHub Actions CI example, profile storage layout, and a positioning clarification against browser-profile products).

**The key sections for developers are:** Part 5 (CLI), Part 6 (REST API), and Part 9 (the exclusions — this should be read before any code is written).

---

### File 5 — `ZeloDroid_Fleet_Engineering_Addendum.md`

**What it does:** This file provides the detailed fleet-orchestration engineering contract.

**What a reader will find inside:** Fifteen parts that cover the two-box model (gateway container and phone container connected by a point-to-point virtual cable), the control plane and data plane split, technology selection, component specifications (gateway container, phone container, orchestrator, and a full virtual-cable implementation with veth pairs and iptables rules), the Android version matrix alongside an **eleven-layer device identity schema** with validation rules, the network identity layer (egress types, DNS enforcement, geo consistency, and leak prevention tests), the parallel execution engine (resource model, rolling batch scheduler, watchdog, **snapshot strategy**, and warm pool), the CLI and API contract, test orchestration and evidence collection, security and isolation (including a **two-layer fail-closed model**), scalability and deployment topology (with a six-step **identity-injection procedure at container spawn**), resource planning with a host sizing table, failure modes and retry policy plus disaster recovery, observability with SLO/SLI definitions and a **P0 incident procedure**, the testing strategy, and a risks and vendor lock-in analysis.

**The key sections for developers are:** Part 3.4 (virtual cable), Part 4.2 (the eleven-layer identity schema), Part 10.3b (the identity-injection procedure), and Part 13.4 (SLO and P0 handling).

---

## How the Coding Will Happen

The build follows the **79-task matrix** in File 3. The work is organized into **ten phases**, and each phase delivers a working component before the next phase begins. A reader planning the build should treat these ten phases as the schedule.

### Phase 1 — Firebase Web Service
The team builds the landing page, the license request form, the login flow, the account portal, and the download page. The stack is React, TypeScript, Tailwind, Vite, and Firebase. This phase needs File 1 (Sections 5 and 7). It is built primarily through AI-assisted generation plus Firebase console configuration. The estimated time is three to five days.

### Phase 2 — Backend and Database Foundation
The team builds the PostgreSQL schema, the Go control-plane API skeleton, JWT-based authentication, and service-account support. This phase needs File 4 (Part 6) and File 5 (Parts 4.2, 7.2, and 7.5). It is built through AI-assisted generation. The estimated time is five to seven days.

Local setup, API contracts, and verification: [Control plane runbook](control-plane/README.md).

### Phase 3 — Licensing and Activation
The team builds client licensing and admin licensing, machine identity generation, the activation flow, and the revocation system. This phase needs File 1 (Section 7). It is built through AI-assisted generation. The estimated time is five to seven days.

### Phase 4 — Windows Desktop Application
The team builds the Tauri 2 desktop application with a Rust backend and React frontend, the activation screen, the profile dashboard, the admin console, and DPAPI integration. This phase needs File 1 (Section 6). It is built through AI-assisted generation. The estimated time is seven to ten days.

### Phase 5 — Worker Agent and Redroid Runtime
The team builds Ubuntu 24.04 host provisioning, kernel and binderfs setup, Docker installation, Redroid image pools for versions 11, 12, and 14, the veth-pair virtual cable, the iptables ruleset, and mTLS worker-to-control-plane communication. This phase needs File 5 (Parts 3, 4, 10.3a, and 10.3b) plus File 2 (Part 3). It is built through AI-assisted generation plus DevOps engineering. The estimated time is seven to ten days.

### Phase 6 — Module Integration
The team installs Zygisk-Next, LSPosed, Shamiko, Hide My Applist, DeviceSpoofLab-Magisk, TrickyStore, PlayIntegrityFork, Bipan, KeyCrawler, and the SwiftShader pipeline patch. This phase needs File 3 (Tasks T-046 through T-055) and File 5 (Part 10.3b). It is performed through public repository integration (S2) and manual calibration (S5). The estimated time is five to seven days.

A note about this phase: the community modules are all public and maintained, so the work here is cloning each repository at a pinned version and writing installation scripts. There is no need to regenerate equivalent code. The safe approach is to focus on the installation and configuration of the public modules rather than writing security-circumvention logic from scratch.

**Implementation status (2026-12-15):** Phase 6 core is verified on the ARM64 runner (latest run `49464143066`): pinned Magisk module stack, baked GMS/Play Store, HMA, DeviceSpoofLab, TrickyStore, PIF, six-step identity injection, audit, the **Mali-G710 GPU renderer** and six native sensors — **39 passed, 0 hard failures, 2 optional**. The in-house `zelosensor` remains frozen; sensor presence now comes from the Redroid 11 mock sensor HAL baked into the image. Remaining optional/owner-dependent items: SELinux (shared host kernel), step counter (mock HAL has none), real keybox attestation, HMA/Shamiko policy. See [Phase 6 scope, corrections and verification status](docs/phase-06/README.md).

### Phase 7 — Apps Tab, CLI, and REST API
The team builds the Apps Tab user interface, the social media library, the custom app upload area, Appium execution, evidence modes, the CLI with eight command groups, the REST API with nine endpoint groups, service-account key management, and structured reports. This phase needs File 4 (all eleven parts). It is built through AI-assisted generation. The estimated time is ten to twelve days.

**Implementation status (2026-12-19):** Phase 7 is complete for the owner-agreed scope. It includes the 57-title catalog with split-bundle install, signed APK/AAB upload, per-profile app state, Appium workflows and evidence modes, Python/JS script runs, snapshot export, eight-group Fleet CLI, REST parity (76 operations / 65 paths), JSON/JUnit reports, tenant-scoped S3 artifacts, and Windows Apps/Workflows tabs. Live native Windows end-to-end verification passed 9/9. Final ARM64 close-out run `50513615608` (commit `ce5bb9e`) passed all 13 tests, including AAB conversion, script execution and signed-fixture catalog install. The 57 publisher APK binaries remain operator-supplied deployment assets (owner-accepted 2026-12-19). See [Phase 7 status](docs/phase-07/STATUS.md) and [catalog sourcing](docs/phase-07/CATALOG.md).

### Phase 8 — Fleet Orchestration
The team builds the rolling batch scheduler, the warm pool strategy, snapshot creation and restore, the retry policy with geo re-validation, the watchdog, the two-layer fail-closed model, Prometheus metrics, and SLO alerts. This phase needs File 5 (Parts 6, 10, 12, and 13). It is built through AI-assisted generation. The estimated time is ten to twelve days.

**Implementation status (2026-12-21):** Phase 8 Steps 1–10 software and lab acceptance are complete. Final ARM64 run `50776365217` (commit `d054335`) passed the five-device 3613.13-second load with 1039/1045 successful sessions (99.43%), 50/50 sequential restores, 1000 distinct chaos sessions with zero observed leaks, cold boot p95 21.06s and snapshot restore p95 7.79s. Control API SLOs, lab uptime and artifact success passed. The owner accepted separate reporting of bulk encrypted snapshot-transfer latency and deferred physical multi-host/live production acceptance until deployment inputs are available. See [Phase 8 status and acceptance evidence](docs/phase-08/STATUS.md).

### Phase 9 — Security Hardening
The team implements RBAC, rate limiting, secret management, the audit log, Prometheus and Grafana dashboards, log redaction, backup automation, and a penetration-testing checklist. This phase needs File 5 (Part 9) and File 1 (Section 14). It is built through AI-assisted generation plus DevOps work. The estimated time is seven to ten days.

**Implementation status (2026-12-22):** Phase 9 Steps 1–13 are complete for the owner-agreed scope. Final ARM64 acceptance run `51025609200` (commit `ccf2425`) passed the control-plane regression (RBAC matrix, rate limits, audit immutability, MFA recovery + mutation gate, secretstore encryption, log redaction, Grafana drift guard, pentest auth-bypass) and artifact replication between pinned S3 fixtures. Subscription plans (7d/30d/90d) with web-portal owner issuance and dashboard key delivery are implemented; a local restore drill recovered the database in 5 seconds. Pen-test findings PT-01/PT-02 (privileged Redroid containers) are owner-accepted with mitigations. See [Phase 9 status](docs/phase-09/STATUS.md) and [pentest checklist](docs/phase-09/PENTEST-CHECKLIST.md). Firebase rules/web publication and production MFA enablement remain owner deployment actions.

### Phase 10 — Production Deployment
The team sets up the CI/CD pipeline, chaos tests, load tests, the disaster-recovery drill, release management, and the incident-response runbook. This phase needs File 5 (Parts 14 and 15) plus File 1 (Phase 9). It is built through AI-assisted generation, DevOps work, and manual verification. The estimated time is seven to ten days.

---

## Timeline Estimate

A reader planning resources should consider three scenarios:

- **One full-time solo developer** — approximately twelve to fifteen weeks for the full build
- **One part-time solo developer** — approximately six to nine months
- **A team of two to three developers working in parallel** — approximately eight to twelve weeks

These estimates assume a working development environment on day one and no long interruptions.

---

## How AI Assistance Fits In

The build uses a **source-typed approach** so that every piece of work has a clear owner:

- **AI-assisted generation (S1)** covers UI, backend, database, documentation, and configuration schemas. Engineering leads should review the generated code as normal code-review work.
- **Public-repository integration (S2)** covers every Android module. Each module is cloned at a pinned tag or commit hash and integrated. This keeps the build reproducible and lets the upstream project carry the maintenance burden.
- **System administration (S3)** covers the operating system, kernel, container runtime, storage, and network configuration. A DevOps engineer performs this work.
- **Cloud service provisioning (S4)** covers the Firebase console and proxy provider consoles. The team provisions these in the console and records the result as configuration files in the repository.
- **Manual engineering (S5)** covers sensor calibration, locale and carrier tuning, and attestation certificate rotation. These tasks require a human engineer with domain expertise because the values do not generalize from a prompt.

**Build order rule:** AI-assistable work comes first, community module integration comes second, calibration comes third, and deployment plus monitoring wrap the build at the end. No profile is considered production-ready until every S5 calibration task has passed its verification step.

A reader who plans to use an AI coding assistant should note that most of the codebase (Frontend, Backend, Database, and Documentation) is standard application code and can be built directly with any general-purpose assistant. The **module integration phase** is the only phase where extra care is warranted, and the safe approach there is to ask the assistant for scripts that clone and install public repositories at pinned versions rather than asking it to write security-circumvention logic from scratch. The community modules are all public and versioned, so integration is straightforward installation work.

---

## Prerequisites

Before starting, the team will need the following.

**Hardware:**

- A Windows 11 development machine for the Windows client and control-plane work
- An ARM64 Linux server (Hetzner, AWS Graviton, Oracle A1, or a local ARM board) for Redroid testing
- Optionally, an Android phone to use as a reference for identity profiles

**Software on the local machine:**

- Go 1.22 or later
- Node.js 20 or later
- Rust 1.75 or later (for Tauri)
- PostgreSQL 16 or later
- Docker 24 or later
- Git 2.40 or later

**Accounts (free tiers are available for the first three):**

- Firebase for authentication, hosting, and Firestore
- GitHub for the repository, Actions, and releases
- Cloudflare for DNS and Tunnel (optional, needed only for the cloud phase)
- A proxy provider (paid, needed only when live egress testing begins)

---

## Repository Security Rules

This repository is **private**. The team should follow these rules without exception:

- **Never commit** proxy credentials, `keybox.xml`, `p256.key`, API keys, or production secrets
- **Add the following to `.gitignore`:** `secrets/`, `.env`, `.env.*`, `*.key`, `*.pem`, `*.p12`, `keybox.xml`, `p256.key`, `logs/`, and `*.log`
- **Enable two-factor authentication** on every GitHub account that has access
- **Limit collaborators** to trusted engineers only
- **Rotate** any credentials that are accidentally committed

These rules exist because a single leaked secret in a private repository can compromise the entire fleet once it reaches production.

---

## Quality Gates and Service Level Objectives

Every task in the build matrix has a **verification criterion**. Across the project, the following gates apply:

1. Every S2 integration points to a **pinned commit hash or a tagged release** — never `main` or `latest`.
2. Every task must pass its verification step before any dependent task starts.
3. Every commit that touches a Module Integration or Configuration task includes a one-line changelog entry (either the upstream version or the calibration profile version).
4. Every periodic maintenance job produces machine-readable output that the operations team can inspect.
5. **Coverage regressions** — any task that previously passed verification and now fails — block the release pipeline until the issue is resolved.

The **service level objectives** that the production system is expected to meet are:

- Session success rate at or above **99%**
- Snapshot boot p95 below **15 seconds**
- Cold boot p95 below **90 seconds**
- API latency p99 below **500 milliseconds**
- Platform uptime at or above **99.9%**
- **Network identity consistency of zero leaks in production** — any leak is treated as a P0 incident and triggers the rollback procedure documented in File 5, Part 13.4

---

## How to Use This Repository

A reader who is about to start work should follow this order:

1. **Read the Product Plan first** to understand the commercial scope and the delivery phases.
2. **Read the Technical Backbone next** to understand the architecture and the 130-signal coverage.
3. **Read the Execution Playbook third** to understand the 79 tasks and their dependencies.
4. **Read the Apps Addendum fourth** to understand the operator surfaces, including the explicit exclusions in Part 9.
5. **Read the Fleet Engineering Addendum fifth** to understand the orchestration layer in full depth.
6. **Begin with Phase 1** of the build — the Firebase Web Service.
7. **Follow the ten-phase build order** and do not skip ahead. Each phase is designed to deliver a working component that the next phase depends on.

For each build phase, the engineer should attach the specific files listed in the phase description to the AI coding session and read the relevant sections before writing any code.

---

## License

This repository is private and proprietary. All rights reserved.

---

## Contact

For questions about the architecture, the build sequencing, or the scope decisions, open an issue in this repository or contact the project owner directly.

---

**Implementation status:** The Phase 1 Spark portal and local provisioning issuer are in use under the [Phase 1 scope and exceptions](docs/phase-01-firebase/SCOPE.md). The [local control plane](control-plane/README.md) has verified real Firebase identity exchange and Phase 3 staging activation and machine replacement. The [Phase 4 desktop shell](android-fleet-admin-client/README.md) is in development; Windows activation remains pending. Installer delivery is not part of the product.
