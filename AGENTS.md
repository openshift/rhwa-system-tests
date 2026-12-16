# AGENTS.md

This file provides guidance to all coding agents working in this repository.

## Coding Agent Guidelines

See [SKILLS.md](.agents/SKILLS.md) for the full behavioral guidelines that apply to all code written or reviewed here.

See [docs/TESTCASES/AGENTS.md](docs/TESTCASES/AGENTS.md) for the requirements and expectations of a test case — required document sections, spec conventions, and the review checklist. Read it before writing or modifying a test case document or a Ginkgo spec. [docs/TESTCASES/README.md](docs/TESTCASES/README.md) covers the directory layout, naming, authoring workflow, and status values.

## Project Conventions for Agents

- **Assert system behavior.** Test assertions must check externally observable system behavior. Use custom resource conditions, status fields, Kubernetes events, node state, reboot results, or workload operation. Do not use log messages or log parsing to determine whether a test passes or fails. Use a log assertion only when no other check can establish the required behavior. Document why no alternative exists in the test case document.
- **Keep the repository root clean.** Do not add new files to the root unless strictly required by a tool or standard (e.g. `go.mod`, `Makefile`, `LICENSE`). Documentation, guidelines, and agent-specific files belong in subdirectories.
- **No agent-proprietary directories or files.** Do not create tool-specific directories (e.g. `.claude/`, `.cursor/`) or files unless the tool itself requires it and there is no neutral alternative. Use `.agents/` for cross-agent content.
- **Prefer `AGENTS.md` over `CLAUDE.md`.** All project guidance goes in `AGENTS.md`. `CLAUDE.md` exists only as a redirect stub; do not add content to it.
- **Keep whitespace changes scoped.** Do not add or remove blank lines in code you are not otherwise modifying. In modified code, follow gofumpt, goimports, `wsl_v5`, and `nlreturn` rather than personal whitespace preferences. Run `make fmt` after Go changes; repository-wide formatting belongs in a dedicated mechanical change.
- **Keep straight-line code compact.** Do not insert blank lines between consecutive assignments, calls, or increments/decrements. Separators are allowed at comments, Ginkgo `By` steps, control-flow boundaries, returns, and inline callbacks. Use a comment or named step to mark a separate logical phase. `make lint-blanklines`, included in `make lint`, enforces the rule; `make fmt` removes violations.
  - **Common violation:** blank line between consecutive `Expect()` calls. Keep them together unless separated by a comment or `By()` step.
  - Example (correct):
    ```go
    Expect(listErr).ToNot(HaveOccurred())
    Expect(agentPods).ToNot(BeEmpty())
    agentPod := agentPods[0]
    ```
  - Example (lint failure):
    ```go
    Expect(listErr).ToNot(HaveOccurred())
    Expect(agentPods).ToNot(BeEmpty())
    
    agentPod := agentPods[0]  // ← lint error: blank line between simple statements
    ```
- **Add blank line before `return`, `break`, `continue`.** The `nlreturn` linter requires a blank line before control-flow statements unless they are the only statement in a block or immediately follow a comment/`By()` step.
  - Example (correct):
    ```go
    if err != nil {
        GinkgoWriter.Printf("Error: %v\n", err)
        
        return  // blank line before return
    }
    
    for _, item := range items {
        if item == target {
            
            break  // blank line before break
        }
    }
    ```
  - Example (lint failure):
    ```go
    if err != nil {
        GinkgoWriter.Printf("Error: %v\n", err)
        return  // ← nlreturn error: return with no blank line before
    }
    ```
  - Exception: single-statement blocks don't need the blank line:
    ```go
    if err != nil {
        return err  // OK: only statement in block
    }
    ```
- **Use descriptive variable names in loops.** The `varnamelen` linter flags short variable names (like `i`) in large scopes. Use descriptive names for loop indices when iterating over meaningful collections.
  - Example (correct):
    ```go
    for scIdx := range scList.Items {
        provisioner := scList.Items[scIdx].Provisioner
        // ...
    }
    ```
  - Example (lint failure):
    ```go
    for i := range scList.Items {  // ← varnamelen: 'i' is too short
        provisioner := scList.Items[i].Provisioner
    }
    ```
- **Remove unused function parameters.** The `unparam` linter detects parameters that are never used. Remove them or prefix with `_` if required by an interface.
  - Example: `func buildSpec(name, class string)` where `name` is never referenced should be `func buildSpec(class string)`

---

## Project Overview

