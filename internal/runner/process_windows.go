package runner

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"core-burner/internal/protocol"
	"golang.org/x/sys/windows"
)

type response struct {
	event protocol.Event
	err   error
}

type workerProcess struct {
	cmd     *exec.Cmd
	stdin   *os.File
	stdout  *os.File
	encoder *protocol.Encoder
	endedAt time.Time // published by closing exited
	events  chan response
	discard chan struct{}
	exited  chan struct{}
	waitErr error // published by closing exited
}

func launchWorker(path string) (*workerProcess, error) {
	cmd := exec.Command(path)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW, HideWindow: true}
	childInput, stdin, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdin = childInput
	stdout, childOutput, err := os.Pipe()
	if err != nil {
		stdin.Close()
		childInput.Close()
		return nil, err
	}
	cmd.Stdout = childOutput
	cmd.Stderr = os.Stderr
	err = cmd.Start()
	childInput.Close()
	childOutput.Close()
	if err != nil {
		stdin.Close()
		stdout.Close()
		return nil, err
	}
	p := &workerProcess{
		cmd: cmd, stdin: stdin, stdout: stdout, encoder: protocol.NewEncoder(stdin),
		events: make(chan response, 4), discard: make(chan struct{}), exited: make(chan struct{}),
	}
	go func() {
		defer close(p.events)
		decoder := protocol.NewDecoder(stdout)
		for {
			event, err := decoder.ReadEvent()
			select {
			case p.events <- response{event, err}:
			case <-p.discard:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		p.waitErr = cmd.Wait()
		p.endedAt = time.Now()
		close(p.exited)
	}()
	return p, nil
}

// Own the pipe handles independently of Cmd.Wait so buffered acknowledgments
// remain available after exit. Closing the input also triggers worker EOF on faults.
func (p *workerProcess) closePipes() {
	close(p.discard)
	p.stdin.Close()
	p.stdout.Close()
}

func (p *workerProcess) abort() error {
	p.stdin.Close()
	select {
	case <-p.exited:
		return nil
	default:
	}
	err := p.cmd.Process.Kill()
	if err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("terminate worker: %w", err)
	}
	<-p.exited
	return nil
}
