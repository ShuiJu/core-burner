package main

import (
	"errors"
	"fmt"
	"io"

	"core-burner/internal/burner"
	"core-burner/internal/protocol"
)

// runWorker owns the process's stdin/stdout session. A pending pipe operation
// need not finish for it to return: process exit closes the inherited handles.
func runWorker(stdin io.Reader, stdout io.Writer, pid, logicalCores int, startupErr error) error {
	encoder := protocol.NewEncoder(stdout)
	gone := make(chan struct{})
	if startupErr != nil {
		go watchDisconnect(stdin, gone)
		return finish(encoder, gone, startupErr)
	}

	load := burner.New(logicalCores)
	defer load.Close()
	// The parent waits for stage_active before sending another set_stage.
	// Allow one pending stage, but never block the reader behind a backlog.
	commands := make(chan protocol.Command, 1)
	terminal := make(chan error, 1)
	go listen(stdin, load, logicalCores, commands, terminal, gone)

	// On EOF the reader cancels compute directly. The controller joins the
	// workload without waiting for stdout, a timer, or the parent's cooperation.
	pending := writeEvent(encoder, protocol.Event{Event: protocol.Ready, PID: pid, LogicalCores: logicalCores})
	for {
		var next <-chan protocol.Command
		if pending == nil {
			next = commands
		}
		select {
		case <-gone:
			// No output acknowledgment is required on a pipe disconnect.
			return nil
		case reason := <-terminal:
			load.Close()
			if pending != nil {
				select {
				case <-gone:
					return reason
				case err := <-pending:
					if err != nil {
						return errors.Join(reason, err)
					}
				}
			}
			return finish(encoder, gone, reason)
		case err := <-pending:
			if err != nil {
				return err
			}
			pending = nil
		case cmd := <-next:
			active, err := load.SetThreads(cmd.Threads)
			if errors.Is(err, burner.ErrClosed) {
				continue // stop or EOF interrupted this stage switch
			}
			if err != nil {
				return err
			}
			pending = writeEvent(encoder, protocol.Event{
				Event: protocol.StageActive, Stage: cmd.Stage, Threads: cmd.Threads, ActiveThreads: active,
			})
		}
	}
}

func listen(stdin io.Reader, load *burner.Engine, logicalCores int, commands chan<- protocol.Command, terminal chan<- error, gone chan<- struct{}) {
	reason := readCommands(stdin, logicalCores, commands)
	load.Cancel()
	if errors.Is(reason, io.EOF) || errors.Is(reason, io.ErrUnexpectedEOF) {
		close(gone)
		return
	}
	terminal <- reason
	// After stop or a protocol error, discard any further input but keep
	// watching for EOF in case the last stdout write cannot complete.
	watchDisconnect(stdin, gone)
}

func readCommands(stdin io.Reader, logicalCores int, commands chan<- protocol.Command) error {
	decoder := protocol.NewDecoder(stdin)
	for {
		cmd, err := decoder.ReadCommand()
		if err != nil {
			switch {
			case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
				return err
			case errors.Is(err, protocol.ErrLineTooLong):
				return errors.New("command line too long")
			default:
				// Do not echo arbitrary input; the error event must fit one line.
				return errors.New("invalid worker command")
			}
		}
		if cmd.Cmd == protocol.Stop {
			return nil
		}
		if cmd.Threads > logicalCores {
			return fmt.Errorf("threads %d outside 1..%d", cmd.Threads, logicalCores)
		}
		select {
		case commands <- cmd:
		default:
			return errors.New("too many pending stage commands")
		}
	}
}

func watchDisconnect(stdin io.Reader, gone chan<- struct{}) {
	_, _ = io.Copy(io.Discard, stdin)
	close(gone)
}

// Only one write can be in flight. Its result has a buffer so an abandoned
// write can still return without waiting for the controller to receive it.
func writeEvent(encoder *protocol.Encoder, event protocol.Event) <-chan error {
	done := make(chan error, 1)
	go func() { done <- encoder.WriteEvent(event) }()
	return done
}

func finish(encoder *protocol.Encoder, gone <-chan struct{}, reason error) error {
	select {
	case <-gone:
		return reason
	default:
	}
	event := protocol.Event{Event: protocol.Stopped}
	if reason != nil {
		event = protocol.Event{Event: protocol.Error, Message: reason.Error()}
	}
	select {
	case <-gone:
		return reason
	case err := <-writeEvent(encoder, event):
		return errors.Join(reason, err)
	}
}