**system-tests** (`github.com/medik8s/system-tests`) — E2E tests for all [medik8s](https://www.medik8s.io/) operators: FAR (Fence Agents Remediation), MDR (Machine Deletion Remediation), NHC (Node Health Check), NMO (Node Maintenance Operator), SNR (Self Node Remediation), SBR (Storage Based Remediation), and CUR (Customized User Remediation). Forked from [eco-gotests](https://github.com/rh-ecosystem-edge/eco-gotests). Uses Ginkgo v2 and requires a live OCP ≥4.13 cluster via `KUBECONFIG`.

## Commands

```bash
make new-testcase JIRA=RHWA-1834 # scaffold docs/TESTCASES/rhwa-1834.md from the template
make lint                        # golangci-lint version pinned in scripts/golangci-lint.sh
make fmt                         # apply gofumpt/goimports and compact straight-line spacing
make lint-blanklines              # check compact spacing without modifying files
make test                        # unit tests — no cluster needed
make vet                         # go vet all non-vendor packages
make deps-update                 # go mod tidy && go mod vendor
make install                     # deps-update + install ginkgo v2
make run-tests                   # execute test-runner.sh (requires ECO_TEST_FEATURES)
make sync-eco-goinfra            # bump eco-goinfra from medik8s fork (ECO_GOINFRA_BRANCH=main optional)
make build-docker-image          # build podman image system-tests:latest
```

### Running Tests Against a Cluster

```bash
export KUBECONFIG=/path/to/kubeconfig
export ECO_TEST_FEATURES="far-operator"        # space-separated suite dir names; "all" runs everything
export ECO_TEST_LABELS='operator:far && tier:smoke'   # Ginkgo label-filter expression (optional)
export ECO_TEST_VERBOSE=true                   # -vv output
export ECO_TEST_TRACE=true                     # full stack trace on failure
export ECO_DUMP_FAILED_TESTS=true              # dump cluster state on failure
export ECO_REPORTS_DUMP_DIR=/tmp/reports       # default: /tmp/reports
export ECO_IS_DOWNSTREAM=false                       # optional; default true. false = upstream Quay main
make run-tests
```

### Running a Single Suite Directly

```bash
ginkgo -v ./tests/far-operator/...
ginkgo -v --label-filter="operator:far && tier:smoke" ./tests/far-operator/...
```

### Unit Tests Only

```bash
UNIT_TEST=true go test -v ./tests/internal/...
make test
```

## Architecture

### Test Suite Layout

Every operator suite under `tests/<operator>/` follows this structure:

```
tests/<operator>/
  ├── <operator>_suite_test.go   # Ginkgo bootstrap: registers suite, JUnit report, JustAfterEach reporter
  ├── internal/
  │   └── <op>params/
  │       ├── const.go           # Label constant, replica counts, timeouts
  │       └── <op>vars.go        # Deployment names, reporter config (namespaces + CRDs to dump)
  └── tests/
      └── <feature>.go           # Test specs (NOT *_test.go — compiles into binary via suite import)
```

Test files under `tests/` are regular `.go` files (not `_test.go`). They are compiled into the test binary because the suite's `_suite_test.go` imports the `tests` package with a blank import (`_ "github.com/medik8s/system-tests/tests/<op>/tests"`).

### Initialization Chain

There is a two-layer init pattern used by dot imports:

1. `tests/internal/inittools` — base layer; exports `APIClient` and `GeneralConfig`. Reads `ECO_*` env vars and loads `tests/internal/config/default.yaml`. Skip-safe when `UNIT_TEST=true`.
2. `tests/internal/medik8sinittools` — medik8s layer; exports `APIClient` (same pointer) and `Medik8sConfig` (embeds `GeneralConfig` + reads `tests/internal/medik8sconfig/default.yaml`).

Test specs dot-import `medik8sinittools` to access `APIClient` and `Medik8sConfig` without a package prefix.

### Shared Internal Packages (`tests/internal/`)

| Package            | Purpose                                                                                                             |
| ------------------ | ------------------------------------------------------------------------------------------------------------------- |
| `inittools`        | Base init; global `APIClient`, `GeneralConfig`                                                                      |
| `medik8sinittools` | Medik8s-specific init; wraps inittools                                                                              |
| `medik8sconfig`    | `Medik8sConfig` struct — embeds GeneralConfig                                                                       |
| `medik8sparams`    | Shared constants: `OperatorNs = "openshift-workload-availability"`, `DefaultTimeout`, top-level `Label = "medik8s"` |
| `labels`           | Full label taxonomy constants (see below)                                                                           |
| `reporter`         | `ReportIfFailed()` — wraps k8sreporter to dump namespaces + CRDs on failure                                         |
| `config`           | `GeneralConfig` struct; reads YAML + `ECO_*` env vars via envconfig                                                 |

### Label Taxonomy

All `It`/`DescribeTable` specs should be labelled using constants from `tests/internal/labels`:

| Axis       | Examples                                                                                                           |
| ---------- | ------------------------------------------------------------------------------------------------------------------ |
| Operator   | `operator:far`, `operator:nhc`, `operator:snr`, `operator:mdr`, `operator:nmo`, `operator:sbr`, `operator:cur`     |
| Tier       | `tier:smoke`, `tier:acceptance`, `tier:resiliency`, `tier:upgrade`, `tier:interop`                                 |
| Frequency  | `frequency:presubmit`, `frequency:nightly`, `frequency:weekly`, `frequency:release`                                |
| Stability  | `stability:candidate` (presence = not yet stable) |
| Disruption | `disruption:destructive`, `disruption:nondestructive`                                                              |
| Component  | `component:controller`, `component:remediation`, `component:webhook`, `component:metrics`, `component:post-deploy` |
| Platform   | `platform:aws`, `platform:baremetal`, `platform:any`                                                               |
| Topology   | `topology:control-plane`, `topology:minimal-worker`, `topology:zero-worker`                                        |

Every **new** `It`/`DescribeTable` must include `labels.StabilityCandidate`. Do **not** put `stability:candidate` on specs that need a non-default workflow without a matching candidate lane (`tier:upgrade`, `tier:upgrade-operator`, `tier:upgrade-cluster`, `tier:fresh-install`, disconnected-only paths, etc.) — those stabilize outside the default candidate daily lane. `tier:interop` candidates are allowed and run in the dedicated interop candidate jobs.

CI routing for `stability:candidate`:
- **Stable presubmits/periodics** and **medik8s operator** jobs exclude them with `!stability:candidate`.
- **Exception:** jobs that select `tier:preview` (e.g. SBR block-per-node) leave candidates enabled.
- **Optional candidate PR jobs** (`e2e-*-candidate-aws` in `5.0-upstream`, plus `e2e-interop-candidate-aws`) select `stability:candidate` so a PR can validate new specs via `/test`.
- **Candidate dailies** (per-operator upstream + `e2e-interop-candidate-daily-aws`) select only `stability:candidate` for soak / promotion.

### Key Conventions

- Every new test ships as two artifacts in the same PR: a test case document `docs/TESTCASES/rhwa-<jira-id>.md` (run `make new-testcase JIRA=RHWA-<id>` to generate it from the [TEMPLATE.md](docs/TESTCASES/TEMPLATE.md) skeleton; [EXAMPLE.md](docs/TESTCASES/EXAMPLE.md) shows a finished one) and its Ginkgo spec. Existing specs need no backfilled document. Requirements: [docs/TESTCASES/AGENTS.md](docs/TESTCASES/AGENTS.md).
- Every `It`/`DescribeTable` spec must call `reportxml.ID("…")` to assign a test case ID.
- Document test steps with `By("description")` blocks inside each `It`.
- Use `Eventually`/`Consistently` with explicit timeout + poll interval from `<op>params`/`medik8sparams` — never `time.Sleep`.
- Gomega assertions belong only in test files, never in `internal/` packages.
- Always run `go mod vendor` after any dependency change.
- To update eco-goinfra: use the GitHub Actions "eco-goinfra-bump" workflow, or run `make sync-eco-goinfra` (pulls `github.com/medik8s/eco-goinfra` via a `replace`; import path stays `github.com/rh-ecosystem-edge/eco-goinfra`).
- CI gates: lint, `ECO_DRY_RUN=true` dry-run, unit tests. ≥2 reviewer approvals required to merge.

### Migrating Tests from Python (ocp-edge-auto)

When porting E2E tests from Python to Go, always read the **full Python implementation** before writing Go code -- not just the Polarion test plan:

1. Read the Python **test method body** (what it verifies)
2. Read **every helper function** the test calls -- the mechanism matters (e.g. Python uses SSH for kubelet stop/start; `oc debug` cannot work when kubelet is stopped)
3. Read the Python **teardown/cleanup** (often contains recovery logic absent from the Polarion plan)
4. Match the Python approach in Go -- if Python uses two SNR NHCs, use two SNR NHCs; don't substitute a different design

The Polarion test plan describes WHAT to verify. The Python code shows HOW. Follow both.

### Commit Message Format

```
<operator|infra|ci|readme>: <short summary (≤72 chars total)>
```

Examples: `far-operator: add CSV annotation test`, `infra: move timeout const to medik8sparams`, `ci: update golangci-lint version`. No capital letters, no internal test IDs in the title.
