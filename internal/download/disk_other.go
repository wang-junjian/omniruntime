//go:build !darwin && !linux

package download

import "errors"

func availableDiskBytes(string) (uint64, error) {
	return 0, errors.New("disk space inspection is implemented only on macOS and Linux")
}
