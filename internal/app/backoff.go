package app

import (
	"math/rand/v2"
	"time"
)

// backoffCap is the longest a target waits between two liveness checks. It is
// an absolute duration, not a count of ticks, so a slow cadence cannot push the
// ceiling out: a target that has been dark for days costs about twelve checks an
// hour.
const backoffCap = 10 * time.Minute

// backoffGap is how long a target waits before its next poll after misses
// consecutive polls found it offline: one tick, then double, up to backoffCap.
// Jitter keeps targets that started together from staying in lockstep. The
// jitter only shortens the wait, so the cap stays a hard ceiling. A target that
// has just been live passes misses 0 and is polled at once, because a stream
// that ended can come back within a minute.
func backoffGap(tick time.Duration, misses int) time.Duration {
	if misses < 1 {
		return 0
	}
	base := tick
	for range min(misses-1, 16) { // beyond this the cap is already reached
		base *= 2
		if base >= backoffCap {
			break
		}
	}
	base = min(base, backoffCap)
	return time.Duration(float64(base) * (0.9 + rand.Float64()*0.1))
}
