package offlinecache

import "time"

// SetIPFSRetryDelaysForTest makes every retry pause d and returns the undo.
func SetIPFSRetryDelaysForTest(d time.Duration) func() {
	old := ipfsRetryDelays
	ipfsRetryDelays = []time.Duration{d}
	return func() { ipfsRetryDelays = old }
}

func SetIPFSPeeringPollForTest(d time.Duration) func() {
	old := ipfsPeeringPoll
	ipfsPeeringPoll = d
	return func() { ipfsPeeringPoll = old }
}

// SlowJobEndingForTest holds every job for d between its end and leaving
// the in-flight set.
func SlowJobEndingForTest(d time.Duration) func() {
	hook := func() { time.Sleep(d) }
	jobEndingForTest.Store(&hook)
	return func() { jobEndingForTest.Store(nil) }
}

func SetIPFSPeerRetryEveryForTest(d time.Duration) func() {
	old := ipfsPeerRetryEvery
	ipfsPeerRetryEvery = d
	return func() { ipfsPeerRetryEvery = old }
}
