//go:build !windows

package platform

import "errors"

func QuarantineMappedImages(string) (int, error) {
	return 0, errors.New("mapped image quarantine is Windows-only")
}
