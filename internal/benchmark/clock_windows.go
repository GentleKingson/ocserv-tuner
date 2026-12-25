package benchmark

import (
	"syscall"
	"time"
	"unsafe"
)

// Windows Go timers may tick more slowly than a loopback transfer.
var counter = syscall.NewLazyDLL("kernel32.dll").NewProc("QueryPerformanceCounter")
var frequency = syscall.NewLazyDLL("kernel32.dll").NewProc("QueryPerformanceFrequency")

func stopwatch() func() time.Duration {
	var start, hz int64
	frequency.Call(uintptr(unsafe.Pointer(&hz)))
	counter.Call(uintptr(unsafe.Pointer(&start)))
	return func() time.Duration {
		var now int64
		counter.Call(uintptr(unsafe.Pointer(&now)))
		return time.Duration(float64(now-start) * 1e9 / float64(hz))
	}
}
