package pluginhost

import (
	"fmt"
)

// memoryConsecutiveExceedThreshold 连续超限采样次数达到 2 次即触发终止并计入崩溃熔断。
const memoryConsecutiveExceedThreshold = 2

// resourceSampleFunc 允许在单元测试中注入自定义 RSS 采样函数；生产环境默认调用 processGroupRSSBytes。
var resourceSampleFunc = processGroupRSSBytes

// checkMemoryQuota 执行单次进程组内存采样并更新连续超限计数。
// 返回 exceeded=true 表示已连续 2 次超出配额，调用方应强杀进程组并计入连崩熔断。
func checkMemoryQuota(pgid int, maxMemoryMB int, prevExceedCount int) (rssBytes int64, nextExceedCount int, exceeded bool, err error) {
	if pgid <= 1 || maxMemoryMB <= 0 {
		return 0, 0, false, nil
	}
	rssBytes, err = resourceSampleFunc(pgid)
	if err != nil {
		return 0, prevExceedCount, false, err
	}
	limitBytes := int64(maxMemoryMB) * 1024 * 1024
	if rssBytes > limitBytes {
		nextExceedCount = prevExceedCount + 1
		if nextExceedCount >= memoryConsecutiveExceedThreshold {
			return rssBytes, nextExceedCount, true, nil
		}
		return rssBytes, nextExceedCount, false, nil
	}
	return rssBytes, 0, false, nil
}

func formatMemoryExceededError(rssBytes int64, maxMemoryMB int) error {
	usedMB := float64(rssBytes) / (1024.0 * 1024.0)
	return fmt.Errorf("插件进程组内存连续 %d 次超出配额 (%.1f MB > %d MB)，已强制终止", memoryConsecutiveExceedThreshold, usedMB, maxMemoryMB)
}
