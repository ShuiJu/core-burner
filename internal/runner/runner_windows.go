// Package runner runs a staircase test without modifying Windows scheduling policy.
package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"core-burner/internal/protocol"
	"core-burner/internal/recorder"
	"core-burner/internal/sampler"
	"core-burner/internal/sysinfo"
)

const handshakeTimeout = 5 * time.Second
const stopTimeout = 2 * time.Second

type Config struct {
	StartCores, EndCores  int
	StageDuration         time.Duration
	SampleFPS             int
	WorkerPath, OutputDir string
	// OnFrame, if provided, runs off the sampling loop. A slow callback drops
	// live updates, never CSV rows. It must return and owns the frame's slice.
	OnFrame func(Frame)
}

func DefaultConfig(totalCores int) Config {
	return Config{StartCores: 1, EndCores: totalCores, StageDuration: 300 * time.Second, SampleFPS: 10}
}

func (c Config) Validate(totalCores int) error {
	if c.StartCores < 1 || c.EndCores < c.StartCores || c.EndCores > totalCores {
		return fmt.Errorf("core range %d–%d is not within 1–%d", c.StartCores, c.EndCores, totalCores)
	}
	if c.StageDuration < time.Second {
		return errors.New("stage duration must be at least one second")
	}
	if c.SampleFPS < 1 || c.SampleFPS > 20 {
		return errors.New("sample FPS must be in 1..20")
	}
	return nil
}

type State string

const (
	Idle      State = "idle"
	Starting  State = "starting"
	Running   State = "running"
	Stopping  State = "stopping"
	Completed State = "completed"
	Stopped   State = "stopped"
	Failed    State = "failed"
)

type Snapshot struct {
	State                                           State
	WorkerPID                                       int // zero when the worker is not running
	Stage, TotalStages, TargetCores                 int // last acknowledged stage and its target
	Frames                                          uint64
	StartedAt, StageStartedAt, StageEndsAt, EndedAt time.Time
	CSVPath                                         string
	Err                                             error
}

type Frame struct {
	Timestamp          time.Time
	Elapsed            time.Duration
	Stage, TargetCores int
	Utilization        []float64
}

type source interface {
	CoreCount() int
	Reset() error
	Sample([]float64) error
}

type Runner struct {
	cpu        sysinfo.CPU
	openSource func() (source, error)
	mu         sync.RWMutex
	active     *Run
	snapshot   Snapshot
}

func New() (*Runner, error) {
	cpu, err := sysinfo.Detect()
	if err != nil {
		return nil, err
	}
	return &Runner{cpu: cpu, openSource: func() (source, error) { return sampler.NewSystem() }, snapshot: Snapshot{State: Idle}}, nil
}

func (r *Runner) CPU() sysinfo.CPU {
	cpu := r.cpu
	cpu.Cores = slices.Clone(cpu.Cores)
	return cpu
}

// Run is a single test's completion handle. It can be stopped or waited on
// concurrently, even after another run has started.
type Run struct {
	cancel context.CancelFunc
	done   chan struct{}
	result Snapshot
}

func (run *Run) Stop() { run.cancel() }

func (run *Run) Wait() Snapshot {
	<-run.done
	return run.result
}

func (r *Runner) Snapshot() Snapshot {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.snapshot
}

