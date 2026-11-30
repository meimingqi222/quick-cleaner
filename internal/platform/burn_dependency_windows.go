package platform

import (
	"context"
	"slices"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// ReadBurnDependencyProviders reads WiX Burn's dependency reference registry.
// The data is vendor-written chain evidence: provider key -> package product
// code, plus the bundle provider keys that still depend on it.
func ReadBurnDependencyProviders(ctx context.Context) []BurnDependencyProvider {
	roots := []struct {
		key        registry.Key
		perMachine bool
	}{
		{registry.LOCAL_MACHINE, true},
		{registry.CURRENT_USER, false},
	}
	var out []BurnDependencyProvider
	for _, root := range roots {
		if ctx.Err() != nil {
			break
		}
		key, err := registry.OpenKey(root.key, `SOFTWARE\Classes\Installer\Dependencies`, registry.READ)
		if err != nil {
			continue
		}
		names, _ := key.ReadSubKeyNames(-1)
		key.Close()
		for _, name := range names {
			if ctx.Err() != nil {
				break
			}
			provider, ok := readBurnDependencyProvider(root.key, name, root.perMachine)
			if ok {
				out = append(out, provider)
			}
		}
	}
	return out
}

func readBurnDependencyProvider(root registry.Key, name string, perMachine bool) (BurnDependencyProvider, bool) {
	path := `SOFTWARE\Classes\Installer\Dependencies\` + name
	key, err := registry.OpenKey(root, path, registry.READ)
	if err != nil {
		return BurnDependencyProvider{}, false
	}
	provider := BurnDependencyProvider{Key: name, PerMachine: perMachine}
	if value, _, err := key.GetStringValue(""); err == nil {
		provider.ProductCode = strings.TrimSpace(value)
	}
	if value, _, err := key.GetStringValue("DisplayName"); err == nil {
		provider.DisplayName = strings.TrimSpace(value)
	}
	if value, _, err := key.GetStringValue("Version"); err == nil {
		provider.Version = strings.TrimSpace(value)
	}
	key.Close()
	dependentsKey, err := registry.OpenKey(root, path+`\Dependents`, registry.READ)
	if err == nil {
		dependents, _ := dependentsKey.ReadSubKeyNames(-1)
		dependentsKey.Close()
		for _, dependent := range dependents {
			dependent = strings.TrimSpace(dependent)
			if dependent != "" && !slices.ContainsFunc(provider.Dependents, func(existing string) bool { return strings.EqualFold(existing, dependent) }) {
				provider.Dependents = append(provider.Dependents, dependent)
			}
		}
	}
	return provider, provider.ProductCode != "" || len(provider.Dependents) != 0
}
