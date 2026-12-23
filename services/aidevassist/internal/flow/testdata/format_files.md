# Plan: format command for the whole repository

## Global Constraints

- Standard library only.

## Verification toolchain

- Setup: none
- Test: `go test ./...`
- Lint: `go vet ./...`
- Format check: `dprint check`
- Coverage: none

### Task 1: Parser

Reads the file.

## Machine-readable tasks

```json
[{"id": 1, "title": "Parser", "files": ["plan.go"], "consumes": [], "produces": [], "complexity": "standard"}]
```
