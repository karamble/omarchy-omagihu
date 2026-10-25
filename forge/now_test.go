package forge

import "time"

// testNow is this run's clock. Every timestamp a fixture carries is an offset
// from it, so no test depends on the day it runs.
var testNow = time.Now().UTC().Truncate(time.Second)

// ago is testNow minus d, written the way GitHub writes timestamps.
func ago(d time.Duration) string { return testNow.Add(-d).Format(time.RFC3339) }
