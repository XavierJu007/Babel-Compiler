//go:build windows

package main

import "os"

func isOwnedByCurrentUser(info os.FileInfo) bool {
	return info != nil
}
