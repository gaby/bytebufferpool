package bytebufferpool

import (
	"sync"
	"sync/atomic"
)

const (
	minBitSize = 6 // 2**6=64 is a CPU cache line size
	steps      = 20

	minSize = 1 << minBitSize
	maxSize = 1 << (minBitSize + steps - 1)

	calibrateCallsThreshold = 42000
	maxPercentile           = 0.95

	// Put records only one of sampleInterval calls, since a shared counter
	// updated by every call is slow when many CPUs use the pool.
	//
	// The interval is prime to suit sizes that repeat in a cycle. With 32, for
	// example, only the small ones or only the large ones might be recorded
	// if they take turns.
	sampleInterval            = 31
	calibrateSamplesThreshold = calibrateCallsThreshold / sampleInterval
)

// Pool represents byte buffer pool.
//
// Distinct pools may be used for distinct types of byte buffers.
// Properly determined byte buffer types with their own pools may help reducing
// memory waste.
type Pool struct {
	// The sizes and counters are 32-bit, because 64-bit atomic operations
	// panic on 32-bit platforms unless the field is aligned to 64 bits.

	// Get and Put read these fields all the time.
	pool        sync.Pool
	defaultSize uint32
	maxSize     uint32

	// The fields below are updated while the pool is in use. Every update
	// makes the other CPUs reload the whole cache line, so keep the fields
	// above at least a cache line away.
	_ [64]byte

	calls       [steps]uint32
	calibrating uint32
	newBuffers  uint32
}

var defaultPool Pool

// Get returns an empty byte buffer from the pool.
//
// Got byte buffer may be returned to the pool via Put call.
// This reduces the number of memory allocations required for byte buffer
// management.
func Get() *ByteBuffer { return defaultPool.Get() }

// Get returns new byte buffer with zero length.
//
// The byte buffer may be returned to the pool via Put after the use
// in order to minimize GC overhead.
func (p *Pool) Get() *ByteBuffer {
	v := p.pool.Get()
	if v != nil {
		return v.(*ByteBuffer)
	}
	return &ByteBuffer{
		B: make([]byte, 0, atomic.LoadUint32(&p.defaultSize)),
	}
}

// Put returns byte buffer to the pool.
//
// ByteBuffer.B mustn't be touched after returning it to the pool.
// Otherwise data races will occur.
func Put(b *ByteBuffer) { defaultPool.Put(b) }

// Put releases byte buffer obtained via Get to the pool.
//
// The buffer mustn't be accessed after returning to the pool.
func (p *Pool) Put(b *ByteBuffer) {
	n := b.untilSample()
	*n--
	if *n <= 0 {
		p.sample(b)
	}

	// append may leave the buffer with more capacity than maxSize, even if the
	// data fits maxSize. Dropping the buffer would only make the next data of
	// this size grow another one, so allow for the extra capacity.
	maxSize := int(atomic.LoadUint32(&p.maxSize))
	if maxSize == 0 || (len(b.B) <= maxSize && cap(b.B) <= 2*maxSize) {
		b.Reset()
		p.pool.Put(b)
	}
}

// sample records the size of b if this Put call is the one to record.
func (p *Pool) sample(b *ByteBuffer) {
	n := b.untilSample()
	if *n < 0 {
		// This is the first Put call for b. New buffers start at different
		// points of the interval, so that every call is equally likely to be
		// recorded, even if its buffer is dropped soon after.
		*n = int8(atomic.AddUint32(&p.newBuffers, 1) % sampleInterval)
		if *n > 0 {
			return
		}
	}
	*n = sampleInterval

	idx := index(len(b.B))
	if atomic.AddUint32(&p.calls[idx], 1) > calibrateSamplesThreshold {
		p.calibrate(idx)
	}
}

// calibrate updates the sizes used by Get and Put after the number of recorded
// calls for the size with the given index has crossed the threshold.
func (p *Pool) calibrate(idx int) {
	if !atomic.CompareAndSwapUint32(&p.calibrating, 0, 1) {
		return
	}

	// Another goroutine may have calibrated the pool since the caller saw the
	// threshold crossed. The few calls recorded since then say nothing yet.
	if atomic.LoadUint32(&p.calls[idx]) > calibrateSamplesThreshold {
		p.updateSizes()
	}

	atomic.StoreUint32(&p.calibrating, 0)
}

func (p *Pool) updateSizes() {
	var calls [steps]uint32
	var callsSum uint32
	for i := range calls {
		calls[i] = atomic.SwapUint32(&p.calls[i], 0)
		callsSum += calls[i]
	}

	// Go from the most to the least used size until maxPercentile of the calls
	// are covered. The first size is the default one.
	var defaultSize, maxSize uint32
	maxSum := uint32(float64(callsSum) * maxPercentile)
	callsSum = 0
	for i := 0; i < steps && callsSum <= maxSum; i++ {
		idx := 0
		for j := range calls {
			if calls[j] > calls[idx] {
				idx = j
			}
		}
		callsSum += calls[idx]
		calls[idx] = 0

		size := uint32(minSize) << uint(idx)
		if i == 0 {
			defaultSize = size
		}
		if size > maxSize {
			maxSize = size
		}
	}

	atomic.StoreUint32(&p.defaultSize, defaultSize)
	atomic.StoreUint32(&p.maxSize, maxSize)
}

func index(n int) int {
	n--
	n >>= minBitSize
	idx := 0
	for n > 0 {
		n >>= 1
		idx++
	}
	if idx >= steps {
		idx = steps - 1
	}
	return idx
}
