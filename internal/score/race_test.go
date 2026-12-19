//go:build race

package score

func init() { raceDetector = true }
