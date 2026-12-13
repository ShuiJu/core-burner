package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"core-burner/internal/burner"
)

func runBenchmark(args []string, out io.Writer, logicalCores int) error {
	flags := flag.NewFlagSet("benchmark", flag.ContinueOnError)
	threads := flags.Int("threads", logicalCores, "CPU worker threads")
	warmup := flags.Duration("warmup", 2*time.Second, "warm-up duration before sampling")
	duration := flags.Duration("duration", 10*time.Second, "sampling duration")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *threads < 1 || *threads > logicalCores || *warmup < 0 || *duration <= 0 {
		return fmt.Errorf("require 1..%d threads, nonnegative warmup, positive duration, and no positional arguments", logicalCores)
	}
	result := burner.Benchmark(*threads, *warmup, *duration)
	if result.Iterations == 0 {
		return fmt.Errorf("no iterations completed in %s", *duration)
	}
	return json.NewEncoder(out).Encode(result)
}

func benchmarkMain(logicalCores int, startupErr error) int {
	if startupErr == nil {
		startupErr = runBenchmark(os.Args[2:], os.Stdout, logicalCores)
	}
	if startupErr == flag.ErrHelp {
		return 0
	}
	if startupErr != nil {
		fmt.Fprintln(os.Stderr, startupErr)
		return 1
	}
	return 0
}
