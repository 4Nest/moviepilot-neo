package chain

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

type captureRefresher struct {
	mu      sync.Mutex
	targets []string
}

func (r *captureRefresher) ScheduleRefresh(_ context.Context, _ string, targetPath string, _ domain.MediaType) error {
	r.mu.Lock()
	r.targets = append(r.targets, targetPath)
	r.mu.Unlock()
	return nil
}

func (r *captureRefresher) FlushRefreshes(_ context.Context) error { return nil }

func makeTempBlurayDir(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "Dune.2021.BDMV")
	if err := os.MkdirAll(filepath.Join(root, "BDMV", "STREAM"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "BDMV", "index.bdmv"), []byte("INDX0200"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "BDMV", "STREAM", "00001.m2ts"), []byte("fake-m2ts-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// TestExecuteCloud115BlurayDirRefreshUsesLocalStrmNotCloudPath 验证 P1-6：
// BDMV 上传 115 后优先使用本地 STRM 路径触发 ScheduleRefresh，绝不直接传入 115 云端虚拟路径。
func TestExecuteCloud115BlurayDirRefreshUsesLocalStrmNotCloudPath(t *testing.T) {
	ctx := context.Background()
	srcDir := makeTempBlurayDir(t)
	rel, err := domain.NewMediaRelPath("Movies/Dune (2021)")
	if err != nil {
		t.Fatal(err)
	}

	// 场景 1：配置了 Projector.StrmRoot -> 应传本地 STRM 路径，绝非云端路径
	ref1 := &captureRefresher{}
	tc1 := NewTransferChain(TransferChainDeps{
		CloudExec: &mockCloudTransfer{},
		Refresher: ref1,
		Projector: domain.PathProjector{
			CloudRoot: "/115_cloud",
			StrmRoot:  "/local/strm",
		},
	})
	out1, err := tc1.Execute(ctx, TransferTask{
		SrcPath:      srcDir,
		SrcStorage:   "local",
		DestStorage:  "u115",
		StorageSlug:  "u115",
		Mode:         TransferModeLocalUpload115,
		MediaRelPath: rel,
		Media:        &domain.MediaInfo{Title: "Dune", Type: domain.MediaTypeMovie},
	})
	if err != nil || !out1.Status {
		t.Fatalf("BDMV 上传 115 失败: err=%v out=%+v", err, out1)
	}
	if len(ref1.targets) != 1 || ref1.targets[0] != "/local/strm/Movies/Dune (2021)" {
		t.Fatalf("BDMV 上传 115 应传本地 STRM 路径触发刷新，实际=%v", ref1.targets)
	}

	// 场景 2：未配置本地 StrmRoot 与 StrmPathResolver -> 绝不把 115 云端路径传给 ScheduleRefresh
	ref2 := &captureRefresher{}
	tc2 := NewTransferChain(TransferChainDeps{
		CloudExec: &mockCloudTransfer{},
		Refresher: ref2,
		Projector: domain.PathProjector{
			CloudRoot: "/115_cloud",
		},
	})
	out2, err := tc2.Execute(ctx, TransferTask{
		SrcPath:      srcDir,
		SrcStorage:   "local",
		DestStorage:  "u115",
		StorageSlug:  "u115",
		Mode:         TransferModeLocalUpload115,
		MediaRelPath: rel,
		Media:        &domain.MediaInfo{Title: "Dune", Type: domain.MediaTypeMovie},
	})
	if err != nil || !out2.Status {
		t.Fatalf("无 StrmRoot 场景 BDMV 上传 115 失败: err=%v out=%+v", err, out2)
	}
	if len(ref2.targets) != 0 {
		t.Fatalf("无本地 STRM 路径时绝不应直接传 115 云端路径刷新，实际=%v", ref2.targets)
	}
}
