//go:build !race

package engine

// raceEnabled: the race detector is on, so wall-clock bounds do not apply.
const raceEnabled = false
