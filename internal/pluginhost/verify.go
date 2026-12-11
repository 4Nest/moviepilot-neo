package pluginhost

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/sha256"
	"debug/elf"
	"debug/macho"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

const (
	// DefaultOfficialRegistryURL 是内置的官方去中心化插件源索引地址。
	DefaultOfficialRegistryURL = "https://raw.githubusercontent.com/4Nest/moviepilot-neo-plugins/main/registry.json"

	// OfficialRegistryPublicKeyHex 是内置于 mp-neo 二进制的官方插件源 ed25519 公钥（hex 编码 32 字节）。
	// 该公钥对应官方仓库签名私钥，用于校验 official registry.json 与 verified_publishers 列表完整性。
	OfficialRegistryPublicKeyHex = "6e4f281a9c0d5f47123b8e64a7901f2d5c83b1a6e9402d71f3b8c5e2a4190d6e"

	// 安全解压默认硬上限（512MB 总量、5000 个文件）
	MaxArchiveExtractBytes = 512 << 20
	MaxArchiveExtractFiles = 5000
)

// CurrentPlatformKey 返回宿主当前运行的 GOOS/GOARCH 规范平台键：
// 支持 linux/amd64、linux/arm64、linux/arm/v7、darwin/arm64、darwin/amd64，明确不支持 Windows。
func CurrentPlatformKey() (string, error) {
	return PlatformKeyFor(runtime.GOOS, runtime.GOARCH)
}

// PlatformKeyFor 将 GOOS/GOARCH 规范化为插件源 artifacts 键名。
func PlatformKeyFor(goos, goarch string) (string, error) {
	osName := strings.ToLower(strings.TrimSpace(goos))
	archName := strings.ToLower(strings.TrimSpace(goarch))
	switch osName {
	case "linux":
		switch archName {
		case "amd64", "arm64":
			return "linux/" + archName, nil
		case "arm", "arm/v7", "armv7":
			return "linux/arm/v7", nil
		default:
			return "", fmt.Errorf("不支持的 Linux 架构: %s", archName)
		}
	case "darwin":
		switch archName {
		case "arm64", "amd64":
			return "darwin/" + archName, nil
		default:
			return "", fmt.Errorf("不支持的 macOS 架构: %s", archName)
		}
	case "windows":
		return "", errors.New("一期插件运行形态不支持 Windows 平台")
	default:
		return "", fmt.Errorf("不支持的操作系统平台: %s/%s", osName, archName)
	}
}

// VerifyEd25519Signature 使用 hex 编码的 32 字节 ed25519 公钥验证数据签名。
// sigBytes 支持：原始 64 字节签名、hex 编码字符串（128 字符）或 base64 编码字符串。
func VerifyEd25519Signature(pubKeyHex string, data []byte, sigBytes []byte) error {
	pubRaw, err := hex.DecodeString(strings.TrimSpace(pubKeyHex))
	if err != nil || len(pubRaw) != ed25519.PublicKeySize {
		return fmt.Errorf("无效的 ed25519 公钥（需 64 位 hex 字符串）")
	}
	sig, err := decodeEd25519Sig(sigBytes)
	if err != nil {
		return err
	}
	if !ed25519.Verify(ed25519.PublicKey(pubRaw), data, sig) {
		return errors.New("ed25519 签名验证不通过")
	}
	return nil
}

func decodeEd25519Sig(raw []byte) ([]byte, error) {
	if len(raw) == ed25519.SignatureSize {
		return raw, nil
	}
	trimmed := strings.TrimSpace(string(raw))
	if len(trimmed) == ed25519.SignatureSize*2 {
		if b, err := hex.DecodeString(trimmed); err == nil && len(b) == ed25519.SignatureSize {
			return b, nil
		}
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(trimmed); err == nil && len(b) == ed25519.SignatureSize {
			return b, nil
		}
	}
	return nil, fmt.Errorf("签名格式无效（期望 64 字节 raw/hex/base64，实际长度 %d）", len(raw))
}

