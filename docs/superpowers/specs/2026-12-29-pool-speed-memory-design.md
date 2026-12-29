# Faster, leaner buffer pool: design

Status: approved 2026-12-29.

## Why

The goal is to improve the speed and memory use of `bytebufferpool`. Measuring
the package on a 4-core machine turned up four problems:

1. **It gets slower as cores are added.** Every `Put` does an atomic add on one
   shared counter. Get+Put costs 17.5 ns on 1 core and 32.5 ns on 4, while a
   bare `sync.Pool` goes from 11.9 ns to 3.0 ns.
2. **It throws away buffers it meant to keep.** `calibrate` derives `maxSize`
   from payload lengths, but `Put` compares it with the capacity. `append` gives
   an 8000 B payload 9472 B of capacity, which is over the 8192 B limit, so the
   buffer is dropped every time. With 60% 100 B and 40% 8000 B payloads that
   costs 4.8 allocations and 13.7 KB per operation.
3. **It panics on 32-bit platforms.** Commit e58179e moved `sync.Pool` to the
   front of `Pool`, which leaves the 64-bit counters misaligned.
4. **It sometimes calibrates on almost no data.** A goroutine can win the
   `calibrating` guard just after another one finished and reset the counters.

## Goals

- Get+Put close to a bare `sync.Pool`, on one core and on many.
- No allocations in steady state for payloads within the calibrated limit.
- Works on 32-bit platforms again.

## Non-goals

- New public API.
- Changing how `Write*`, `Set*` or `ReadFrom` grow. Doubling in `Write` made the
  common no-growth path about 15% slower, and a larger first read in `ReadFrom`
  made tiny reads 4.5x slower.
- Changing the calibration policy (most used size class, 95th percentile).

## Anti-goals

- Hoarding: a buffer grown by an outlier payload must still be dropped.
- Raising the minimum Go version. It stays at 1.12.

## Approaches considered

How to keep the size statistics without a contended atomic on every `Put`:

| Approach | 1 core | 4 cores | `Pool` | Cost |
|---|---|---|---|---|
| **Hidden counter in `ByteBuffer` (chosen)** | 13.3 ns | 5.1 ns | 200 B | `ByteBuffer` grows from 24 to 32 B |
| Sharded counters | 15.4 ns | 6.2 ns | 1144 B | more memory per pool, still one atomic per `Put` |
| Sampling with `math/rand/v2` | 19.0 ns | 6.4 ns | 200 B | needs Go 1.22, slower on one core |
| Per-P statistics in a second `sync.Pool` | 26.1 ns | 6.8 ns | 240 B | slowest on one core |

The hidden counter changes the struct, so two kinds of code outside the package
no longer compile: `ByteBuffer{data}` without the field name, and conversions
between `ByteBuffer` and a separately declared `struct{ B []byte }`. fasthttp,
quicktemplate, fasttemplate and Fiber v2 and v3 have neither.

Correction after review: the approved text said that only `ByteBuffer{data}`
would break. A plain field would also have been visible to `reflect.DeepEqual`
and go-cmp, so buffers with equal contents could differ. That made the `CopyTo`
tests of older fasthttp versions, such as v1.55.0 and v1.75.0, fail now and then.
The counter is therefore kept in the padding of the struct, which neither of
them looks at.

This takes `unsafe`, so the package can no longer be used in the Yaegi
interpreter (Traefik plugins) or with GopherJS, and it refuses to compile for
AVR with TinyGo, where the struct has no padding. If that matters more than
speed on one core, sharded counters are the fallback: they change neither
`ByteBuffer` nor where the package runs.

## Design

- **Sampling.** `Put` records 1 in 31 calls. A counter in each `ByteBuffer` says
  when the next one is due. The interval is prime because a power of two would
  lock on to repeating patterns: a goroutine alternating small and large buffers
  would register only one of them. A buffer's first sample falls at a staggered
  point of the interval, so short-lived buffers are counted as often as
  long-lived ones. Calibration still covers about 42000 calls. Sampling adds
  some noise, so a size used by close to 5% of the calls may be left out in one
  calibration and included in the next.
- **Counter storage.** The counter is the byte after a blank byte field at the
  end of `ByteBuffer`. That byte is always padding, because the size of a struct
  is a multiple of its alignment. It is reached via `unsafe`, and the package does
  not compile if the padding is missing or the fields change.
- **Retention.** `Put` keeps a buffer if its capacity is within `maxSize`, or if
  its payload is and its capacity is at most twice `maxSize`. Requiring the
  payload to fit keeps outliers out of the pool.
- **Layout.** `sync.Pool` and the two sizes, which every call reads, come first.
  Then 64 bytes of padding, then the counters. Without the padding, small-buffer
  throughput on 4 cores drops from 4.4 to 7.8 ns. Counters and sizes are
  `uint32`, which needs no special alignment on 32-bit platforms.
- **Calibration.** After winning the guard, check again that the counter which
  triggered it is still over the threshold. Pick classes without allocating.

## Trade-off accepted

The pool now holds the large buffers it used to throw away, up to twice its
calibrated limit each.

## Verification

- A failing test first for the 32-bit crash, the dropped buffers, the biased
  sampling and the starved calibration.
- Tests on amd64 and 386, and with the race detector.
- Benchmarks in the repo for Get/Put (serial and parallel) and mixed sizes.
- The fasthttp, quicktemplate, fasttemplate and Fiber test suites, run against
  the result.
