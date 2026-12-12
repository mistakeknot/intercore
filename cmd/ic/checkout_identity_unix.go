//go:build unix

package main

import (
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/mistakeknot/intercore/internal/handoff"
)

// Keep the root, common directory and Git directory in the same order as
// Clavain's standalone draft. A filesystem observation is local evidence.
func checkoutIdentity(id string, paths [3]string) (string, error) {
	var dirs [3][2]uint64
	for i, path := range paths {
		info, err := os.Stat(path)
		if err != nil || !info.IsDir() {
			return "", errHandoffInput
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || st == nil {
			return "", errHandoffInput
		}
		dirs[i] = [2]uint64{uint64(st.Dev), uint64(st.Ino)}
	}
	return checkoutDigest(id, dirs)
}

func checkoutDigest(id string, dirs [3][2]uint64) (string, error) {
	fields := []string{"checkout-identity-v1", id}
	for _, dir := range dirs {
		if dir[1] == 0 {
			return "", errHandoffInput
		}
		fields = append(fields, strconv.FormatUint(dir[0], 10), strconv.FormatUint(dir[1], 10))
	}
	return handoff.SHA([]byte(strings.Join(fields, "\x00"))), nil
}
