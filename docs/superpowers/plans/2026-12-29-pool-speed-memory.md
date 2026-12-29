# Faster, Leaner Pool Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Bring Get+Put close to a bare `sync.Pool`, stop the pool from dropping buffers it meant to keep, and fix the 32-bit panic.

**Architecture:** `Pool` keeps its calibration policy. A countdown in each `ByteBuffer` replaces the shared atomic on every `Put`, the retention rule allows for the capacity `append` adds, and the counters move to their own cache lines as `uint32`.

**Tech Stack:** Go standard library only.

**Spec:** `docs/superpowers/specs/2026-12-29-pool-speed-memory-design.md`

## Global Constraints

- Minimum Go version stays 1.12 (`go.mod` unchanged), so no signed shift counts, `atomic.Uint32` or `min`.
- No new exported names and no changed signatures.
- `Write*`, `Set*` and `ReadFrom` stay as they are.
- Calibration policy is unchanged: `defaultSize` is the most used size class, `maxSize` the largest class among the most used ones covering 95% of calls, over about 42000 calls.
- Tests must pass on amd64, on 386 and with `-race`, where `sync.Pool` drops a quarter of all puts on purpose.

## Review Focus

- A buffer that never came from `Get` is counted like any other (Task 4, lifetime 1).
- A buffer whose `B` was set to nil is accepted, and `Get` still returns a usable buffer (Task 3).
- After traffic shifts from large to small payloads, the large buffers leave the pool (Task 5).
- Many goroutines crossing the threshold together still produce the right sizes (Task 5).
- Payload sizes that repeat in a short cycle are all recorded in proportion (Task 4).

---

### Task 1: Benchmarks

**Files:** Create `pool_timing_test.go`

**Interfaces:** Produces `BenchmarkPoolGetPutSerial`, `BenchmarkPoolGetPutParallel`, `BenchmarkPoolMixedSizes`, `BenchmarkSyncPoolParallel`.

- [ ] **Step 1:** Write the benchmarks. Get/Put run for payloads of 64, 1024 and 65536 B, setting the length without copying. Mixed sizes write 60% 100 B and 40% 8000 B payloads in 128 B pieces and report allocations. `BenchmarkSyncPoolParallel` is the floor to compare with.
- [ ] **Step 2:** Run `go test -run '^$' -bench 'Pool' -count 6` and save the output outside the repo as the baseline.
- [ ] **Step 3:** Commit.

### Task 2: Layout and 32-bit support

**Files:** Modify `pool.go` (`Pool`, `Get`, `Put`, `calibrate`); test `pool_test.go`

**Interfaces:** Produces `Pool` fields `defaultSize, maxSize, calibrating uint32` and `calls [steps]uint32`.

- [ ] **Step 1:** Write `TestPoolLayout`: `calls` starts at least 64 bytes after the end of `maxSize`.
- [ ] **Step 2:** Run `go test -run TestPoolLayout .` and `GOARCH=386 go test .`. Expected: the first fails on the gap, the second panics with "unaligned 64-bit atomic operation".
- [ ] **Step 3:** Order the fields `pool`, `defaultSize`, `maxSize`, 64 bytes of padding, `calls`, `calibrating`. Switch counters and sizes to `uint32`. Say in comments why the order and the width matter, since a reorder caused the panic.
- [ ] **Step 4:** Run both commands again. Expected: PASS.
- [ ] **Step 5:** Commit.

### Task 3: Retention

**Files:** Modify `pool.go` (`Put`); test `pool_test.go`

**Interfaces:** Produces the test helper `comesBack(p *Pool, length, capacity int) bool`: puts a new buffer up to 20 times and reports whether `Get` ever returns it. A dropped buffer never can, and a kept one is missed 20 times in a row with negligible probability even under `-race`.

- [ ] **Step 1:** Write `TestPutRetention` with `p.maxSize = 8192`:

| length | capacity | comes back |
|---|---|---|
| 0 | 0 (nil `B`) | yes |
| 100 | 8192 | yes |
| 8000 | 9472 | yes |
| 8192 | 16384 | yes |
| 100 | 16385 | no |
| 8193 | 9472 | no |

