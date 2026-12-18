# Branchgavel

Branchgavel chooses a compatible version of every reachable package from a local catalog. It emits a checked lockfile, a replayable proof of an incompatible request, or an indeterminate result when search reaches a configured limit.

Use it for an internal dependency catalog, a provisioning test, or a release plan that needs one instance of each package. It supports transitive and feature-gated dependencies. The CLI reads local metadata and produces JSON. Package fetching and installation are outside its workflow.

## Resolve and verify

Build with Go 1.25 or later on macOS or Linux.

~~~sh
go install ./cmd/branchgavel
branchgavel resolve -lock-only examples/catalog.json examples/request.json > studio.lock.json
branchgavel verify-lock examples/catalog.json examples/request.json studio.lock.json
~~~

The example requests Studio's export feature. That activates Views and its Palette dependency. The resulting lock includes Studio 2.0.0, Codec 2.1.0, Views 1.1.0 and Palette 1.2.0. An independent graph traversal checks every selected version and activated feature before the resolver returns.

## Trace a conflict

~~~sh
branchgavel resolve examples/catalog.json examples/conflict.json > conflict-result.json
branchgavel explain examples/catalog.json examples/conflict.json conflict-result.json
~~~

The first command returns status 1 and writes a proof. Its sources connect the root request to Legacy Import 1.0.0, which requires Codec ^3.0.0. The catalog contains no matching Codec release. The second command regenerates the input rules and checks the certificate before printing its sources.

## Plan a root upgrade

~~~sh
branchgavel resolve -lock-only examples/baseline.json examples/request.json > baseline.lock.json
branchgavel upgrade -allow-changes examples/baseline.json examples/catalog.json examples/request.json baseline.lock.json studio
~~~

The plan reports the old and new releases and features. It selects the highest feasible strictly newer Studio release under the original request. With `-allow-changes`, Codec can move to 2.1.0. The default keeps other baseline versions fixed when they remain reachable, so that stricter plan conflicts.

## Compare saved locks

~~~sh
branchgavel resolve -lock-only examples/baseline.json examples/request.json > old.lock
branchgavel resolve -lock-only examples/catalog.json examples/request.json > new.lock
branchgavel diff-lock examples/baseline.json examples/request.json old.lock \
  examples/catalog.json examples/request.json new.lock
~~~

Each lock must match its own catalog and request. These can differ between snapshots. The example shows Codec moving from 1.5.0 to 2.1.0 and Studio from 1.0.0 to 2.0.0. The schema 1 report lists changed package versions and feature sets in package name order. Added packages have only `after`, removed packages only `before`. Equal selections yield `"changes": []`. This compares selections without solving or evaluating whether an upgrade is preferable. An invalid lock returns 1 with no report. Input and output errors return 64 and 74 respectively.

## Input and integration

Read [catalog, lock, and registry formats](docs/formats.md) for the exact range syntax and feature policy. Branchgavel can import representable normal dependencies from a saved npm packument. Its single-version model and lock schema are independent of npm, Cargo and Python package resolution.

`resolve` and `upgrade` return 0 for a verified result, 1 for an incompatibility, 2 for indeterminate, 64 for bad arguments or input, and 74 for an output error. They emit versioned reports unless `-lock-only` is set. `-work`, `-proof-steps` and `-timeout` adjust search limits. The [design notes](docs/design.md) describe propagation and why a failed attempt alone cannot establish a conflict.

## Verify the implementation

~~~sh
go test ./...
go vet ./...
GOMAXPROCS=1 go test -p=1 -run '^$' -bench BenchmarkResolution -benchmem -benchtime 10x -count 5
~~~

Benchmarks cover a 96-package chain, a conflicting diamond, and a case that backjumps over an unrelated package choice. They measure normalization, search and proof or lock validation on deterministic in-memory catalogs.
