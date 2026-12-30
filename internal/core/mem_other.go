//go:build !darwin && !linux

package core

func peakMemory() int64  { return 0 }
func totalMemory() int64 { return 0 }