func (r *Runner) Start(ctx context.Context, cfg Config) (*Run, error) {
	if err := cfg.Validate(r.cpu.LogicalCores); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg.OutputDir == "" || cfg.WorkerPath == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		dir := filepath.Dir(exe)
		if cfg.OutputDir == "" {
			cfg.OutputDir = filepath.Join(dir, "records")
		}
		if cfg.WorkerPath == "" {
			cfg.WorkerPath = filepath.Join(dir, "CoreBurnerWorker.exe")
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active != nil {
		return nil, errors.New("a test is already running")
	}
	ctx, cancel := context.WithCancel(ctx)
	run := &Run{cancel: cancel, done: make(chan struct{})}
	state := Snapshot{State: Starting, TotalStages: cfg.EndCores - cfg.StartCores + 1, StartedAt: time.Now()}
	r.active, r.snapshot = run, state
	go func() {
		r.execute(ctx, cfg, &state)
		cancel()
		r.mu.Lock()
		run.result = state
		r.active, r.snapshot = nil, state
		close(run.done)
		r.mu.Unlock()
	}()
	return run, nil
}

func (r *Runner) publish(state Snapshot) {
	r.mu.Lock()
	r.snapshot = state
	r.mu.Unlock()
}

func (r *Runner) execute(ctx context.Context, cfg Config, state *Snapshot) {
	var completed bool
	defer func() {
		state.WorkerPID = 0
		if state.EndedAt.IsZero() {
			state.EndedAt = time.Now()
		}
		switch {
		case state.Err != nil:
			state.State = Failed
		case completed:
			state.State = Completed
		default:
			state.State = Stopped
		}
	}()
	if ctx.Err() != nil {
		state.State = Stopping
		return
	}
	reader, err := r.openSource()
	if err != nil {
		state.Err = fmt.Errorf("open sampler: %w", err)
		return
	}
	if reader.CoreCount() != r.cpu.LogicalCores {
		state.Err = errors.New("sampler and topology core counts differ")
		return
	}
	if ctx.Err() != nil {
		state.State = Stopping
		return
	}
	if err := os.MkdirAll(cfg.OutputDir, 0o755); err != nil {
		state.Err = fmt.Errorf("create output directory: %w", err)
		return
	}
	file, err := recorder.New(cfg.OutputDir, r.cpu.Model, reader.CoreCount(), cfg.StartCores)
	if err != nil {
		state.Err = fmt.Errorf("open CSV: %w", err)
		return
	}
	defer func() {
		if state.EndedAt.IsZero() {
			state.EndedAt = time.Now()
		}
		var saveErr error
		state.CSVPath, saveErr = file.Finish(state.TargetCores, state.EndedAt)
		if saveErr != nil {
			state.Err = errors.Join(state.Err, fmt.Errorf("finish CSV: %w", saveErr))
		}
	}()
	if ctx.Err() != nil {
		state.State = Stopping
		return
	}
	p, err := launchWorker(cfg.WorkerPath)
	if err != nil {
		state.Err = fmt.Errorf("launch worker: %w", err)
		return
	}
	defer p.closePipes()
	state.WorkerPID = p.cmd.Process.Pid
	r.publish(*state)

	var updates chan Frame
	if cfg.OnFrame != nil {
		updates = make(chan Frame, 1)
		defer close(updates)
		go func() {
			for frame := range updates {
				cfg.OnFrame(frame)
			}
		}()
	}
	s := session{worker: p, cfg: cfg, state: state, publish: r.publish, reader: reader,
		file: file, values: make([]float64, reader.CoreCount()), updates: updates}
	completed, state.Err = s.loop(ctx)
	// Save the acquisition error even if the worker shuts down normally.
	state.State = Stopping
	r.publish(*state)
	if stopErr := s.shutdown(); stopErr != nil {
		state.Err = errors.Join(state.Err, stopErr, p.abort())
	}
	select {
	case <-p.exited:
		state.EndedAt = p.endedAt
	default:
	}
}

type session struct {
	worker  *workerProcess
	cfg     Config
	state   *Snapshot
	publish func(Snapshot)
	reader  source
	file    *recorder.Recorder
	values  []float64
	updates chan Frame
	ready   bool
	pending protocol.Command // outstanding stage acknowledgement, if any
}

func (s *session) loop(ctx context.Context) (bool, error) {
	for stage := 0; stage <= s.state.TotalStages; stage++ {
		if ctx.Err() != nil {
			return false, nil
		}
		if stage != 0 {
			s.pending = protocol.Command{Cmd: protocol.SetStage, Stage: stage, Threads: s.cfg.StartCores + stage - 1}
			if err := s.worker.encoder.WriteCommand(s.pending); err != nil {
				s.pending = protocol.Command{}
				return false, fmt.Errorf("send stage %d: %w", stage, err)
			}
		}
		timer := time.NewTimer(handshakeTimeout)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false, nil
		case <-timer.C:
			return false, errors.New("worker handshake timed out")
		case message, ok := <-s.worker.events:
			timer.Stop()
			if err := s.ack(message, ok); err != nil {
				return false, err
			}
		}
		if stage == 0 {
			continue
		}
		if err := s.reader.Reset(); err != nil {
			return false, fmt.Errorf("reset sampler: %w", err)
		}
		if ended, err := s.recordStage(ctx); !ended || err != nil {
			return false, err
		}
	}
	return true, nil
}

