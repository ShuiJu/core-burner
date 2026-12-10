package protocol

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestWireCommandsAndEvents(t *testing.T) {
	var stream bytes.Buffer
	enc, dec := NewEncoder(&stream), NewDecoder(&stream)
	if err := enc.WriteCommand(Command{Cmd: SetStage, Stage: 2, Threads: 4}); err != nil {
		t.Fatal(err)
	}
	if err := enc.WriteCommand(Command{Cmd: Stop}); err != nil {
		t.Fatal(err)
	}
	if wire := stream.String(); wire != "{\"cmd\":\"set_stage\",\"stage\":2,\"threads\":4}\n{\"cmd\":\"stop\"}\n" {
		t.Fatalf("wire = %q", wire)
	}
	for _, want := range []Command{{Cmd: SetStage, Stage: 2, Threads: 4}, {Cmd: Stop}} {
		if got, err := dec.ReadCommand(); err != nil || got != want {
			t.Fatalf("command = %+v, %v; want %+v", got, err, want)
		}
	}
	for _, want := range []Event{{Event: Ready, PID: 315, LogicalCores: 256}, {Event: StageActive, Stage: 2, Threads: 4, ActiveThreads: 4}, {Event: Error, Message: "失败\n退出"}, {Event: Stopped}} {
		if err := enc.WriteEvent(want); err != nil {
			t.Fatal(err)
		}
		if got, err := dec.ReadEvent(); err != nil || got != want {
			t.Fatalf("event = %+v, %v; want %+v", got, err, want)
		}
	}
	if _, err := dec.ReadEvent(); !errors.Is(err, io.EOF) {
		t.Fatalf("end = %v", err)
	}
}

func TestDecodeInvalidCommands(t *testing.T) {
	for _, line := range []string{"\n", "null\n", "{}\n", "{\"cmd\":\"go\"}\n", "{\"cmd\":\"stop\",\"threads\":1}\n", "{\"cmd\":\"stop\",\"extra\":true}\n", "{\"cmd\":\"set_stage\",\"stage\":1,\"threads\":-1}\n", "{\"cmd\":\"stop\"}{}\n", "{\"cmd\":\"\xff\"}\n"} {
		t.Run(line, func(t *testing.T) {
			d := NewDecoder(strings.NewReader(line + "{\"cmd\":\"stop\"}\r\n"))
			if _, err := d.ReadCommand(); err == nil || errors.Is(err, io.EOF) {
				t.Fatalf("invalid line: %v", err)
			}
			if c, err := d.ReadCommand(); err != nil || c.Cmd != Stop {
				t.Fatalf("next command = %+v, %v", c, err)
			}
		})
	}
}

func TestFramingAndShortWrite(t *testing.T) {
	stop := "{\"cmd\":\"stop\"}"
	limit := stop + strings.Repeat(" ", MaxLineBytes-len(stop)-1)
	if _, err := NewDecoder(strings.NewReader(limit + "\n")).ReadCommand(); err != nil {
		t.Fatal(err)
	}
	for line, want := range map[string]error{stop: io.ErrUnexpectedEOF, limit + " \n": ErrLineTooLong} {
		if _, err := NewDecoder(strings.NewReader(line)).ReadCommand(); !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
	}
	if err := NewEncoder(shortWriter{}).WriteCommand(Command{Cmd: Stop}); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("got %v", err)
	}
	var b bytes.Buffer
	e := NewEncoder(&b)
	if err := e.WriteEvent(Event{Event: Error, Message: strings.Repeat("<", MaxLineBytes/2)}); !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("got %v", err)
	}
	if err := e.WriteEvent(Event{Event: StageActive, Stage: 1, Threads: 2, ActiveThreads: 1}); err == nil {
		t.Fatal("invalid stage acknowledgement accepted")
	}
	if b.Len() != 0 {
		t.Fatal("invalid messages wrote bytes")
	}
}

type shortWriter struct{}

func (shortWriter) Write([]byte) (int, error) { return 1, nil }
