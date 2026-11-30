//go:build !windows

package core

func nativeSuiteStripOps() suiteStripOps { return suiteStripOps{} }

type nativeStripFactsUnsupported struct{}

func (nativeStripFactsUnsupported) installed(string) bool     { return false }
func (nativeStripFactsUnsupported) productName(string) string { return "" }

func nativeStripFacts() stripFacts { return nativeStripFactsUnsupported{} }
