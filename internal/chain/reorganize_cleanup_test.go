package chain

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

type reorgMockCloudExec struct {
	mu           sync.Mutex
	uploadRes    *CloudUploadResult
	uploadErr    error
	renameCalls  [][2]string
	moveCalls    [][2]string
	deleteCalls  []string
	deleteFIDs   []string
	statByPath   map[string]*CloudFileStat
}

func (m *reorgMockCloudExec) UploadToCloud(_ context.Context, _, _, targetCloudPath string) (*CloudUploadResult, error) {
	if m.uploadErr != nil {
		return nil, m.uploadErr
	}
	cp := *m.uploadRes
	if cp.CloudPath == "" {
		cp.CloudPath = targetCloudPath
	}
	return &cp, nil
}

func (m *reorgMockCloudExec) RenameCloudFile(_ context.Context, _, remoteFileID, newFileName string) error {
	m.mu.Lock()
	m.renameCalls = append(m.renameCalls, [2]string{remoteFileID, newFileName})
	m.mu.Unlock()
	return nil
}

func (m *reorgMockCloudExec) MoveCloudFile(_ context.Context, _, remoteFileID, targetCloudDir string) (*CloudUploadResult, error) {
	m.mu.Lock()
	m.moveCalls = append(m.moveCalls, [2]string{remoteFileID, targetCloudDir})
	m.mu.Unlock()
	return &CloudUploadResult{
		RemoteFileID: remoteFileID,
		PickCode:     "pc_moved",
		CloudPath:    filepath.ToSlash(filepath.Join(targetCloudDir, "moved.mkv")),
	}, nil
}

func (m *reorgMockCloudExec) StatCloudPath(_ context.Context, _, cloudPath string) (*CloudFileStat, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.statByPath != nil {
		if st, ok := m.statByPath[cloudPath]; ok {
			return st, nil
		}
	}
	return nil, os.ErrNotExist
}

func (m *reorgMockCloudExec) DeleteCloudFile(_ context.Context, _, remoteFileID, cloudPath string, _ bool) error {
	m.mu.Lock()
	m.deleteCalls = append(m.deleteCalls, cloudPath)
	m.deleteFIDs = append(m.deleteFIDs, remoteFileID)
	m.mu.Unlock()
	return nil
}

type reorgMockStrmWriter struct {
	mu           sync.Mutex
	written      []string
	forceWritten []bool
	deleted      []string
}

func (w *reorgMockStrmWriter) WriteAtomicStrm(_ context.Context, strmPath string, _ *domain.StrmRecord) error {
	w.mu.Lock()
	w.written = append(w.written, strmPath)
	w.forceWritten = append(w.forceWritten, false)
	w.mu.Unlock()
	return nil
}

func (w *reorgMockStrmWriter) WriteAtomicStrmForce(_ context.Context, strmPath string, _ *domain.StrmRecord, force bool) error {
	w.mu.Lock()
	w.written = append(w.written, strmPath)
	w.forceWritten = append(w.forceWritten, force)
	w.mu.Unlock()
	return nil
}

func (w *reorgMockStrmWriter) SafeDeleteStrm(_ context.Context, strmPath string) error {
	w.mu.Lock()
	w.deleted = append(w.deleted, strmPath)
	w.mu.Unlock()
	return nil
}

type reorgMockStrmStore struct {
	*mockStrmStore
	mu              sync.Mutex
	deletedCacheIDs []string
}

func newReorgMockStrmStore() *reorgMockStrmStore {
	return &reorgMockStrmStore{mockStrmStore: newMockStrmStore()}
}

func (s *reorgMockStrmStore) DeleteCloudFileCache(_ context.Context, _, remoteFileID string) error {
	s.mu.Lock()
	s.deletedCacheIDs = append(s.deletedCacheIDs, remoteFileID)
	s.mu.Unlock()
	return nil
}

type reorgMockRefresher struct {
	mu      sync.Mutex
	targets []string
}

func (r *reorgMockRefresher) ScheduleRefresh(_ context.Context, _, targetPath string, _ domain.MediaType) error {
	r.mu.Lock()
	r.targets = append(r.targets, targetPath)
	r.mu.Unlock()
	return nil
}

type reorgLocalExec struct{}

