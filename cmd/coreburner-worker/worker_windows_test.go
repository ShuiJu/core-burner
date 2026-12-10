package main

import (
	"io"
	"runtime/debug"
	"runtime/metrics"
	"testing"
	"time"

	"core-burner/internal/protocol"
)

const workerTestTimeout = 3 * time.Second

type testWorker struct {
	stdin   *io.PipeWriter
	encoder *protocol.Encoder
	decoder *protocol.Decoder
	done    <-chan error
}

func startTestWorker(t *testing.T, wrapOutput func(io.Writer) io.Writer) testWorker {
	t.Helper()
	stdin, input := io.Pipe()
	output, stdout := io.Pipe()
	done := make(chan error, 1)
	t.Cleanup(func() {
		input.Close()
		output.Close()
		select {
		case <-done:
		case <-time.After(workerTestTimeout):
			t.Error("worker did not shut down after closing both pipes")
		}
	})
	var writer io.Writer = stdout
	if wrapOutput != nil {
		writer = wrapOutput(writer)
	}
	go func() {
		err := runWorker(stdin, writer, 123, 2, nil)
		stdin.Close()
		stdout.Close()
		done <- err
		close(done)
	}()
	return testWorker{input, protocol.NewEncoder(input), protocol.NewDecoder(output), done}
}

func (w testWorker) send(t *testing.T, cmd protocol.Command) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- w.encoder.WriteCommand(cmd) }()
	if err := receive(t, done); err != nil {
		t.Fatal(err)
	}
}

func (w testWorker) expect(t *testing.T, want protocol.Event) {
	t.Helper()
	type result struct {
		event protocol.Event
		err   error
	}
	done := make(chan result, 1)
	go func() {
		event, err := w.decoder.ReadEvent()
		done <- result{event, err}
	}()
	got := receive(t, done)
	if got.err != nil || got.event != want {
		t.Fatalf("got (%+v, %v), want %+v", got.event, got.err, want)
	}
}

func receive[T any](t *testing.T, done <-chan T) T {
	t.Helper()
	select {
	case got := <-done:
		return got
	case <-time.After(workerTestTimeout):
		t.Fatal("worker session timed out")
		var zero T
		return zero
	}
}

func TestWorkerStagesAndExplicitStop(t *testing.T) {
	w := startTestWorker(t, nil)
	w.expect(t, protocol.Event{Event: protocol.Ready, PID: 123, LogicalCores: 2})
	for stage, threads := range []int{1, 2, 1} {
		w.send(t, protocol.Command{Cmd: protocol.SetStage, Stage: stage + 1, Threads: threads})
		w.expect(t, protocol.Event{Event: protocol.StageActive, Stage: stage + 1, Threads: threads, ActiveThreads: threads})
	}
	w.send(t, protocol.Command{Cmd: protocol.Stop})
	w.expect(t, protocol.Event{Event: protocol.Stopped})
	if err := receive(t, w.done); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerInvalidThreadCount(t *testing.T) {
	w := startTestWorker(t, nil)
	w.expect(t, protocol.Event{Event: protocol.Ready, PID: 123, LogicalCores: 2})
	w.send(t, protocol.Command{Cmd: protocol.SetStage, Stage: 1, Threads: 3})
	w.expect(t, protocol.Event{Event: protocol.Error, Message: "threads 3 outside 1..2"})
	if err := receive(t, w.done); err == nil {
		t.Fatal("worker reported success for an invalid stage")
	}
}

// signalWriter reports when a write has reached stdout. The pipe beneath it
// remains blocked until its reader consumes the event or the session exits.
type signalWriter struct {
	io.Writer
	attempts chan<- struct{}
}

func (s signalWriter) Write(p []byte) (int, error) {
	s.attempts <- struct{}{}
	return s.Writer.Write(p)
}

func gcPercent() uint64 {
	m := []metrics.Sample{{Name: "/gc/gogc:percent"}}
	metrics.Read(m)
	return m[0].Value.Uint64()
}

func TestWorkerDisconnectWhileStageAckBlocked(t *testing.T) {
	oldGC := debug.SetGCPercent(75)
	t.Cleanup(func() { debug.SetGCPercent(oldGC) })
	for _, sendStop := range []bool{false, true} {
		name := "EOF"
		if sendStop {
			name = "stop then EOF"
		}
		t.Run(name, func(t *testing.T) {
			idle := gcPercent()
			attempts := make(chan struct{}, 4)
			w := startTestWorker(t, func(out io.Writer) io.Writer { return signalWriter{out, attempts} })
			w.expect(t, protocol.Event{Event: protocol.Ready, PID: 123, LogicalCores: 2})
			receive(t, attempts)
			w.send(t, protocol.Command{Cmd: protocol.SetStage, Stage: 1, Threads: 2})
			receive(t, attempts) // stage_active write started; leave it unread
			if sendStop {
				w.send(t, protocol.Command{Cmd: protocol.Stop})
				// Close must join compute before waiting for a blocked stdout.
				deadline := time.NewTimer(workerTestTimeout)
				defer deadline.Stop()
				tick := time.NewTicker(time.Millisecond)
				defer tick.Stop()
				for gcPercent() != idle {
					select {
					case <-tick.C:
					case <-deadline.C:
						t.Fatal("stop did not restore idle GC while stdout was blocked")
					}
				}
			}
			if err := w.stdin.Close(); err != nil {
				t.Fatal(err)
			}
			if err := receive(t, w.done); err != nil {
				t.Fatal(err)
			}
			if gcPercent() != idle {
				t.Fatal("worker left GC suppressed after shutdown")
			}
		})
	}
}

func TestWorkerDisconnectWhileReadyBlocked(t *testing.T) {
	attempts := make(chan struct{}, 1)
	w := startTestWorker(t, func(out io.Writer) io.Writer { return signalWriter{out, attempts} })
	receive(t, attempts)
	if err := w.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err := receive(t, w.done); err != nil {
		t.Fatal(err)
	}
}
