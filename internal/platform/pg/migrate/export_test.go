package migrate

import (
	"testing"
	"time"
)

// ShortWaits makes a refused lock cost a test little time.
func ShortWaits(t *testing.T, lock time.Duration, retries ...time.Duration) {
	oldLock, oldRetries := lockTimeout, retryAfter
	t.Cleanup(func() { lockTimeout, retryAfter = oldLock, oldRetries })
	lockTimeout, retryAfter = lock, retries
}
