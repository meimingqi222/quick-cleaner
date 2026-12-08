package ui

// Copy follows the currently rendered Rust tray, not unused legacy tray strings.
type trayPopoverCopy struct {
	title, disks, hardware, loading, free, volumes, memory, unavailable string
	topMemory, analyze, processes, tools, main, quit, close             string
	leftovers, review                                                   string
	snooze, snooze7d, ignore, restore, suppressed, snoozed, ignored     string
	emptyDirs                                                           string
}

func trayPopoverStrings(l Language) trayPopoverCopy {
	if l == English {
		return trayPopoverCopy{
			title: "QuickCleaner Space Lens", disks: "Disk Space Usage", hardware: "Hardware Status",
			loading: "Loading…", free: "Free %s", volumes: "(%d vols)", memory: "RAM %d%%",
			unavailable: "Temperature unavailable", topMemory: "Top Memory",
			analyze: "Analyze", processes: "Processes",
			tools: "Quick Tools", main: "Open QuickCleaner", quit: "Quit QuickCleaner", close: "Close Window",
			leftovers: "Uninstalled leftovers", review: "Review",
			snooze: "Snooze 24h", snooze7d: "Snooze 7d",
			ignore: "Ignore", restore: "Restore",
			suppressed: "Hidden candidate batches", snoozed: "Snoozed", ignored: "Ignored",
			emptyDirs: "empty folders",
		}
	}
	return trayPopoverCopy{
		title: "QuickCleaner 空间透镜", disks: "磁盘空间占用", hardware: "硬件核心状态",
		loading: "正在读取…", free: "剩余 %s", volumes: "(%d 卷)", memory: "内存 %d%%",
		unavailable: "温度不可用", topMemory: "内存排行", analyze: "分析", processes: "查看进程", tools: "快捷功能",
		main: "打开主界面", quit: "退出程序", close: "关闭窗口",
		leftovers: "已卸载应用残留", review: "复核",
		snooze: "稍后 24 小时", snooze7d: "稍后 7 天",
		ignore: "不再提示", restore: "恢复显示",
		suppressed: "已隐藏的候选批次", snoozed: "已延后", ignored: "已忽略",
		emptyDirs: "空目录",
	}
}
