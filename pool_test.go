package bytebufferpool

import (
	"math/rand"
	"reflect"
	"sync"
	"testing"
	"time"
)

// Get and Put read these fields all the time. If they share a cache line with
// the counters, then every update of a counter slows down all the CPUs.
func TestPoolLayout(t *testing.T) {
	const cacheLineSize = 64

	pool := reflect.TypeOf(&Pool{}).Elem()
	calls, _ := pool.FieldByName("calls")
	for _, name := range []string{"pool", "defaultSize", "maxSize"} {
		f, _ := pool.FieldByName(name)
		end := f.Offset + f.Type.Size()
		if calls.Offset < end+cacheLineSize {
			t.Errorf("%s ends at offset %d, which is less than %d bytes before calls at offset %d",
				name, end, cacheLineSize, calls.Offset)
		}
	}
}

func TestGetDefaultSize(t *testing.T) {
	p := Pool{defaultSize: 1024}
	if n := cap(p.Get().B); n != 1024 {
		t.Fatalf("unexpected capacity of a new byte buffer: %d. Expecting 1024", n)
	}
}

func TestPutRetention(t *testing.T) {
	for _, tt := range []struct {
		name     string
		length   int
		capacity int
		kept     bool
	}{
		{"nil", 0, 0, true},
		{"capacity within the limit", 100, 8192, true},
		{"payload within the limit, grown by append", 8000, 9472, true},
		{"payload at the limit, capacity at twice the limit", 8192, 16384, true},
		{"capacity over twice the limit", 100, 16385, false},
		{"payload over the limit", 8193, 9472, false},
	} {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			p := Pool{maxSize: 8192}
			if kept := comesBack(&p, tt.length, tt.capacity); kept != tt.kept {
				t.Fatalf("unexpected kept=%v for length=%d, capacity=%d. Expecting %v", kept, tt.length, tt.capacity, tt.kept)
			}
		})
	}
}

// Putting nil is a mistake of the caller. It must cause a panic, which the caller
// may recover from, and must not crash the program.
func TestPutNil(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatalf("expecting a panic")
		}
	}()
	var p Pool
	p.Put(nil)
}

// Put records only one of 31 calls. No size may be favored, no matter how many
// times a buffer is used before it is dropped, and in which order sizes repeat.
func TestPutRecordsFairSample(t *testing.T) {
	const calls = 31 * 1200 // too few for a calibration, which resets the counters

	for _, usesPerBuffer := range []int{1, 3, 20, calls} {
		for _, tt := range []struct {
			sizes []int
			small uint32
			large uint32
		}{
			{[]int{100}, 1200, 0},
			{[]int{100, 1000}, 600, 600},
			{[]int{100, 100, 1000}, 800, 400},
			{[]int{100, 100, 100, 1000}, 900, 300},
		} {
			var p Pool
			var b *ByteBuffer
			for i := 0; i < calls; i++ {
				if i%usesPerBuffer == 0 {
					b = &ByteBuffer{B: make([]byte, 1000)}
				}
				b.B = b.B[:tt.sizes[i%len(tt.sizes)]]
				p.Put(b)
				p.pool.Get() // keep using b instead
			}
			small, large := p.calls[1], p.calls[4] // up to 128 and up to 1024 bytes
			if !isClose(small, tt.small) || !isClose(large, tt.large) {
				t.Errorf("unexpected number of recorded calls for sizes=%d, usesPerBuffer=%d: %d small, %d large. Expecting about %d and %d",
					tt.sizes, usesPerBuffer, small, large, tt.small, tt.large)
			}
		}
	}
}

// isClose returns true if n is within 5% of expected.
func isClose(n, expected uint32) bool {
	return n*100 >= expected*95 && n*100 <= expected*105
}

// comesBack returns true if p hands out a byte buffer with the given length
// and capacity again after the buffer has been put to p.
//
// It makes several attempts, since sync.Pool may drop any buffer. It drops
// every fourth one on purpose under the race detector.
func comesBack(p *Pool, length, capacity int) bool {
	for i := 0; i < 20; i++ {
		b := &ByteBuffer{}
		if capacity > 0 {
			b.B = make([]byte, length, capacity)
		}
		p.Put(b)
		if p.Get() == b {
			return true
		}
	}
	return false
}

func TestIndex(t *testing.T) {
	testIndex(t, 0, 0)
	testIndex(t, 1, 0)

	testIndex(t, minSize-1, 0)
	testIndex(t, minSize, 0)
	testIndex(t, minSize+1, 1)

	testIndex(t, 2*minSize-1, 1)
	testIndex(t, 2*minSize, 1)
	testIndex(t, 2*minSize+1, 2)

	testIndex(t, maxSize-1, steps-1)
	testIndex(t, maxSize, steps-1)
	testIndex(t, maxSize+1, steps-1)
}

func testIndex(t *testing.T, n, expectedIdx int) {
	idx := index(n)
	if idx != expectedIdx {
		t.Fatalf("unexpected idx for n=%d: %d. Expecting %d", n, idx, expectedIdx)
	}
}

