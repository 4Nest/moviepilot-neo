package cloud115

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	defaultReadBufSize    = 4 * 1024 * 1024  // 4 MiB 顺序读取缓冲
	defaultDropBehindSize = 32 * 1024 * 1024 // 32 MiB 页缓存滞后回收窗口
)

var osPageSize = func() int64 {
	ps := int64(os.Getpagesize())
	if ps < 4096 {
		return 4096
	}
	return ps
}()

func alignDownPage(v int64) int64 {
	if v <= 0 {
		return 0
	}
	return (v / osPageSize) * osPageSize
}

// FileIdentity 构造本地文件的强身份五元组 [绝对路径, st_dev, st_ino, st_size, st_mtime_ns]。
type FileIdentity struct {
	Path    string `json:"path"`
	Dev     uint64 `json:"dev"`
	Ino     uint64 `json:"ino"`
	Size    int64  `json:"size"`
	MtimeNS int64  `json:"mtime_ns"`
}

func BuildFileIdentity(localPath string) (FileIdentity, error) {
	abs, err := filepath.Abs(localPath)
	if err != nil {
		return FileIdentity{}, err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return FileIdentity{}, err
	}
	dev, ino := statDevIno(fi)
	return FileIdentity{
		Path:    abs,
		Dev:     dev,
		Ino:     ino,
		Size:    fi.Size(),
		MtimeNS: fi.ModTime().UnixNano(),
	}, nil
}

// DropBehindReader 包装 os.File 实现顺序预读与按页对齐滞后释放内核页缓存，避免容器上传大文件 OOM。
type DropBehindReader struct {
	file         *os.File
	dropBehind   int64
	pos          int64
	droppedUntil int64
	closed       bool
}

func NewDropBehindReader(f *os.File, dropBehind int64) *DropBehindReader {
	if dropBehind <= 0 {
		dropBehind = defaultDropBehindSize
	}
	cur, _ := f.Seek(0, io.SeekCurrent)
	r := &DropBehindReader{
		file:         f,
		dropBehind:   dropBehind,
		pos:          cur,
		droppedUntil: alignDownPage(cur),
	}
	fadviseSequential(f)
	return r
}

func (r *DropBehindReader) dropRange(start, end int64) {
	s := alignDownPage(start)
	e := alignDownPage(end)
	if e <= s {
		return
	}
	fadviseDontNeed(r.file, s, e-s)
	if e > r.droppedUntil {
		r.droppedUntil = e
	}
}

func (r *DropBehindReader) Read(p []byte) (int, error) {
	n, err := r.file.Read(p)
	if n > 0 {
		r.pos += int64(n)
		target := r.pos - r.dropBehind
		if target > r.droppedUntil {
			r.dropRange(r.droppedUntil, target)
		}
	}
	return n, err
}

func (r *DropBehindReader) Seek(offset int64, whence int) (int64, error) {
	pos, err := r.file.Seek(offset, whence)
	if err != nil {
		return pos, err
	}
	r.pos = pos
	aligned := alignDownPage(pos)
	if aligned < r.droppedUntil {
		r.droppedUntil = aligned
	}
	return pos, nil
}

// ReleaseConsumed 立即回收当前已消费区间的干净页缓存（适合每个分片上传确认后调用）。
func (r *DropBehindReader) ReleaseConsumed() {
	if r.closed || r.pos <= r.droppedUntil {
		return
	}
	r.dropRange(r.droppedUntil, r.pos)
}

func (r *DropBehindReader) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	fadviseDontNeed(r.file, 0, 0)
	return r.file.Close()
}

// CalcUploadDigests 单遍流式计算完整文件 SHA1（小写 40 hex）与前 128MiB preid（小写 40 hex）。
func CalcUploadDigests(localPath string) (fullSHA1 string, preID string, err error) {
	f, err := os.Open(localPath)
	if err != nil {
		return "", "", err
	}
	reader := NewDropBehindReader(f, defaultDropBehindSize)
	defer reader.Close()

	fullHash := sha1.New()
	preHash := sha1.New()

	buf := make([]byte, defaultReadBufSize)
	var totalRead int64
	for {
		n, rerr := reader.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			_, _ = fullHash.Write(chunk)
			if totalRead < PreIDBytes {
				remain := PreIDBytes - totalRead
				take := int64(n)
				if take > remain {
					take = remain
				}
				_, _ = preHash.Write(chunk[:take])
			}
			totalRead += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", "", rerr
		}
	}
	return hex.EncodeToString(fullHash.Sum(nil)), hex.EncodeToString(preHash.Sum(nil)), nil
}

// CalcRangeSHA1 流式计算文件 [start, end] 闭区间内容的大写 SHA1，用于 115 700/701 二次认证。
func CalcRangeSHA1(localPath string, start, end int64) (string, error) {
	if start < 0 || end < start {
		return "", fmt.Errorf("cloud115: 非法二次认证区间 [%d, %d]", start, end)
	}
	f, err := os.Open(localPath)
	if err != nil {
		return "", err
	}
	reader := NewDropBehindReader(f, defaultDropBehindSize)
	defer reader.Close()

	if _, err := reader.Seek(start, io.SeekStart); err != nil {
		return "", err
	}

	h := sha1.New()
	remaining := end - start + 1
	buf := make([]byte, 1024*1024)
	for remaining > 0 {
		want := int64(len(buf))
		if remaining < want {
			want = remaining
		}
		n, rerr := reader.Read(buf[:want])
		if n > 0 {
			_, _ = h.Write(buf[:n])
			remaining -= int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", rerr
		}
	}
	return strings.ToUpper(hex.EncodeToString(h.Sum(nil))), nil
}
