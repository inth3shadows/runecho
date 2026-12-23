//go:build !unix

package main

import "errors"

// startDetachedBuild is never reached here: backgroundBuilds is false.
func startDetachedBuild(string, string) error { return errors.ErrUnsupported }
