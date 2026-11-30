package platform

// MSIProduct is the Windows Installer truth for one installed product. It is
// inventory evidence only: callers still have to decide whether a product may
// be orchestrated as part of a suite.
type MSIProduct struct {
	ProductCode     string
	ProductName     string
	Version         string
	Publisher       string
	InstallLocation string
	InstallSource   string
	LocalPackage    string
	PackageCode     string
	UpgradeCode     string

	CachedPackagePresent bool
	CachedPackageValid   bool
}
