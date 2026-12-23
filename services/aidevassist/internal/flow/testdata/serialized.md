# Plan: a name nobody produces

## Global Constraints

- Standard library only.

## Verification toolchain

- Setup: none
- Test: `go test ./...`
- Lint: `go vet ./...`
- Format check: `dprint check <files>`
- Coverage: none

### Task 1: Parser

Reads the file.

### Task 2: Waves

Computes the waves.

## Machine-readable tasks

```json
[
  {"id": 1, "title": "Parser", "files": ["plan.go"], "consumes": [], "produces": [], "complexity": "standard"},
  {"id": 2, "title": "Waves", "files": ["waves.go"], "consumes": ["LoadPlan"], "produces": [], "complexity": "standard"}
]
```