func TestPoolCalibrate(t *testing.T) {
	for i := 0; i < steps*calibrateCallsThreshold; i++ {
		n := 1004
		if i%15 == 0 {
			n = rand.Intn(15234)
		}
		testGetPut(t, n)
	}
}

func TestPoolCalibratedSizes(t *testing.T) {
	for _, tt := range []struct {
		largePercent int // the share of 8000 byte payloads, the others have 100 bytes
		defaultSize  uint32
		maxSize      uint32
	}{
		{0, 128, 128},
		{3, 128, 128},
		{10, 128, 8192},
		{40, 128, 8192},
		{60, 8192, 8192},
		{100, 8192, 8192},
	} {
		var p Pool
		for i := 0; p.maxSize == 0; i++ {
			n := 100
			if i%100 < tt.largePercent {
				n = 8000
			}
			bb := p.Get()
			bb.B = resize(bb.B, n)
			p.Put(bb)
		}
		if p.defaultSize != tt.defaultSize || p.maxSize != tt.maxSize {
			t.Errorf("unexpected defaultSize=%d, maxSize=%d for %d%% of large payloads. Expecting %d and %d",
				p.defaultSize, p.maxSize, tt.largePercent, tt.defaultSize, tt.maxSize)
		}
	}
}

// A goroutine may see that a counter has crossed the threshold, but get to
// calibrate only after another goroutine has done so and reset the counters.
func TestCalibrateAlreadyDone(t *testing.T) {
	p := Pool{defaultSize: 1024, maxSize: 1024}
	p.calls[1] = 3 // recorded after the counters have been reset

	p.calibrate(4)

	if p.defaultSize != 1024 || p.maxSize != 1024 {
		t.Errorf("unexpected defaultSize=%d, maxSize=%d set from 3 calls. Expecting 1024 and 1024", p.defaultSize, p.maxSize)
	}
	if p.calls[1] != 3 {
		t.Errorf("unexpected number of recorded calls: %d. Expecting 3", p.calls[1])
	}
	if p.calibrating != 0 {
		t.Errorf("the pool cannot be calibrated any more")
	}
}

func TestCalibrateDoesNotAllocate(t *testing.T) {
	var p Pool
	n := testing.AllocsPerRun(100, func() {
		p.calls[4] = calibrateSamplesThreshold + 1
		p.calibrate(4)
	})
	if n != 0 {
		t.Fatalf("unexpected number of allocations per calibration: %v. Expecting 0", n)
	}
}

func TestPoolDropsLargeBuffersOnceUnused(t *testing.T) {
	var p Pool

	getPutUntilCalibrated(&p, 8000)
	if !comesBack(&p, 100, 9472) {
		t.Fatalf("a buffer for 8000 bytes was dropped, while such payloads are common")
	}

	getPutUntilCalibrated(&p, 100)
	if comesBack(&p, 100, 9472) {
		t.Fatalf("a buffer for 8000 bytes was kept, while all the payloads have 100 bytes")
	}
}

func TestPoolCalibrateConcurrent(t *testing.T) {
	var p Pool
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			getPutUntilCalibrated(&p, 1000)
		}()
	}
	wg.Wait()

	if p.defaultSize != 1024 || p.maxSize != 1024 {
		t.Fatalf("unexpected defaultSize=%d, maxSize=%d. Expecting 1024 and 1024", p.defaultSize, p.maxSize)
	}
}

// getPutUntilCalibrated uses p for payloads of n bytes, until its sizes depend
// only on them. This takes two calibrations, since the first one may include
// calls recorded before. The third round is a margin: under the race detector
// sync.Pool drops buffers at random, so the number of recorded calls varies.
func getPutUntilCalibrated(p *Pool, n int) {
	for i := 0; i < 3*calibrateCallsThreshold; i++ {
		bb := p.Get()
		bb.B = resize(bb.B, n)
		p.Put(bb)
	}
}

func TestPoolVariousSizesSerial(t *testing.T) {
	testPoolVariousSizes(t)
}

func TestPoolVariousSizesConcurrent(t *testing.T) {
	concurrency := 5
	ch := make(chan struct{})
	for i := 0; i < concurrency; i++ {
		go func() {
			testPoolVariousSizes(t)
			ch <- struct{}{}
		}()
	}
	for i := 0; i < concurrency; i++ {
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatalf("timeout")
		}
	}
}

func testPoolVariousSizes(t *testing.T) {
	for i := 0; i < steps+1; i++ {
		n := (1 << uint32(i))

		testGetPut(t, n)
		testGetPut(t, n+1)
		testGetPut(t, n-1)

		for j := 0; j < 10; j++ {
			testGetPut(t, j+n)
		}
	}
}

func testGetPut(t *testing.T, n int) {
	bb := Get()
	if len(bb.B) > 0 {
		t.Fatalf("non-empty byte buffer returned from acquire")
	}
	bb.B = allocNBytes(bb.B, n)
	Put(bb)
}

func allocNBytes(dst []byte, n int) []byte {
	diff := n - cap(dst)
	if diff <= 0 {
		return dst[:n]
	}
	return append(dst, make([]byte, diff)...)
}