- [ ] **Step 2:** Run it. Expected: the 8000/9472 and 8192/16384 rows fail.
- [ ] **Step 3:** In `Put`, keep the buffer if `maxSize == 0`, or `cap <= maxSize`, or `len <= maxSize && cap <= 2*maxSize`.
- [ ] **Step 4:** Run it. Expected: PASS.
- [ ] **Step 5:** Commit.

### Task 4: Sampling

**Files:** Modify `bytebuffer.go` (`ByteBuffer`), `pool.go` (`Put`, new `sample`); test `pool_test.go`

**Interfaces:** Produces `ByteBuffer.untilSample int32`, `Pool.newBuffers uint32`, `func (p *Pool) sample(b *ByteBuffer)`, `sampleInterval = 31`, `calibrateSamplesThreshold = calibrateCallsThreshold / sampleInterval`.

- [ ] **Step 1:** Write `TestPoolCalibratedSizes`, which pins the current policy: feed each mix until `maxSize` is set and compare. All 1000 B gives 1024/1024, 60% 100 B with 40% 8000 B gives 128/8192, 90/10 gives 128/8192, 97/3 gives 128/128. Expected: PASS before and after this task.
- [ ] **Step 2:** Write `TestPutRecordsFairSample`. For buffer lifetimes of 1, 3, 20 and 100000 puts, and size cycles `{100}`, `{100, 8000}`, `{100, 100, 8000}`, `{100, 100, 100, 8000}`, put 31*1200 buffers. Each class must have been recorded once per 31 calls, within 5%.
- [ ] **Step 3:** Run it. Expected: FAIL, 31 times too many recorded.
- [ ] **Step 4:** Implement. `Put` decrements `untilSample` and calls `sample` when it is not positive. A negative value means the buffer is new: set it to the next value of `newBuffers % sampleInterval` and return unless that is 0. Otherwise reset it to `sampleInterval`, count the size class, and calibrate above `calibrateSamplesThreshold`.
- [ ] **Step 5:** Run the whole suite. Expected: PASS.
- [ ] **Step 6:** Commit.

### Task 5: Calibration

**Files:** Modify `pool.go` (`calibrate`, `sample`; remove `callSize` and `callSizes`); test `pool_test.go`

**Interfaces:** Changes `calibrate()` to `calibrate(idx int)`, where `idx` is the size class that crossed the threshold.

- [ ] **Step 1:** Write `TestCalibrateSkipsWhenAlreadyDone`: with sizes 1024/1024 and 3 calls counted for 100 B, `calibrate` leaves sizes and counters alone and releases the guard. Write `TestCalibrateDoesNotAllocate` with `testing.AllocsPerRun`.
- [ ] **Step 2:** Run them. Expected: the sizes become 128/128, and allocations are above 0.
- [ ] **Step 3:** After winning the guard, return (releasing it) unless `calls[idx]` is still above the threshold. Replace the sort with repeatedly taking the most used remaining class from a local array.
- [ ] **Step 4:** Write `TestPoolRecalibratesDown` (8000 B traffic, then 100 B until `maxSize` is 128, after which a 9472 B buffer no longer comes back) and `TestPoolCalibrateConcurrent` (goroutines sharing one pool, all 1000 B, sizes end at 1024/1024).
- [ ] **Step 5:** Run the suite on amd64, 386 and with `-race`. Expected: PASS.
- [ ] **Step 6:** Commit.

### Task 6: Verify

- [ ] **Step 1:** Compare the benchmarks with the Task 1 baseline.
- [ ] **Step 2:** Run the suite with Go 1.12 if that toolchain can be downloaded.
- [ ] **Step 3:** Run the fasthttp, quicktemplate, fasttemplate, Fiber v2 and Fiber v3 suites with this module replaced in, and compare any failure with a run against v1.0.0.
- [ ] **Step 4:** Have a fresh reviewer read the branch. Fix what holds up.
- [ ] **Step 5:** Push.
