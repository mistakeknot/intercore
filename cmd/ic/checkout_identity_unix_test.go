//go:build unix

package main

import "testing"

func TestHandoffIdentityVector(t *testing.T) {
	dirs := [3][2]uint64{{1, 101}, {2, 202}, {3, 303}}
	const want = "183f58121531c6a97e16581280586cc2db9575c266adef775b7764a19efb41c6"
	if got, err := checkoutDigest("run42", dirs); err != nil || got != want {
		t.Fatalf("Clavain vector mismatch %q, %v", got, err)
	}
	dirs[1][1] = 0
	if got, err := checkoutDigest("run42", dirs); err == nil || got != "" {
		t.Fatal("accepted a zero inode")
	}
	if _, err := checkoutIdentity("run42", [3]string{t.TempDir(), "checkout_identity_unix_test.go", t.TempDir()}); err == nil {
		t.Fatal("accepted a regular file")
	}
}
