package core

import "golang.org/x/sys/unix"

// peakMemory returns the bytes that this process used at most, 0 = not known.
func peakMemory() int64 {
	var r unix.Rusage
	_ = unix.Getrusage(unix.RUSAGE_SELF, &r)
	return r.Maxrss
}

// totalMemory returns the bytes of the machine, 0 = not known.
func totalMemory() int64 {
	n, _ := unix.SysctlUint64("hw.memsize")
	return int64(n)
}
