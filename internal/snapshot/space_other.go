//go:build !linux && !darwin && !freebsd

package snapshot

import "errors"

func diskFree(string) (uint64, error) { return 0, errors.ErrUnsupported }
