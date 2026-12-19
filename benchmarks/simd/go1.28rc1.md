# Reverse geocoding with Go 1.28rc1

Measured on 2026-12-19 on Windows ARM64, Snapdragon X X126100, using native
ARM64 binaries and 128-bit hardware vectors. The host's default Go compiler
targets amd64, so all benchmark builds explicitly selected `GOARCH=arm64`
and `CGO_ENABLED=0`.

## Results

Times are medians in microseconds per operation. The first two timing columns
use unchanged `main` at `a89be63`. The next two use the same updated Go 1.28rc1
binary with SIMD disabled at runtime or selected automatically. The last
column gives heap bytes and allocations per operation for all four variants.

| Workload | Main 1.27.5 | Main 1.28rc1 | Updated scalar | Updated SIMD | B/op, allocs/op |
| --- | ---: | ---: | ---: | ---: | ---: |
| Long line, 1 km cutoff | 36.73 | 33.52 | 30.27 | 24.17 | 0, 0 |
| Long polygon, 1 km cutoff | 37.04 | 36.30 | 31.81 | 24.91 | 0, 0 |
| Full reverse near a large polygon | 134.1 | 126.9 | 119.9 | 128.8 | 312, 3 |
| Mixed reverse | 77.85 | 75.62 | 66.34 | 75.58 | 432, 4 |
| Address-only reverse | 65.23 | 61.44 | 55.09 | 60.35 | 432, 5 |
| Reverse near long OSM features | 49.57 | 42.42 | 34.65 | 45.21 | 365, 3 |
| Mixed forward | 10.91 | 11.25 | 10.53 | 11.25 | 844, 8 |

The two synthetic scans took **27.9% and 31.4% less time** than main on
1.28rc1 (both p < 0.001). Relative to the scalar mode of the same binary,
the reductions were **20.2% and 21.7%** (both p = 0.001). The filter uses
520 bytes of coordinate arrays on the stack for a full block. The allocation
measurements cover the Go heap and exclude stack space and the mapped file.

No end-to-end change reached statistical significance against main on
1.28rc1. The long-feature query median increased by 6.6% (p = 0.28). Only
six features qualified in this small extract. A separate eight-sample check
of 8, 64, 256 and 8,192 segments with a 1 km or unlimited cutoff had wide
timing intervals and no significant changes. These results describe warm
queries on one machine.

## Previous experiment

The `origin/simd` experiment at `d986c84` scanned fixed-width coordinates.
It was built with Go 1.27.5 and `GOEXPERIMENT=simd` and required a separate
import of the same PBF. Mixed reverse took 87.75 µs and address-only reverse
took 79.11 µs. Both used 432 B/op, as in the updated version. Mixed forward
search used 983 B/op and 9 allocations. The compact database on main already
reduced this to 844 B/op and 8 allocations, and reduced the file size from
4,720,293 to 3,481,390 bytes. Those savings predate this SIMD change.

## Method

The synthetic scans traverse an 8,192-segment ring. The full reverse benchmark
uses 128 points near its edge. The real workloads use the same verified
17,613-feature database for all four current-format variants. The mixed
workloads sample 128 addresses across the file. The long-feature workload
queries near the first vertex of non-administrative features with more than
256 vertices on the first path. The old experiment used a different
long-feature sampler and was excluded from that comparison.

Input was the [Geofabrik Liechtenstein extract](https://download.geofabrik.de/europe/liechtenstein.html)
from OpenStreetMap contributors, 3,531,143 bytes, SHA-256
`86cc46e5b65d7bbb9f493abef930b4f22697d136460c4934c4a4fca1f9cc76eb`.
The latest extract changes over time. All five mixed-query JSON snapshots
matched byte for byte, including result order, scores and distances.

To compare with main, copy `geometry_benchmark_test.go` into a clean checkout
of `a89be63`. Build a test binary in each checkout with the desired
`GOTOOLCHAIN` (`go1.27.5` or `go1.28rc1`) using `go test -c -o bench.exe .`.
On Windows ARM64, set `$env:GOARCH = 'arm64'` before building. Run each binary
with the same database and change the snapshot output path for each variant.

```powershell
$env:GEOCODE_BENCH_DB = (Resolve-Path .cache/liechtenstein.db).Path
$env:GEOCODE_QUERY_SNAPSHOT = "$PWD/.cache/results.json"
.\bench.exe '-test.run=^TestQueryWorkloadSnapshot$'
.\bench.exe '-test.run=^$' '-test.bench=^Benchmark(GeometryTraversal|ReverseLongGeometry|ReverseRealLongFeatures|ReverseMixed|ReverseAddressMixed|SearchMixed)$' '-test.cpu=1' '-test.benchtime=350ms' '-test.benchmem'
```

Use `$env:GODEBUG = 'simd=0'` for the scalar control and clear it with
`Remove-Item Env:GODEBUG` for automatic selection. Rotate the starting build
each round for ten rounds and compare with `benchstat` from
`golang.org/x/perf` at `v0.0.0-20261009192801-be2c69fb417e`. Database opening,
sample selection and warmup are outside the timed loops.
