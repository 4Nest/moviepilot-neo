package domain

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

var (
	// ErrInvalidMediaRelPath 表示相对媒体路径非法（含路径穿越、为空或误传 HTTP URL）。
	ErrInvalidMediaRelPath = errors.New("非法的媒体相对路径")
	// ErrHTTPURLAsCloudPath 表示严禁将 HTTP/HTTPS URL 写入 cloud_path。
	ErrHTTPURLAsCloudPath = errors.New("cloud_path 严禁写入 HTTP/HTTPS URL")
)

// MediaRelPath 是全系统单一路径投影真相源：始终为规范化、无前导斜杠、无 ".." 的 POSIX 相对路径。
type MediaRelPath string

// NewMediaRelPath 校验并构造规范化的 MediaRelPath。
func NewMediaRelPath(raw string) (MediaRelPath, error) {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if s == "" {
		return "", fmt.Errorf("%w: 路径为空", ErrInvalidMediaRelPath)
	}
	if err := AssertNotHTTPURL(s); err != nil {
		return "", err
	}
	cleaned := path.Clean("/" + s)
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "" || cleaned == "." || strings.HasPrefix(cleaned, "../") || cleaned == ".." {
		return "", fmt.Errorf("%w: %q", ErrInvalidMediaRelPath, raw)
	}
	// 原始输入中出现显式 ".." 段直接拒绝，杜绝静默消解路径穿越
	for _, seg := range strings.Split(s, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: 禁止包含路径穿越段 '..': %q", ErrInvalidMediaRelPath, raw)
		}
	}
	return MediaRelPath(cleaned), nil
}

// String 返回规范化相对路径字符串。
func (p MediaRelPath) String() string {
	return string(p)
}

// Dir 返回相对路径的父目录（顶级文件返回 ""）。
func (p MediaRelPath) Dir() string {
	d := path.Dir(string(p))
	if d == "." || d == "/" {
		return ""
	}
	return d
}

// Base 返回文件名。
func (p MediaRelPath) Base() string {
	return path.Base(string(p))
}

// WithStrmExt 将媒体相对路径的扩展名替换为 .strm。
func (p MediaRelPath) WithStrmExt() MediaRelPath {
	s := string(p)
	ext := path.Ext(s)
	if strings.EqualFold(ext, ".strm") {
		return p
	}
	if ext != "" {
		s = strings.TrimSuffix(s, ext)
	}
	return MediaRelPath(s + ".strm")
}

// AssertNotHTTPURL 强断言目标路径不是 HTTP/HTTPS URL（架构约束：strm_record.cloud_path 严禁存 URL）。
func AssertNotHTTPURL(p string) error {
	lower := strings.ToLower(strings.TrimSpace(p))
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return fmt.Errorf("%w: %q", ErrHTTPURLAsCloudPath, p)
	}
	return nil
}

// PathProjector 基于 MediaRelPath 纯函数推导本地路径、115 云端路径与 STRM 路径，杜绝各模块各自拼串冲突。
type PathProjector struct {
	LocalRoot string
	CloudRoot string
	StrmRoot  string
}

func normalizeRoot(root string) string {
	r := strings.TrimSpace(strings.ReplaceAll(root, "\\", "/"))
	if r == "" {
		return ""
	}
	r = path.Clean(r)
	if r == "/" {
		return "/"
	}
	return strings.TrimSuffix(r, "/")
}

// LocalPath 投影为本地完整路径。
func (pr PathProjector) LocalPath(rel MediaRelPath) string {
	root := normalizeRoot(pr.LocalRoot)
	if root == "" {
		return rel.String()
	}
	return path.Join(root, rel.String())
}

// CloudPath 投影为 115 云端规范路径（始终以 / 开头且绝非 HTTP URL）。
func (pr PathProjector) CloudPath(rel MediaRelPath) (string, error) {
	root := normalizeRoot(pr.CloudRoot)
	if root == "" {
		root = "/"
	}
	if !strings.HasPrefix(root, "/") {
		root = "/" + root
	}
	out := path.Join(root, rel.String())
	if err := AssertNotHTTPURL(out); err != nil {
		return "", err
	}
	return out, nil
}

// StrmPath 投影为本地 .strm 文件完整路径。
func (pr PathProjector) StrmPath(rel MediaRelPath) string {
	strmRel := rel.WithStrmExt()
	root := normalizeRoot(pr.StrmRoot)
	if root == "" {
		return strmRel.String()
	}
	return path.Join(root, strmRel.String())
}

// FromLocal 将本地路径反投影为 MediaRelPath。
func (pr PathProjector) FromLocal(absPath string) (MediaRelPath, error) {
	return trimRootToRel(absPath, pr.LocalRoot)
}

// FromCloud 将 115 云端路径反投影为 MediaRelPath。
func (pr PathProjector) FromCloud(cloudPath string) (MediaRelPath, error) {
	if err := AssertNotHTTPURL(cloudPath); err != nil {
		return "", err
	}
	return trimRootToRel(cloudPath, pr.CloudRoot)
}

// FromStrm 将本地 .strm 路径反投影为 MediaRelPath（保留 .strm 扩展或由调用方匹配）。
func (pr PathProjector) FromStrm(strmPath string) (MediaRelPath, error) {
	return trimRootToRel(strmPath, pr.StrmRoot)
}

func trimRootToRel(full, root string) (MediaRelPath, error) {
	normFull := path.Clean(strings.ReplaceAll(strings.TrimSpace(full), "\\", "/"))
	normRoot := normalizeRoot(root)
	if normRoot == "" || normRoot == "/" {
		return NewMediaRelPath(strings.TrimPrefix(normFull, "/"))
	}
	if normFull == normRoot {
		return "", fmt.Errorf("%w: 路径等于根目录 %q", ErrInvalidMediaRelPath, normRoot)
	}
	prefix := normRoot + "/"
	if !strings.HasPrefix(normFull, prefix) {
		return "", fmt.Errorf("%w: 路径 %q 不在根目录 %q 之下", ErrInvalidMediaRelPath, normFull, normRoot)
	}
	return NewMediaRelPath(strings.TrimPrefix(normFull, prefix))
}
