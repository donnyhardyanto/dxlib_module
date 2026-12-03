package push_notification

import (
	"testing"
	"time"
)

// The next retry time must come back, without a panic, for every retry-delay setting a service may give the
// exported variables, 0 and negative included: the drain runs it in a goroutine with no recover, so a panic there
// stops the whole process. A delay of 0 or less means "retry on the next pass".
func TestNextRetryTimeTakesAnyDelaySetting(t *testing.T) {
	savedMessage, savedTopic := FCMMessageMaxRetryDelayInSeconds, FCMTopicMessageMaxRetryDelayInSeconds
	t.Cleanup(func() {
		FCMMessageMaxRetryDelayInSeconds, FCMTopicMessageMaxRetryDelayInSeconds = savedMessage, savedTopic
	})
	f := &FirebaseCloudMessaging{}
	calls := map[string]func(int64) time.Time{
		"message":       f.calculateMessageNextRetryTime,
		"topic message": f.calculateTopicMessageNextRetryTime,
	}
	for _, maxDelay := range []int64{0, -1, -3600} {
		FCMMessageMaxRetryDelayInSeconds, FCMTopicMessageMaxRetryDelayInSeconds = maxDelay, maxDelay
		for kind, next := range calls {
			for _, retryCount := range []int64{0, 1, 9, 63, 1000} {
				func() {
					defer func() {
						if r := recover(); r != nil {
							t.Fatalf("%s, max delay %ds, retry %d: panicked: %v", kind, maxDelay, retryCount, r)
						}
					}()
					before := time.Now()
					got := next(retryCount)
					if got.Before(before) || got.After(time.Now().Add(time.Second)) {
						t.Fatalf("%s, max delay %ds, retry %d: next retry at %s, want now", kind, maxDelay, retryCount, got.Sub(before))
					}
				}()
			}
		}
	}
	// The usual settings keep their exponential back-off within ±10%, capped at the maximum.
	FCMMessageMaxRetryDelayInSeconds, FCMTopicMessageMaxRetryDelayInSeconds = 3600, 3600
	for kind, next := range calls {
		for retryCount, want := range map[int64]time.Duration{0: 5 * time.Second, 3: 40 * time.Second, 30: time.Hour} {
			d := time.Until(next(retryCount))
			if d < want*9/10-time.Second || d > want*11/10+time.Second {
				t.Fatalf("%s, retry %d: delay %s, want %s ±10%%", kind, retryCount, d, want)
			}
		}
	}
}
