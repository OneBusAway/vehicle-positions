package httpx

import (
	"math"
	"net/http"
	"strconv"
	"time"
)

// SetRetryAfter tells a client refused with 429 how long to wait before it
// tries again, in whole seconds rounded up, so one that waits that long is not
// refused again for the same reason.
func SetRetryAfter(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.FormatInt(int64(math.Ceil(wait.Seconds())), 10))
}