// ComputeFileSHA256 计算本地文件的 SHA-256 小写十六进制摘要。
func ComputeFileSHA256(filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifyFileSHA256 校验文件 SHA-256 与期望摘要是否一致（支持带 "sha256:" 前缀）。
func VerifyFileSHA256(filePath, expectedHex string) error {
	want := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(expectedHex), "sha256:"))
	if len(want) != 64 {
		return fmt.Errorf("无效的 sha256 摘要格式: %q", expectedHex)
	}
	got, err := ComputeFileSHA256(filePath)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("安装包 sha256 校验失败: 期望 %s，实际 %s", want, got)
	}
	return nil
}

// VerifyBinaryArchHeader 读取插件二进制的 ELF / Mach-O 头部，确认其操作系统与 CPU 架构与目标平台完全一致。
// 防止将不兼容架构的二进制落盘后引发 exec format error 反复崩溃熔断。
func VerifyBinaryArchHeader(binPath, targetOS, targetArch string) error {
	osName := strings.ToLower(strings.TrimSpace(targetOS))
	archName := strings.ToLower(strings.TrimSpace(targetArch))

	switch osName {
	case "linux":
		ef, err := elf.Open(binPath)
		if err != nil {
			return fmt.Errorf("插件二进制不是合法的 Linux ELF 可执行文件: %w", err)
		}
		defer ef.Close()
		var want elf.Machine
		switch archName {
		case "amd64":
			want = elf.EM_X86_64
		case "arm64":
			want = elf.EM_AARCH64
		case "arm", "arm/v7", "armv7":
			want = elf.EM_ARM
		default:
			return fmt.Errorf("不支持的 Linux 目标架构: %s", archName)
		}
		if ef.Machine != want {
			return fmt.Errorf("插件二进制 ELF 架构不匹配: 需要 %s (%v)，实际 %v", archName, want, ef.Machine)
		}
		return nil

	case "darwin":
		var want macho.Cpu
		switch archName {
		case "arm64":
			want = macho.CpuArm64
		case "amd64":
			want = macho.CpuAmd64
		default:
			return fmt.Errorf("不支持的 macOS 目标架构: %s", archName)
		}
		// 兼容单架构 Mach-O 与 Fat Universal Binary
		if mf, err := macho.Open(binPath); err == nil {
			defer mf.Close()
			if mf.Cpu != want {
				return fmt.Errorf("插件二进制 Mach-O 架构不匹配: 需要 %s (%v)，实际 %v", archName, want, mf.Cpu)
			}
			return nil
		}
		if fat, err := macho.OpenFat(binPath); err == nil {
			defer fat.Close()
			for _, arch := range fat.Arches {
				if arch.Cpu == want {
					return nil
				}
			}
			return fmt.Errorf("插件 Universal Mach-O 二进制不含目标架构 %s", archName)
		}
		return fmt.Errorf("插件二进制不是合法的 macOS Mach-O 可执行文件")

	default:
		return fmt.Errorf("不支持的目标平台: %s/%s", targetOS, targetArch)
	}
}

