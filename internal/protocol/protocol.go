// Package protocol defines the bounded JSON Lines stream shared by the two processes.
package protocol

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"
)

const (
	SetStage    = "set_stage"
	Stop        = "stop"
	Ready       = "ready"
	StageActive = "stage_active"
	Stopped     = "stopped"
	Error       = "error"

	// MaxLineBytes includes the newline (and the optional preceding CR).
	MaxLineBytes = 4096
)

var ErrLineTooLong = errors.New("protocol line exceeds size limit")

type Command struct {
	Cmd     string `json:"cmd"`
	Stage   int    `json:"stage,omitempty"`
	Threads int    `json:"threads,omitempty"`
}

func (c Command) validate() error {
	switch c.Cmd {
	case SetStage:
		if c.Stage > 0 && c.Threads > 0 {
			return nil
		}
	case Stop:
		if c.Stage == 0 && c.Threads == 0 {
			return nil
		}
	}
	return fmt.Errorf("invalid command %q", c.Cmd)
}

type Event struct {
	Event         string `json:"event"`
	PID           int    `json:"pid,omitempty"`
	LogicalCores  int    `json:"logical_cores,omitempty"`
	Stage         int    `json:"stage,omitempty"`
	Threads       int    `json:"threads,omitempty"`
	ActiveThreads int    `json:"active_threads,omitempty"`
	Message       string `json:"message,omitempty"`
}

func (e Event) validate() error {
	switch e.Event {
	case Ready:
		if e.PID > 0 && e.LogicalCores > 0 && e.Stage == 0 && e.Threads == 0 && e.ActiveThreads == 0 && e.Message == "" {
			return nil
		}
	case StageActive:
		if e.PID == 0 && e.LogicalCores == 0 && e.Stage > 0 && e.Threads > 0 && e.ActiveThreads == e.Threads && e.Message == "" {
			return nil
		}
	case Stopped:
		if e.PID == 0 && e.LogicalCores == 0 && e.Stage == 0 && e.Threads == 0 && e.ActiveThreads == 0 && e.Message == "" {
			return nil
		}
	case Error:
		if e.PID == 0 && e.LogicalCores == 0 && e.Stage == 0 && e.Threads == 0 && e.ActiveThreads == 0 && e.Message != "" && utf8.ValidString(e.Message) {
			return nil
		}
	}
	return fmt.Errorf("invalid event %q", e.Event)
}

// Decoder has a single reader. A framing error (truncation or overlong line)
// terminates the stream; a bad complete message consumes exactly one line.
type Decoder struct{ r *bufio.Reader }

func NewDecoder(r io.Reader) *Decoder {
	return &Decoder{r: bufio.NewReaderSize(r, MaxLineBytes)}
}

func (d *Decoder) ReadCommand() (Command, error) {
	var c Command
	if err := d.read(&c); err != nil {
		return Command{}, err
	}
	if err := c.validate(); err != nil {
		return Command{}, err
	}
	return c, nil
}

func (d *Decoder) ReadEvent() (Event, error) {
	var e Event
	if err := d.read(&e); err != nil {
		return Event{}, err
	}
	if err := e.validate(); err != nil {
		return Event{}, err
	}
	return e, nil
}

func (d *Decoder) read(dst any) error {
	line, err := d.r.ReadSlice('\n')
	switch {
	case errors.Is(err, bufio.ErrBufferFull) || len(line) > MaxLineBytes:
		return ErrLineTooLong
	case errors.Is(err, io.EOF) && len(line) != 0:
		return io.ErrUnexpectedEOF
	case err != nil:
		return err
	}
	if !utf8.Valid(line) || !json.Valid(line) {
		return errors.New("expected one UTF-8 JSON value per line")
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return fmt.Errorf("decode protocol message: %w", err)
	}
	return nil
}

// Encoder writes each complete message directly; callers serialize writes.
type Encoder struct{ w io.Writer }

func NewEncoder(w io.Writer) *Encoder { return &Encoder{w: w} }

func (e *Encoder) WriteCommand(c Command) error {
	if err := c.validate(); err != nil {
		return err
	}
	return e.write(c)
}

func (e *Encoder) WriteEvent(event Event) error {
	if err := event.validate(); err != nil {
		return err
	}
	if len(event.Message) >= MaxLineBytes {
		return ErrLineTooLong
	}
	return e.write(event)
}

func (e *Encoder) write(message any) error {
	line, err := json.Marshal(message)
	if err != nil {
		return err
	}
	if len(line) >= MaxLineBytes {
		return ErrLineTooLong
	}
	line = append(line, '\n')
	n, err := e.w.Write(line)
	if err == nil && n != len(line) {
		return io.ErrShortWrite
	}
	return err
}
