//go:build !windows

package platform

import "context"

func ReadMSIProductInventory(context.Context) ([]MSIProduct, bool) { return nil, false }
func MSIProductInstalled(string) bool                              { return false }
func ReadMSIProduct(string) (MSIProduct, bool)                     { return MSIProduct{}, false }
func ValidateMSIProduct(p MSIProduct) MSIProduct                   { return p }
func MsiExecPath() string                                          { return "" }
