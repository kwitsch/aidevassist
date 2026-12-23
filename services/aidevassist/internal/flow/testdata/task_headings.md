# Plan: headings differ from the block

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
  {"id": 3, "title": "Command", "files": ["flow.go"], "consumes": [], "produces": [], "complexity": "standard"}
]
```
