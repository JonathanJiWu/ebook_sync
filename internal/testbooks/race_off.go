//go:build !race

package testbooks

// RaceDetector reports whether the tests run under Go's race detector, which
// is too slow for tests with a time limit.
const RaceDetector = false
