//go:build race

package service

// raceDetectorEnabled lets allocation-count assertions skip under -race,
// where instrumentation inflates allocation counts.
const raceDetectorEnabled = true
