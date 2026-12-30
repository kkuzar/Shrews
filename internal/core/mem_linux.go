package core

import "golang.org/x/sys/unix"

func peakMemory() int64 {
	var r unix.Rusage
	_ = unix.Getrusage(unix.RUSAGE_SELF, &r)
	return int64(r.Maxrss) << 10
}

func totalMemory() int64 {
	var i unix.Sysinfo_t
	_ = unix.Sysinfo(&i)
	return int64(i.Totalram) * int64(i.Unit)
}
