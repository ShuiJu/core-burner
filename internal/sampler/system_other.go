//go:build !windows

package sampler

import "errors"

// NewSystem is only supported on Windows.
func NewSystem() (*Sampler, error) {
	return nil, errors.New("system CPU sampling requires Windows")
}
