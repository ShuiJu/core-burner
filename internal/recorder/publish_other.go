//go:build !windows

package recorder

import "os"

func publish(tmp, final string) (string, error) {
	// Create the final directory entry atomically without replacing an
	// existing file, then unlink the temporary name.
	if err := os.Link(tmp, final); err != nil {
		return tmp, err
	}
	if err := os.Remove(tmp); err != nil {
		return tmp, err
	}
	return final, nil
}
