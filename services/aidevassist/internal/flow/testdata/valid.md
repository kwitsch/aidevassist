# Plan: valid example

**Goal:** Show every part that the command reads.

## Global Constraints

- Standard library only.
- Keep `<files>` & quotes as written.

## Verification toolchain

- Setup: `pnpm install --frozen-lockfile`, then `pnpm -r build` (source: package.json)
- Test: `go test ./...` (framework: go test; source: go.mod)
- Lint: `go vet ./... && golangci-lint run` (tool: golangci-lint)
- Format check: `dprint check --allow-no-files <files>` (tool: dprint)
- Coverage: none (tool: none; source: none)

### Task 1: Parser

Reads the file.

**Files:**

- Create: `plan.go`
- Test: `plan_test.go`

### Task 2: Waves

Shares no file with task 1.

**Files:**

- Create: `waves.go`
- Test: `waves_test.go`

### Task 3: Command

Uses the parser.

**Files:**

- Modify: `cmd/flow.go`
- Test: `cmd/flow_test.go`

## Machine-readable tasks

```json
[
  {"id": 3, "title": "Command", "files": ["cmd/flow.go (lines 1-20)"], "consumes": ["LoadPlan"], "produces": [], "complexity": "trivial"},
  {"id": 1, "title": "Parser", "files": ["plan.go", "plan_test.go"], "consumes": [], "produces": ["LoadPlan"], "complexity": "complex"},
  {"id": 2, "title": "Waves", "files": ["waves.go"], "consumes": [], "produces": ["assignWaves"], "complexity": "standard", "note": "ignored"}
]
```
