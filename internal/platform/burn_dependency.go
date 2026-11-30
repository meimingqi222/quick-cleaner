package platform

// BurnDependencyProvider is WiX Burn dependency-reference evidence for one
// chained package. ProductCode is inventory evidence only; core decides whether
// the package is private enough to orchestrate.
type BurnDependencyProvider struct {
	Key, ProductCode, DisplayName, Version string
	Dependents                             []string
	PerMachine                             bool
}
