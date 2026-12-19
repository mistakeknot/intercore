//go:build !unix

package main

func checkoutIdentity(string, [3]string) (string, error) {
	return "", errHandoffInput
}
