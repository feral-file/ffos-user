package offlinecache

import "time"

// SetIPFSRetryDelaysForTest makes every retry pause d and returns the undo.
func SetIPFSRetryDelaysForTest(d time.Duration) func() {
	old := ipfsRetryDelays
	ipfsRetryDelays = []time.Duration{d}
	return func() { ipfsRetryDelays = old }
}
