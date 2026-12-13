package chain

import (
	"context"
	"testing"
)

// TestIsTransientCancellationFailureExemptsEnvIOErrors 验证目标磁盘满、权限不足、路径锁与网络超时等环境侧故障
// 不会被误判为坏种拉黑，而源种子真实缺失/损坏仍会被正常拉黑换源。
func TestIsTransientCancellationFailureExemptsEnvIOErrors(t *testing.T) {
	ctx := context.Background()

	envFailures := []string{
		"open /media/strm/Anime/test.strm.tmp: no space left on device",
		"open /media/strm/Anime/Season 02/.test.strm.tmp: permission denied",
		"mkdir /media/strm: read-only file system",
		"获取路径锁失败 (Black.Clover.S02E04.mkv): context canceled",
		"read tcp 192.168.2.110: i/o timeout",
	}
	for _, reason := range envFailures {
		if !isTransientCancellationFailure(ctx, reason) {
			t.Fatalf("环境侧故障不应触发坏种拉黑: %q", reason)
		}
	}

	realBadTorrents := []string{
		"下载目录未发现可整理视频文件",
		"种子文件校验损坏或解压失败",
		"未找到匹配的媒体文件",
	}
	for _, reason := range realBadTorrents {
		if isTransientCancellationFailure(ctx, reason) {
			t.Fatalf("源种子真实损坏/缺文件应触发坏种拉黑: %q", reason)
		}
	}
}
