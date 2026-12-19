package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/residuals"
)

// wingetCodeMask matches the family of exit codes the winget CLI returns
// (0x8A15xxxx), which is how a package-manager refusal shows up here.
const wingetCodeMask = 0xffff0000
const wingetCodeFamily = 0x8a150000

// uninstallFailureNotice says what failed, that nothing was deleted, and where the
// user can go next. The uninstaller's own English text stays in the log and the
// history record; the page speaks the UI language and carries the exit code so the
// failure can still be reported to support.
func uninstallFailureNotice(err error) core.Text {
	if errors.Is(err, context.Canceled) {
		return core.NewText("已取消卸载。如需继续，请刷新应用列表后重试。", "Uninstall cancelled. Refresh the app list to try again.")
	}
	var suiteStep *residuals.SuiteStepError
	if errors.As(err, &suiteStep) {
		code := fmt.Sprintf("%#x", suiteStep.ExitCode)
		return core.NewText(
			fmt.Sprintf("组件「%s」的 MSI 恢复卸载失败（%s）；已停止后续组件，未使用删除文件兜底。已完成的组件不会回滚，可关闭相关程序后重试。", suiteStep.ProductName, code),
			fmt.Sprintf("MSI recovery uninstall failed for component \"%s\" (%s); later components were stopped and no file-deletion fallback was used. Completed components are not rolled back. Close related programs and retry.", suiteStep.ProductName, code),
		)
	}
	var suiteIncomplete *residuals.SuiteStepIncompleteError
	if errors.As(err, &suiteIncomplete) {
		return core.NewText(
			fmt.Sprintf("组件「%s」的卸载程序已退出，但 Windows Installer 仍显示它已安装；已停止后续组件，未使用删除文件兜底。", suiteIncomplete.ProductName),
			fmt.Sprintf("The uninstaller for component \"%s\" exited, but Windows Installer still reports it as installed; later components were stopped and no file-deletion fallback was used.", suiteIncomplete.ProductName),
		)
	}
	var suiteCache *residuals.SuiteCacheInvalidError
	if errors.As(err, &suiteCache) {
		return core.NewText(
			fmt.Sprintf("组件「%s」的 Windows Installer 缓存缺失或已变化；已停止恢复卸载，未使用删除文件兜底。", suiteCache.ProductName),
			fmt.Sprintf("The Windows Installer cache for component \"%s\" is missing or changed; recovery uninstall stopped and no file-deletion fallback was used.", suiteCache.ProductName),
		)
	}
	var suiteReboot *residuals.SuiteRebootRequiredError
	if errors.As(err, &suiteReboot) {
		return core.NewText(
			fmt.Sprintf("组件「%s」卸载后需要重启；请重启系统，然后再运行恢复卸载。未使用删除文件兜底。", suiteReboot.ProductName),
			fmt.Sprintf("Component \"%s\" requires a reboot. Restart Windows, then run recovery uninstall again. No file-deletion fallback was used.", suiteReboot.ProductName),
		)
	}
	var appxErr *residuals.AppxUninstallError
	if errors.As(err, &appxErr) {
		code := fmt.Sprintf("%#x", appxErr.Code)
		return core.NewText(
			fmt.Sprintf("Windows 应用包管理器卸载失败（%s）；未删除任何文件。请先关闭该应用后重试，或到「设置 → 应用」移除。", code),
			fmt.Sprintf("Windows Package Manager failed to uninstall the Store app (%s); nothing was deleted. Close the app and retry, or remove it from Settings → Apps.", code),
		)
	}
	var exited *residuals.UninstallerExitError
	if errors.As(err, &exited) {
		code := fmt.Sprintf("%#x", exited.Code)
		if exited.Code&wingetCodeMask == wingetCodeFamily {
			if exited.Forced {
				// The product already retried with --force; suggesting it again would be
				// advice the user cannot act on.
				return core.NewText(
					fmt.Sprintf("已自动加 --force 重试，官方卸载器（winget）仍然失败（%s）；未删除任何文件。可在终端运行 winget uninstall 查看详细原因。", code),
					fmt.Sprintf("Retried with --force and the official uninstaller (winget) still failed (%s); nothing was deleted. Run winget uninstall in a terminal for the detailed reason.", code),
				)
			}
			return core.NewText(
				fmt.Sprintf("官方卸载器（winget）异常退出（%s）；未删除任何文件。可在终端运行 winget uninstall 查看详细原因。", code),
				fmt.Sprintf("The official uninstaller (winget) failed (%s); nothing was deleted. Run winget uninstall in a terminal for the detailed reason.", code),
			)
		}
		return core.NewText(
			fmt.Sprintf("官方卸载器异常退出（%s）；未删除任何文件。请用应用自带的卸载入口重试。", code),
			fmt.Sprintf("The official uninstaller failed (%s); nothing was deleted. Retry from the app's own uninstaller.", code),
		)
	}
	// winget 指令不能指给「设置 → 应用」：它的 UninstallString 就是同一条
	// `winget uninstall` 命令，指过去只会再撞一次同样的拒绝。
	if errors.Is(err, residuals.ErrUninstallNotSettled) {
		return core.NewText(
			"卸载器已退出，但安装没有落定；文件可能仍被占用。请退出该应用后重试。",
			"The uninstaller exited but the installation did not settle; files may still be in use. Quit the app and retry.",
		)
	}
	var registered *residuals.StillRegisteredError
	if errors.As(err, &registered) {
		return core.NewText(
			fmt.Sprintf("卸载器已退出，但「%s」仍登记在应用列表里。请到「设置 → 应用」确认后再处理。", registered.Name),
			fmt.Sprintf("The uninstaller exited but \"%s\" is still registered. Check Settings → Apps before trying again.", registered.Name),
		)
	}
	// Unknown failures keep their own wording: inventing a translation for an error
	// nobody classified would hide what the platform actually said.
	return core.SameText(err.Error())
}
