package recorder

import (
	"os"

	"golang.org/x/sys/windows"
)

func publish(tmp, final string) (string, error) {
	from, err := windows.UTF16PtrFromString(tmp)
	if err != nil {
		return tmp, err
	}
	to, err := windows.UTF16PtrFromString(final)
	if err != nil {
		return tmp, err
	}
	// MoveFile, unlike os.Rename on Windows, fails if final already exists.
	if err := windows.MoveFile(from, to); err != nil {
		return tmp, &os.LinkError{Op: "move", Old: tmp, New: final, Err: err}
	}
	return final, nil
}
