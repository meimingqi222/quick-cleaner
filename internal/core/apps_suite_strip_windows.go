package core

import (
	"context"
	"errors"
	"syscall"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

// nativeSuiteStripOps wires the strip path to live Windows Installer facts and
// the same registry tree deletion the residual cleaner already uses.
func nativeSuiteStripOps(ctx context.Context) suiteStripOps {
	adapter := platform.WindowsResidualCleanAdapter{Context: ctx}
	return suiteStripOps{
		deleteKey: func(root, path string) error {
			return adapter.DeleteRegistry(root, path, "", false)
		},
		notFound: func(err error) bool {
			return errors.Is(err, syscall.ERROR_FILE_NOT_FOUND)
		},
		installed: platform.MSIProductInstalled,
		productFact: func(code string) (name, publisher, version string, ok bool) {
			product, found := platform.ReadMSIProduct(code)
			if !found {
				return "", "", "", false
			}
			return product.ProductName, product.Publisher, product.Version, true
		},
	}
}

type nativeStripFactsImpl struct{}

func (nativeStripFactsImpl) installed(code string) bool { return platform.MSIProductInstalled(code) }
func (nativeStripFactsImpl) productName(code string) string {
	product, _ := platform.ReadMSIProduct(code)
	return product.ProductName
}

func nativeStripFacts() stripFacts { return nativeStripFactsImpl{} }
