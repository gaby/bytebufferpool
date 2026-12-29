//go:build avr
// +build avr

package bytebufferpool

// TinyGo doesn't align structs on AVR, so ByteBuffer has no padding there, and
// Put would overwrite the memory after it. Do not compile in this case.
var _ = byteBufferNeedsPadding
