package bytebufferpool

import (
	"math/rand"
	"reflect"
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
