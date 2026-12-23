//go:build !unix

package indexbuild

import "os"

func fileID(os.FileInfo) string { return "" }
