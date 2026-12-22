---
about: "hatua.dev/runner-otel is nested in the runner's directory: ./... stops at its go.mod, but gofmt in source/runner still reads it"
saw:
  - Makefile
  - .lydite/components.yml
  - source/runner/otel/go.mod
  - source/runner/otel/otel_test.go
---
- `./...` in source/runner does not reach source/runner/otel, so it is its own entry of `GO_MODULES` (`Makefile`) and its own go-test component (`.lydite/components.yml`); `gofmt -l .` run in source/runner reads it as well.
- The parked-run test (`source/runner/otel/otel_test.go`) uses runner API newer than the v0.1.0 that `source/runner/otel/go.mod` requires, so with `GOWORK=off` the module's tests compile only once toleo moves that require.
