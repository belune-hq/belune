package handler

import "runtime"

// composeSlots bounds how many Compose files are being planned at once. The
// planner's limits refuse what is known to be slow; this contains what is not.
var composeSlots = make(chan struct{}, max(1, runtime.GOMAXPROCS(0)/2))

// acquireComposeSlot never waits: ok is false when every slot is taken.
func acquireComposeSlot() (release func(), ok bool) {
	select {
	case composeSlots <- struct{}{}:
		return func() { <-composeSlots }, true
	default:
		return nil, false
	}
}