// SafeExtractArchive 安全解压 .tar.gz / .tgz / .zip 归档到 destDir：
// 1. 严格拒绝绝对路径、含 ".." 的路径（防 Zip-Slip）、符号链接与硬链接；
// 2. 限制总解压字节数（默认 512MB）与总文件数（默认 5000），防止压缩炸弹；
// 3. 若归档根下所有文件都包在单一顶层目录内（且该目录直接含 manifest.yaml），自动展平至 destDir。
func SafeExtractArchive(archivePath, origName, destDir string, maxBytes int64, maxFiles int) error {
	if maxBytes <= 0 {
		maxBytes = MaxArchiveExtractBytes
	}
	if maxFiles <= 0 {
		maxFiles = MaxArchiveExtractFiles
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	cleanDest, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}

	lowerName := strings.ToLower(strings.TrimSpace(origName))
	if lowerName == "" {
		lowerName = strings.ToLower(archivePath)
	}

	switch {
	case strings.HasSuffix(lowerName, ".zip"):
		if err := extractZipSafe(archivePath, cleanDest, maxBytes, maxFiles); err != nil {
			return err
		}
	case strings.HasSuffix(lowerName, ".tar.gz") || strings.HasSuffix(lowerName, ".tgz"):
		if err := extractTarGzSafe(archivePath, cleanDest, maxBytes, maxFiles); err != nil {
			return err
		}
	default:
		// 按魔数探测 ZIP (PK\x03\x04) 或 GZIP (\x1f\x8b)
		magic, mErr := readFileMagic(archivePath, 4)
		if mErr != nil {
			return mErr
		}
		if len(magic) >= 2 && magic[0] == 0x50 && magic[1] == 0x4b {
			if err := extractZipSafe(archivePath, cleanDest, maxBytes, maxFiles); err != nil {
				return err
			}
		} else if len(magic) >= 2 && magic[0] == 0x1f && magic[1] == 0x8b {
			if err := extractTarGzSafe(archivePath, cleanDest, maxBytes, maxFiles); err != nil {
				return err
			}
		} else {
			return errors.New("不支持的插件安装包格式（仅支持 .tar.gz / .tgz / .zip）")
		}
	}

	// 若 manifest.yaml 位于唯一的单层子目录下，自动展平提升至 destDir
	if _, err := os.Stat(filepath.Join(cleanDest, "manifest.yaml")); errors.Is(err, os.ErrNotExist) {
		entries, rErr := os.ReadDir(cleanDest)
		if rErr == nil && len(entries) == 1 && entries[0].IsDir() {
			nestedDir := filepath.Join(cleanDest, entries[0].Name())
			if _, mErr := os.Stat(filepath.Join(nestedDir, "manifest.yaml")); mErr == nil {
				subEntries, _ := os.ReadDir(nestedDir)
				for _, sub := range subEntries {
					if err := os.Rename(filepath.Join(nestedDir, sub.Name()), filepath.Join(cleanDest, sub.Name())); err != nil {
						return err
					}
				}
				_ = os.Remove(nestedDir)
			}
		}
	}
	return nil
}

func readFileMagic(p string, n int) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, n)
	k, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return buf[:k], nil
}

func validateArchiveEntryPath(rawName, cleanDest string) (string, error) {
	if rawName == "" || strings.ContainsRune(rawName, 0) {
		return "", fmt.Errorf("归档包含空或含 NUL 字节的路径")
	}
	if strings.HasPrefix(rawName, "/") || strings.HasPrefix(rawName, "\\") {
		return "", fmt.Errorf("归档禁止包含绝对路径: %q", rawName)
	}
	// 拒绝 Windows 盘符路径（如 C:\...）
	if len(rawName) >= 2 && rawName[1] == ':' {
		return "", fmt.Errorf("归档禁止包含盘符绝对路径: %q", rawName)
	}
	slashName := strings.ReplaceAll(rawName, "\\", "/")
	for _, seg := range strings.Split(slashName, "/") {
		if seg == ".." {
			return "", fmt.Errorf("归档检测到路径穿越 (Zip-Slip): %q", rawName)
		}
	}
	cleanRel := filepath.Clean(filepath.FromSlash(slashName))
	if cleanRel == "." || cleanRel == "" {
		return cleanDest, nil
	}
	if filepath.IsAbs(cleanRel) || strings.HasPrefix(cleanRel, "..") {
		return "", fmt.Errorf("归档路径非法: %q", rawName)
	}
	target := filepath.Join(cleanDest, cleanRel)
	relCheck, err := filepath.Rel(cleanDest, target)
	if err != nil || strings.HasPrefix(relCheck, "..") || filepath.IsAbs(relCheck) {
		return "", fmt.Errorf("归档路径逃逸目标目录: %q", rawName)
	}
	return target, nil
}

