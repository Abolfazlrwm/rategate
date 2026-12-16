# Benchmarks

Choose the path you want to measure before comparing numbers.

| Question | Test | What it includes |
| --- | --- | --- |
| What does a limiter operation cost? | [Algorithm benchmarks](../internal/algorithms/bench_test.go) | Algorithm and in-memory state, no HTTP |
| What does the handler add? | `BenchmarkHTTPServer_CheckParallel` | Gin, middleware, JSON, limiter and the memory store, no socket |
| What does a local client see? | `TestEndToEnd_RPS` | The HTTP client, TCP loopback and the server, with the memory store |

The last two live in [the server benchmark file](../internal/server/bench_test.go).
None of these runs measures Redis or a production network.

## How to run

Run from the repository root. The first command prints the algorithm results
without replacing the checked-in snapshot. The second skips normal tests;
the third runs the loopback test once without using the test cache.

```bash
go test -run '^$' -bench=. -benchmem ./internal/algorithms/
go test -run '^$' -bench '^BenchmarkHTTPServer_CheckParallel$' -benchmem ./internal/server/
go test -run '^TestEndToEnd_RPS$' -count=1 -v ./internal/server/
```

## Algorithm micro-benchmarks

[Raw output](../benchmarks/latest.txt) from Linux/amd64 on an Intel Xeon.
The `-2` suffix records `GOMAXPROCS=2`, not the physical core count. In
parallel benchmarks, `ns/op` is elapsed time divided by completed operations
across workers. It is neither per-core throughput nor a latency percentile.

| Benchmark | ns/op | B/op | allocs/op |
| --- | ---: | ---: | ---: |
| `TokenBucket_CheckSingleKey` | 40.47 | 0 | 0 |
| `TokenBucket_CheckDistinctKeys` | 619.7 | 128 | 3 |
| `TokenBucket_CheckParallel` | 53.84 | 0 | 0 |
| `SlidingWindow_CheckSingleKey` | 153.5 | 0 | 0 |
| `SlidingWindow_CheckDistinctKeys` | 1971 | 2242 | 4 |
| `SlidingWindow_CheckParallel` | 175.4 | 0 | 0 |
| `SlidingWindow_ApproxCheckParallel` | 60.57 | 0 | 0 |

`SingleKey` reuses one key. `DistinctKeys` includes map growth and allocations.
`Parallel` shares work across goroutines. Compare like with like on the same
machine, Go version and execution settings.

## End-to-end REST benchmark

`BenchmarkHTTPServer_CheckParallel` exercises the REST **handler** in-process.
It calls `ServeHTTP` with `httptest.NewRequest` and `httptest.NewRecorder`.
The response never crosses a socket. The output reports time and allocations
per operation, not a distribution of client latencies.

## End-to-end against a live server

`TestEndToEnd_RPS` starts an `httptest.Server`, drives it with 64 concurrent
workers for two seconds, and counts HTTP 200 responses. The log reports
achieved requests per second. The CPU-scaled assertion is a regression
check, not a performance guarantee. The test is skipped in short mode.

## Headline numbers for README

The previous 120,000 RPS and sub-5 ms p99 headline is not established by
the [recorded algorithm run](../benchmarks/latest.txt). The README quotes
only values that can be traced to that output.

For a separate HTTP workload, the [benchmark client](../cmd/rategate-bench/main.go)
distinguishes a **requested** rate from achieved RPS. Record the storage
backend, host, duration, concurrency and key count alongside the allowed,
denied and error counts and measured p99. Do not report a target rate as
successful requests per second.

## Memory footprint

- Idle `rategate-server` (memory store, no traffic): ~12MB RSS.
- Per tracked token-bucket key: ~48 bytes (state struct + map slot).
- Per tracked sliding-window key: ~`granularity * 16` bytes (default
  granularity 60 => ~960 bytes/key). Use the approximate mode for
  high-cardinality keys.

## Comparison with competitors (Phase 2)

A head-to-head harness against Stripe (ruby `stripe-ratelimiter`), Cloudflare
(token-bucket edge), and Upstash (Redis-based) is planned for v0.4.0. The
benchmark methodology and raw results will be published here at that time.
