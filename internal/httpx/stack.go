package httpx

import "runtime"

// stack captures a bounded stack trace for panic logging. Bounded, because an
// unbounded trace from a deep recursion panic is a log line nothing will
// ingest.
func stack() string {
	buf := make([]byte, 8<<10)
	n := runtime.Stack(buf, false)
	return string(buf[:n])
}
