// Package server
//
// http_helpers.go — small helpers for the REST handlers.
package server

import (
	"math"
	"strconv"
	"time"
)

// durationFromMs converts a client-supplied millisecond count to a Duration
// without overflowing: time.Duration(ms)*time.Millisecond wraps for
// ms > ~9.2e12 and could turn an absurd window into a small or negative one.
// Values beyond the representable range saturate to the maximum Duration;
// negative values pass through and are rejected by policy validation.
func durationFromMs(ms int64) time.Duration {
	const maxMs = math.MaxInt64 / int64(time.Millisecond)
	if ms > maxMs {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(ms) * time.Millisecond
}

// strconvFormatInt is a thin alias over strconv.FormatInt so the http.go
// import list stays focused on domain types.
func strconvFormatInt(n int64) string {
	return strconv.FormatInt(n, 10)
}
