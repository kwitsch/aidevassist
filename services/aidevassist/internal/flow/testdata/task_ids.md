# Plan: broken task ids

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

## Machine-readable tasks

```json
[
  {"id": 1, "title": "Parser", "files": ["plan.go"], "consumes": [], "produces": [], "complexity": "standard"},
  {"id": 0, "title": "Waves", "files": ["waves.go"], "consumes": [], "produces": [], "complexity": "standard"},
  {"id": 1, "title": "Command", "files": ["flow.go"], "consumes": [], "produces": [], "complexity": "standard"}
]
```
