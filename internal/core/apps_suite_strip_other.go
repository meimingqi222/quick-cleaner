//go:build !windows

package core

import "context"

func nativeSuiteStripOps(context.Context) suiteStripOps { return suiteStripOps{} }

type nativeStripFactsUnsupported struct{}

func (nativeStripFactsUnsupported) installed(string) bool     { return false }
func (nativeStripFactsUnsupported) productName(string) string { return "" }

func nativeStripFacts() stripFacts { return nativeStripFactsUnsupported{} }