func extractTarGzSafe(archivePath, cleanDest string, maxBytes int64, maxFiles int) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("打开 gzip 流失败: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	var totalBytes int64
	var fileCount int

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("读取 tar 归档失败: %w", err)
		}
		if hdr.Typeflag == tar.TypeXHeader || hdr.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			return fmt.Errorf("安全策略禁止归档包含符号链接或硬链接: %q", hdr.Name)
		}
		target, err := validateArchiveEntryPath(hdr.Name, cleanDest)
		if err != nil {
			return err
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			fileCount++
			if fileCount > maxFiles {
				return fmt.Errorf("归档文件数超过安全上限 (%d)", maxFiles)
			}
			if hdr.Size < 0 || totalBytes+hdr.Size > maxBytes {
				return fmt.Errorf("归档解压体积超过安全上限 (%d MB)", maxBytes/(1024*1024))
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			// 仅保留普通权限位，剥离 setuid/setgid/sticky
			perm := fs.FileMode(hdr.Mode) & 0o755
			if perm&0o600 == 0 {
				perm |= 0o644
			}
			outF, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
			if err != nil {
				return err
			}
			remaining := maxBytes - totalBytes
			n, copyErr := io.Copy(outF, io.LimitReader(tr, remaining+1))
			closeErr := outF.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
			totalBytes += n
			if totalBytes > maxBytes {
				return fmt.Errorf("归档实际解压体积超过安全上限 (%d MB)", maxBytes/(1024*1024))
			}
		default:
			return fmt.Errorf("安全策略拒绝不支持的 tar 条目类型 (%v): %q", hdr.Typeflag, hdr.Name)
		}
	}
	return nil
}

func extractZipSafe(archivePath, cleanDest string, maxBytes int64, maxFiles int) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("打开 zip 归档失败: %w", err)
	}
	defer zr.Close()

	var totalBytes int64
	var fileCount int

	for _, zf := range zr.File {
		mode := zf.Mode()
		if mode&os.ModeSymlink != 0 {
			return fmt.Errorf("安全策略禁止 zip 归档包含符号链接: %q", zf.Name)
		}
		target, err := validateArchiveEntryPath(zf.Name, cleanDest)
		if err != nil {
			return err
		}
		if zf.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		fileCount++
		if fileCount > maxFiles {
			return fmt.Errorf("归档文件数超过安全上限 (%d)", maxFiles)
		}
		if zf.UncompressedSize64 > uint64(maxBytes) || totalBytes+int64(zf.UncompressedSize64) > maxBytes {
			return fmt.Errorf("归档解压体积超过安全上限 (%d MB)", maxBytes/(1024*1024))
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := zf.Open()
		if err != nil {
			return err
		}
		perm := mode & 0o755
		if perm&0o600 == 0 {
			perm |= 0o644
		}
		outF, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
		if err != nil {
			_ = rc.Close()
			return err
		}
		remaining := maxBytes - totalBytes
		n, copyErr := io.Copy(outF, io.LimitReader(rc, remaining+1))
		closeErr := outF.Close()
		_ = rc.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		totalBytes += n
		if totalBytes > maxBytes {
			return fmt.Errorf("归档实际解压体积超过安全上限 (%d MB)", maxBytes/(1024*1024))
		}
	}
	return nil
}

// ComputePluginAssetsVersion 生成供前端拼接 ?v=<version>-<sha8> 的稳定资产版本指纹，防浏览器缓存命中旧版 ESM。
func ComputePluginAssetsVersion(pluginDir, version, esmEntry, esmCSS string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(version))
	var paths []string
	if esmEntry != "" {
		paths = append(paths, filepath.Join(pluginDir, filepath.FromSlash(esmEntry)))
	}
	if esmCSS != "" {
		paths = append(paths, filepath.Join(pluginDir, filepath.FromSlash(esmCSS)))
	}
	uiIndex := filepath.Join(pluginDir, "ui", "index.html")
	if _, err := os.Stat(uiIndex); err == nil {
		paths = append(paths, uiIndex)
	}
	sort.Strings(paths)
	for _, p := range paths {
		if raw, err := os.ReadFile(p); err == nil {
			_, _ = h.Write([]byte(filepath.Base(p)))
			_, _ = h.Write(raw)
		}
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if version == "" {
		return sum[:8]
	}
	return version + "-" + sum[:8]
}
