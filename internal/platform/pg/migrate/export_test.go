package migrate

import (
	"testing"
	"time"
)

// ShortWaits makes a refused lock cost a test little time.
func ShortWaits(t *testing.T, lock time.Duration, retries ...time.Duration) {
	oldLock, oldRetries, oldWatch := lockTimeout, retryAfter, watchTimeout
	t.Cleanup(func() { lockTimeout, retryAfter, watchTimeout = oldLock, oldRetries, oldWatch })
	lockTimeout, retryAfter, watchTimeout = lock, retries, 2*lock
}
