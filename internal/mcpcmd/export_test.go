package mcpcmd

import "time"

// SetRetry changes how long a message waits for the daemon (tests).
func SetRetry(every, total time.Duration) { dialRetryEvery, dialRetryFor = every, total }
