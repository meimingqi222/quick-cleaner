//go:build !windows

package platform

import "context"

func ReadMSIProducts(context.Context) []MSIProduct { return nil }
func MSIProductInstalled(string) bool              { return false }
func ReadMSIProduct(string) (MSIProduct, bool)     { return MSIProduct{}, false }
func MsiExecPath() string                          { return "" }