func (s *session) ack(message response, ok bool) error {
	if !ok {
		return errors.New("worker event stream closed")
	}
	if message.err != nil {
		return fmt.Errorf("worker event stream: %w", message.err)
	}
	e := message.event
	switch {
	case e.Event == protocol.Error:
		return fmt.Errorf("worker error: %s", e.Message)
	case e.Event == protocol.Ready && !s.ready && e.PID == s.state.WorkerPID && e.LogicalCores == len(s.values):
		s.ready = true
		return nil
	case e.Event == protocol.StageActive && s.pending.Cmd != "" && e.Stage == s.pending.Stage && e.Threads == s.pending.Threads:
		s.pending = protocol.Command{}
		s.state.Stage, s.state.TargetCores = e.Stage, e.Threads
		s.state.StageStartedAt = time.Now()
		s.state.StageEndsAt = s.state.StageStartedAt.Add(s.cfg.StageDuration)
		if s.state.State != Stopping {
			s.state.State = Running
		}
		s.publish(*s.state)
		return nil
	default:
		return fmt.Errorf("unexpected worker event: %+v", e)
	}
}

func (s *session) recordStage(ctx context.Context) (bool, error) {
	start, end := s.state.StageStartedAt, s.state.StageEndsAt
	next := start.Add(gridOffset(1, s.cfg.SampleFPS))
	timer := time.NewTimer(time.Until(next))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false, nil
		case message, ok := <-s.worker.events:
			return false, s.ack(message, ok) // no acknowledgements are expected during sampling
		case <-timer.C:
			if ctx.Err() != nil {
				return false, nil
			}
			if next.After(end) {
				return true, nil
			}
			now := time.Now()
			if err := s.reader.Sample(s.values); err != nil {
				return false, fmt.Errorf("sample cores: %w", err)
			}
			elapsed := now.Sub(s.state.StartedAt)
			if err := s.file.Write(now, elapsed, s.state.Stage, s.state.TargetCores, s.values); err != nil {
				return false, fmt.Errorf("write CSV frame: %w", err)
			}
			s.state.Frames++
			s.publish(*s.state)
			// Single producer: once there is room it cannot disappear while cloning.
			if len(s.updates) < cap(s.updates) {
				s.updates <- Frame{now, elapsed, s.state.Stage, s.state.TargetCores, slices.Clone(s.values)}
			}
			finished := time.Now()
			if !finished.Before(end) {
				return true, nil
			}
			// Compute from the original grid, skipping missed deadlines rather
			// than shifting the grid or emitting bursts of catch-up samples.
			next = start.Add(nextGridOffset(finished.Sub(start), s.cfg.SampleFPS))
			timer.Reset(time.Until(minTime(next, end)))
		}
	}
}

func gridOffset(tick int64, fps int) time.Duration {
	rate := int64(fps)
	return time.Duration(tick/rate)*time.Second + time.Duration(tick%rate*int64(time.Second)/rate)
}

func nextGridOffset(elapsed time.Duration, fps int) time.Duration {
	rate := int64(fps)
	seconds, remainder := int64(elapsed/time.Second), int64(elapsed%time.Second)
	// Grid offsets are rounded down to nanoseconds. Invert that rounding
	// so even an exact rounded deadline advances to the following tick.
	tick := seconds*rate + ((remainder+1)*rate-1)/int64(time.Second) + 1
	return gridOffset(tick, fps)
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (s *session) shutdown() error {
	p := s.worker
	if err := p.encoder.WriteCommand(protocol.Command{Cmd: protocol.Stop}); err != nil {
		return fmt.Errorf("send stop: %w", err)
	}
	// Do not close stdin until the acknowledgment arrives: on EOF the worker
	// deliberately exits without waiting for any stdout write.
	timer := time.NewTimer(stopTimeout)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
			return errors.New("worker stop timed out")
		case message, ok := <-p.events:
			if ok && message.event.Event == protocol.Stopped {
				select {
				case <-p.exited:
					return p.waitErr
				case <-timer.C:
					return errors.New("worker did not exit after stopped event")
				}
			}
			if err := s.ack(message, ok); err != nil {
				return err
			}
		}
	}
}
