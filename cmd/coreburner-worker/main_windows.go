package main

import (
	"os"
	"runtime"

	"core-burner/internal/sysinfo"
)

func init() {
	// Reserve the initial OS thread for process control. The runtime parks
	// this special thread instead of retiring it if a locked goroutine exits
	// on it; load goroutines should use ordinary threads the runtime can retire.
	runtime.LockOSThread()
}

func main() {
	logicalCores, err := sysinfo.LogicalCoreCount()
	if err == nil {
		runtime.GOMAXPROCS(logicalCores)
	}
	if len(os.Args) > 1 && os.Args[1] == "benchmark" {
		os.Exit(benchmarkMain(logicalCores, err))
	}
	if runWorker(os.Stdin, os.Stdout, os.Getpid(), logicalCores, err) != nil {
		os.Exit(1)
	}
}