func (e *reorgLocalExec) TransferLocal(_ context.Context, srcPath, destPath string, mode TransferMode) error {
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return err
	}
	switch mode {
	case TransferModeLocalLink:
		_ = os.Remove(destPath)
		return os.Link(srcPath, destPath)
	case TransferModeLocalMove:
		return os.Rename(srcPath, destPath)
	default:
		b, err := os.ReadFile(srcPath)
		if err != nil {
			return err
		}
		return os.WriteFile(destPath, b, 0o644)
	}
}

func TestReorganizeCleanup115RenameAndStrm(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	srcFile := filepath.Join(tmpDir, "Show.S01E01.mkv")
	if err := os.WriteFile(srcFile, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldStrm := filepath.Join(tmpDir, "strm", "Wrong (2026)", "Season 01", "Wrong - S01E01.strm")
	if err := os.MkdirAll(filepath.Dir(oldStrm), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldStrm, []byte("http://old\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cloudExec := &reorgMockCloudExec{
		uploadRes: &CloudUploadResult{
			RemoteFileID: "fid_new_001",
			PickCode:     "pc_new_001",
			Rapid:        true,
			FileSize:     5,
		},
	}
	strmWriter := &reorgMockStrmWriter{}
	strmStore := newReorgMockStrmStore()
	refresher := &reorgMockRefresher{}

	tc := NewTransferChain(TransferChainDeps{
		Projector: domain.PathProjector{
			LocalRoot: filepath.Join(tmpDir, "local"),
			CloudRoot: "/media",
			StrmRoot:  filepath.Join(tmpDir, "strm"),
		},
		CloudExec:  cloudExec,
		StrmWriter: strmWriter,
		StrmStore:  strmStore,
		Refresher:  refresher,
	})
	defer tc.Close()

	rel, err := domain.NewMediaRelPath("日番/正确片名 (2026)/Season 01/正确片名 - S01E01.mkv")
	if err != nil {
		t.Fatal(err)
	}
	out, err := tc.Execute(ctx, TransferTask{
		Mode:         TransferModeLocalUpload115,
		SrcStorage:   "local",
		SrcPath:      srcFile,
		DestStorage:  "u115",
		StorageSlug:  "u115",
		MediaRelPath: rel,
		ReplaceOldTargets: []ReplacedTargetSnapshot{
			{
				LogID:        10,
				Dest:         "/media/欧美剧/Wrong (2026)/Season 01/Wrong - S01E01.mkv",
				DestStorage:  "u115",
				RemoteFileID: "fid_old_999",
				CloudPath:    "/media/欧美剧/Wrong (2026)/Season 01/Wrong - S01E01.mkv",
				StrmPath:     oldStrm,
			},
		},
	})
	if err != nil || !out.Status {
		t.Fatalf("整理失败: err=%v out=%+v", err, out)
	}

	if len(cloudExec.deleteFIDs) != 1 || cloudExec.deleteFIDs[0] != "fid_old_999" {
		t.Fatalf("应清理旧 115 文件 fid_old_999，实际=%v", cloudExec.deleteFIDs)
	}
	if len(strmStore.deletedCacheIDs) != 1 || strmStore.deletedCacheIDs[0] != "fid_old_999" {
		t.Fatalf("应清理旧 cloud_file_cache，实际=%v", strmStore.deletedCacheIDs)
	}
	if len(strmWriter.deleted) != 1 || strmWriter.deleted[0] != oldStrm {
		t.Fatalf("应通过 SafeDeleteStrm 清理旧 STRM，实际=%v", strmWriter.deleted)
	}
	// 新旧路径均应触发局部刷新
	if len(refresher.targets) < 2 {
		t.Fatalf("应同时刷新旧 STRM 与新 STRM 路径，实际=%v", refresher.targets)
	}
}

func TestReorganizeCleanup115SamePathOverwriteAndFailureGuard(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	srcFile := filepath.Join(tmpDir, "Movie.2024.mkv")
	if err := os.WriteFile(srcFile, []byte("movie"), 0o644); err != nil {
		t.Fatal(err)
	}
	rel, _ := domain.NewMediaRelPath("电影/沙丘2 (2024)/沙丘2 (2024).mkv")
	sameCloud := "/media/电影/沙丘2 (2024)/沙丘2 (2024).mkv"
	sameStrm := filepath.Join(tmpDir, "strm", "电影", "沙丘2 (2024)", "沙丘2 (2024).strm")

	// 1. 同路径覆写：应通过 ReplaceCloudFileID 删除旧 fileid，且 ForceOverwrite=true 重写 STRM，不误删同路径 STRM
	cloudExec := &reorgMockCloudExec{
		uploadRes: &CloudUploadResult{RemoteFileID: "fid_new_2", PickCode: "pc_2", Rapid: true, FileSize: 5},
		statByPath: map[string]*CloudFileStat{
			sameCloud: {RemoteFileID: "fid_old_1", Size: 5},
		},
	}
	strmWriter := &reorgMockStrmWriter{}
	strmStore := newReorgMockStrmStore()
	tc := NewTransferChain(TransferChainDeps{
		Projector: domain.PathProjector{
			LocalRoot: filepath.Join(tmpDir, "local"),
			CloudRoot: "/media",
			StrmRoot:  filepath.Join(tmpDir, "strm"),
		},
		CloudExec:  cloudExec,
		StrmWriter: strmWriter,
		StrmStore:  strmStore,
	})
	defer tc.Close()

	_, err := tc.Execute(ctx, TransferTask{
		Mode:          TransferModeLocalUpload115,
		OverwriteMode: "always",
		SrcStorage:    "local",
		SrcPath:       srcFile,
		DestStorage:   "u115",
		StorageSlug:   "u115",
		MediaRelPath:  rel,
		ReplaceOldTargets: []ReplacedTargetSnapshot{
			{
				LogID:        20,
				Dest:         sameCloud,
				DestStorage:  "u115",
				RemoteFileID: "fid_old_1",
				CloudPath:    sameCloud,
				StrmPath:     sameStrm,
			},
		},
	})
	if err != nil {
		t.Fatalf("同路径覆写失败: %v", err)
	}
	if len(cloudExec.deleteFIDs) != 1 || cloudExec.deleteFIDs[0] != "fid_old_1" {
		t.Fatalf("同路径覆写应删除旧 fileid fid_old_1，实际=%v", cloudExec.deleteFIDs)
	}
	if len(strmWriter.forceWritten) != 1 || !strmWriter.forceWritten[0] {
		t.Fatalf("同路径覆写应以 ForceOverwrite=true 重写 STRM，实际=%v", strmWriter.forceWritten)
	}
	if len(strmWriter.deleted) != 0 {
		t.Fatalf("同路径不应删掉刚写入的新 STRM，实际=%v", strmWriter.deleted)
	}

	// 2. 上传失败时绝不删除任何旧目标与旧 STRM
	failCloud := &reorgMockCloudExec{uploadErr: errors.New("mock 115 upload failed")}
	failWriter := &reorgMockStrmWriter{}
	tcFail := NewTransferChain(TransferChainDeps{
		Projector: domain.PathProjector{
			LocalRoot: filepath.Join(tmpDir, "local"),
			CloudRoot: "/media",
			StrmRoot:  filepath.Join(tmpDir, "strm"),
		},
		CloudExec:  failCloud,
		StrmWriter: failWriter,
	})
	defer tcFail.Close()

	_, err = tcFail.Execute(ctx, TransferTask{
		Mode:         TransferModeLocalUpload115,
		SrcStorage:   "local",
		SrcPath:      srcFile,
		DestStorage:  "u115",
		StorageSlug:  "u115",
		MediaRelPath: rel,
		ReplaceOldTargets: []ReplacedTargetSnapshot{
			{
				LogID:        21,
				Dest:         "/media/电影/旧名 (2024)/旧名.mkv",
				DestStorage:  "u115",
				RemoteFileID: "fid_must_keep",
				CloudPath:    "/media/电影/旧名 (2024)/旧名.mkv",
				StrmPath:     filepath.Join(tmpDir, "strm", "旧名.strm"),
			},
		},
	})
	if err == nil {
		t.Fatalf("预期上传失败，实际成功")
	}
	if len(failCloud.deleteFIDs) != 0 || len(failWriter.deleted) != 0 {
		t.Fatalf("上传失败绝不能删除旧目标或旧 STRM: cloudDel=%v strmDel=%v", failCloud.deleteFIDs, failWriter.deleted)
	}
}

func TestReorganizeCleanupLocalHardlinkProtectsSource(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	dlDir := filepath.Join(tmpDir, "downloads")
	libDir := filepath.Join(tmpDir, "library")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srcFile := filepath.Join(dlDir, "Anime.S01E01.mkv")
	if err := os.WriteFile(srcFile, []byte("seed-content"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldDest := filepath.Join(libDir, "欧美剧", "Wrong (2026)", "Season 01", "Wrong - S01E01.mkv")
	if err := os.MkdirAll(filepath.Dir(oldDest), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(srcFile, oldDest); err != nil {
		t.Fatal(err)
	}

	tc := NewTransferChain(TransferChainDeps{
		Projector: domain.PathProjector{LocalRoot: libDir},
		LocalExec: &reorgLocalExec{},
	})
	defer tc.Close()

	rel, _ := domain.NewMediaRelPath("日番/正确番剧 (2026)/Season 01/正确番剧 - S01E01.mkv")
	out, err := tc.Execute(ctx, TransferTask{
		Mode:          TransferModeLocalLink,
		OverwriteMode: "always",
		SrcStorage:    "local",
		SrcPath:       srcFile,
		DestStorage:   "local",
		MediaRelPath:  rel,
		ReplaceOldTargets: []ReplacedTargetSnapshot{
			{
				LogID:       30,
				Dest:        oldDest,
				DestStorage: "local",
			},
		},
	})
	if err != nil || !out.Status {
		t.Fatalf("本地硬链重新整理失败: err=%v out=%+v", err, out)
	}
	if _, err := os.Stat(out.DestPath); err != nil {
		t.Fatalf("新硬链目标文件应存在: %v", err)
	}
	if _, err := os.Stat(oldDest); !os.IsNotExist(err) {
		t.Fatalf("旧硬链目标文件应已被清理，实际 stat err=%v", err)
	}
	// 保种源文件必须毫发无损
	b, err := os.ReadFile(srcFile)
	if err != nil || string(b) != "seed-content" {
		t.Fatalf("保种源文件被破坏: err=%v content=%q", err, string(b))
	}
}

func TestReorganizeCloud115MoveSamePathSkipsMoveAndForcesStrm(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	sameCloud := "/media/日番/与你相恋到生命尽头 (2026)/Season 01/与你相恋到生命尽头 - S01E01.mkv"
	rel, err := domain.NewMediaRelPath("日番/与你相恋到生命尽头 (2026)/Season 01/与你相恋到生命尽头 - S01E01.mkv")
	if err != nil {
		t.Fatal(err)
	}

	cloudExec := &reorgMockCloudExec{}
	strmWriter := &reorgMockStrmWriter{}
	tc := NewTransferChain(TransferChainDeps{
		Projector: domain.PathProjector{
			LocalRoot: filepath.Join(tmpDir, "local"),
			CloudRoot: "/media",
			StrmRoot:  filepath.Join(tmpDir, "strm"),
		},
		CloudExec:  cloudExec,
		StrmWriter: strmWriter,
	})
	defer tc.Close()

	out, err := tc.Execute(ctx, TransferTask{
		Mode:            TransferModeCloud115Move,
		SrcStorage:      "u115",
		SrcPath:         sameCloud,
		SrcRemoteFileID: "fid_same_115",
		SrcPickCode:     "pc_same_115",
		DestStorage:     "u115",
		StorageSlug:     "u115",
		MediaRelPath:    rel,
		ReplaceOldTargets: []ReplacedTargetSnapshot{
			{
				LogID:        40,
				Dest:         sameCloud,
				DestStorage:  "u115",
				RemoteFileID: "fid_same_115",
				CloudPath:    sameCloud,
				StrmPath:     filepath.Join(tmpDir, "strm", "日番", "与你相恋到生命尽头 (2026)", "Season 01", "与你相恋到生命尽头 - S01E01.strm"),
			},
		},
	})
	if err != nil || !out.Status {
		t.Fatalf("云端同路径刷新失败: err=%v out=%+v", err, out)
	}
	if len(cloudExec.renameCalls) != 0 || len(cloudExec.moveCalls) != 0 {
		t.Fatalf("同云路径不应调用 Rename/Move: rename=%v move=%v", cloudExec.renameCalls, cloudExec.moveCalls)
	}
	if len(cloudExec.deleteFIDs) != 0 {
		t.Fatalf("同云路径不应删除原云端文件: deleted=%v", cloudExec.deleteFIDs)
	}
	if len(strmWriter.forceWritten) != 1 || !strmWriter.forceWritten[0] {
		t.Fatalf("同云路径应以 ForceOverwrite=true 强制刷新 STRM: %v", strmWriter.forceWritten)
	}
}
