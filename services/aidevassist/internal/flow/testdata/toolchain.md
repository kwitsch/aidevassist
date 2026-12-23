# Plan: broken toolchain

## Global Constraints

- Standard library only.

## Verification toolchain

- Setup: none
- Test: `go test ./...`
- Lint: not decided
- Format check: `dprint check <files>`

### Task 1: Parser

Reads the file.

## Machine-readable tasks

```json
[{"id": 1, "title": "Parser", "files": ["plan.go"], "consumes": [], "produces": [], "complexity": "standard"}]
```
