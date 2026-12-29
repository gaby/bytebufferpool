package bytebufferpool

import (
	"math/rand"
	"strconv"
	"sync"
	"testing"
)

var benchmarkPayloadSizes = []int{64, 1024, 65536}

func BenchmarkPoolGetPutSerial(b *testing.B) {
	for _, n := range benchmarkPayloadSizes {
		n := n
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			var p Pool
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				bb := p.Get()
				bb.B = resize(bb.B, n)
				p.Put(bb)
			}
		})
	}
}

func BenchmarkPoolGetPutParallel(b *testing.B) {
	for _, n := range benchmarkPayloadSizes {
		n := n
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			var p Pool
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					bb := p.Get()
					bb.B = resize(bb.B, n)
					p.Put(bb)
				}
			})
		})
	}
}

// BenchmarkSyncPoolParallel is the lower limit for BenchmarkPoolGetPutParallel.
func BenchmarkSyncPoolParallel(b *testing.B) {
	var p sync.Pool
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			bb, ok := p.Get().(*ByteBuffer)
			if !ok {
				bb = &ByteBuffer{}
			}
			bb.B = resize(bb.B, 1024)
			bb.Reset()
			p.Put(bb)
		}
	})
}

// BenchmarkPoolMixedSizes shares one pool between small and large payloads,
// which are written in small pieces.
func BenchmarkPoolMixedSizes(b *testing.B) {
	piece := make([]byte, 128)
	var p Pool
	r := rand.New(rand.NewSource(1))
	getPut := func() {
		n := 100
		if r.Intn(100) < 40 {
			n = 8000
		}
		bb := p.Get()
		for ; n > len(piece); n -= len(piece) {
			bb.Write(piece)
		}
		bb.Write(piece[:n])
		p.Put(bb)
	}

	// The pool keeps all the buffers until the first calibration.
	for p.maxSize == 0 {
		getPut()
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		getPut()
	}
}

// resize sets the length of p to n without the cost of copying a payload.
func resize(p []byte, n int) []byte {
	if cap(p) < n {
		return make([]byte, n)
	}
	return p[:n]
}
