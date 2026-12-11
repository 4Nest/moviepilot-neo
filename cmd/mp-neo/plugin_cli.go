package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/pluginhost"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk/conformance"
)

// runPluginCLI 分发 `mp-neo plugin <validate|pack|dev|keygen>` 开发者工具链子命令。
func runPluginCLI(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printPluginCLIUsage(stdout)
		return nil
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	switch sub {
	case "validate":
		return runPluginValidate(args[1:], stdout, stderr)
	case "pack":
		return runPluginPack(args[1:], stdout, stderr)
	case "dev":
		return runPluginDev(args[1:], stdout, stderr)
	case "keygen":
		return runPluginKeygen(args[1:], stdout)
	case "-h", "--help", "help":
		printPluginCLIUsage(stdout)
		return nil
	default:
		printPluginCLIUsage(stderr)
		return fmt.Errorf("未知的 plugin 子命令: %s", sub)
	}
}

func printPluginCLIUsage(w io.Writer) {
	_, _ = fmt.Fprintln(w, `MoviePilot-Neo-Go 插件开发者工具链 (Plugin API v1)

用法:
  mp-neo plugin validate [flags] <plugin-dir>   校验 manifest.yaml、输出权限风险报告并运行 conformance 一致性验收
  mp-neo plugin pack     [flags] <plugin-dir>   多架构交叉编译、打包 .tar.gz、计算 sha256、更新 registry.json 与可选 ed25519 签名
  mp-neo plugin dev      [flags] <plugin-dir>   监听源码与清单变更，自动重编并触发本地宿主热重载
  mp-neo plugin keygen   [flags]                生成用于插件源签名的 ed25519 密钥对`)
}

// ==================== 1. mp-neo plugin validate ====================

func runPluginValidate(args []string, stdout, stderr io.Writer) error {
	fsFlags := flag.NewFlagSet("plugin validate", flag.ContinueOnError)
	fsFlags.SetOutput(stderr)
	coreVersion := fsFlags.String("core-version", config.AppVersion, "目标核心版本号（用于 min/max_core_version 校验）")
	skipProcess := fsFlags.Bool("skip-process", false, "仅执行静态清单与文件校验，不拉起插件子进程")
	proxyPath := fsFlags.String("proxy-path", "/ping", "启用 http_proxy 时的探测子路径")
	autoBuild := fsFlags.Bool("build", false, "当插件二进制缺失且目录含 go.mod 时，自动编译当前平台二进制后再校验")
	jsonOut := fsFlags.Bool("json", false, "以 JSON 格式输出完整验收报告")
	timeoutSec := fsFlags.Int("timeout", 10, "插件启动与握手超时秒数")

	pluginDir, parseErr := parseFlagsWithTrailingDir(fsFlags, args)
	if parseErr != nil {
		return parseErr
	}
	if pluginDir == "" {
		pluginDir = "."
	}
	absDir, err := filepath.Abs(pluginDir)
	if err != nil {
		return err
	}

	if *autoBuild {
		if manifest, mErr := pluginsdk.LoadManifestFile(filepath.Join(absDir, "manifest.yaml")); mErr == nil {
			binPath := filepath.Join(absDir, filepath.FromSlash(manifest.Binary))
			if _, sErr := os.Stat(binPath); errors.Is(sErr, os.ErrNotExist) {
				if err := buildGoPluginBinary(context.Background(), absDir, binPath, runtime.GOOS, runtime.GOARCH, ""); err != nil {
					return fmt.Errorf("自动编译插件二进制失败: %w", err)
				}
			}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec+15)*time.Second)
	defer cancel()

	report, err := conformance.Run(ctx, absDir, conformance.Options{
		CoreVersion:  *coreVersion,
		StartTimeout: time.Duration(*timeoutSec) * time.Second,
		SkipProcess:  *skipProcess,
		ProxyPath:    *proxyPath,
	})
	if err != nil {
		return err
	}

	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)
	} else {
		renderValidateReport(stdout, report)
	}

	if !report.Passed {
		return errors.New("插件一致性校验未通过")
	}
	return nil
}

func renderValidateReport(w io.Writer, report *conformance.Report) {
	_, _ = fmt.Fprintf(w, "=== MoviePilot-Neo-Go 插件校验报告 ===\n")
	_, _ = fmt.Fprintf(w, "目录: %s\n", report.PluginDir)
	if m := report.Manifest; m != nil {
		_, _ = fmt.Fprintf(w, "插件: %s (%s) v%s | api_version=%d runtime=%s binary=%s\n",
			m.Name, m.ID, m.Version, m.APIVersion, m.Runtime, m.Binary)
		if m.MinCoreVersion != "" || m.MaxCoreVersion != "" {
			_, _ = fmt.Fprintf(w, "兼容核心版本: min=%s max=%s\n", nonEmptyDash(m.MinCoreVersion), nonEmptyDash(m.MaxCoreVersion))
		}
		if m.HTTPProxy.Enabled {
			_, _ = fmt.Fprintf(w, "透明代理: enabled (max_body=%dMB, max_concurrency=%d, routes=%d)\n",
				m.EffectiveMaxBodyBytes()/(1024*1024), m.EffectiveMaxConcurrency(), len(m.HTTPProxy.Routes))
		}
		if len(m.WorkflowActions) > 0 || len(m.MCPTools) > 0 || len(m.Exports) > 0 {
			_, _ = fmt.Fprintf(w, "生态挂点: workflow_actions=%d mcp_tools=%d exports=%d events=%d\n",
				len(m.WorkflowActions), len(m.MCPTools), len(m.Exports), len(m.Events))
		}
		if len(m.Requires.Binaries) > 0 {
			_, _ = fmt.Fprintf(w, "外部二进制依赖: %s\n", strings.Join(m.Requires.Binaries, ", "))
		}
	}

	_, _ = fmt.Fprintf(w, "\n[权限风险报告] (%d 项)\n", len(report.PermissionRisks))
	if len(report.PermissionRisks) == 0 {
		_, _ = fmt.Fprintln(w, "  (未声明宿主权限)")
	} else {
		for _, r := range report.PermissionRisks {
			badge := "[低危]"
			if r.HighRisk || strings.EqualFold(r.RiskLevel, "high") {
				badge = "[高危!]"
			} else if strings.EqualFold(r.RiskLevel, "medium") {
				badge = "[中危]"
			}
			_, _ = fmt.Fprintf(w, "  %-8s %-22s %s — %s\n", badge, r.Permission, r.Label, r.Description)
		}
	}

	_, _ = fmt.Fprintf(w, "\n[一致性验收项] (%d 项)\n", len(report.Checks))
	for _, c := range report.Checks {
		mark := "PASS"
		if c.Skipped {
			mark = "SKIP"
		} else if !c.Passed {
			mark = "FAIL"
		}
		_, _ = fmt.Fprintf(w, "  [%-4s] %-22s (%dms) %s\n", mark, c.Name, c.ElapsedMS, c.Message)
	}
	if report.Passed {
		_, _ = fmt.Fprintln(w, "\n结论: PASS — 所有校验项通过。")
	} else {
		_, _ = fmt.Fprintln(w, "\n结论: FAIL — 存在未通过的校验项。")
	}
}

// ==================== 2. mp-neo plugin pack ====================

type packTarget struct {
	Key    string // linux/amd64 | linux/arm64 | linux/arm/v7 | darwin/arm64
	GOOS   string
	GOARCH string
	GOARM  string
	Slug   string // 文件名后缀，如 linux-amd64 / linux-armv7
}

func parsePackTargets(raw string) ([]packTarget, error) {
	if strings.TrimSpace(raw) == "" {
		raw = "linux/amd64,linux/arm64,linux/arm/v7,darwin/arm64"
	}
	parts := strings.Split(raw, ",")
	out := make([]packTarget, 0, len(parts))
	seen := make(map[string]struct{})
	for _, p := range parts {
		k := strings.ToLower(strings.TrimSpace(p))
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		segs := strings.Split(k, "/")
		switch len(segs) {
		case 2:
			out = append(out, packTarget{
				Key:    segs[0] + "/" + segs[1],
				GOOS:   segs[0],
				GOARCH: segs[1],
				Slug:   segs[0] + "-" + segs[1],
			})
		case 3:
			if segs[1] == "arm" && (segs[2] == "v7" || segs[2] == "7") {
				out = append(out, packTarget{
					Key:    "linux/arm/v7",
					GOOS:   segs[0],
					GOARCH: "arm",
					GOARM:  "7",
					Slug:   segs[0] + "-armv7",
				})
				continue
			}
			return nil, fmt.Errorf("不支持的目标架构: %s", k)
		default:
			return nil, fmt.Errorf("无效的目标架构格式: %s（期望 os/arch 如 linux/amd64 或 linux/arm/v7）", k)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("至少需要指定一个目标架构")
	}
	return out, nil
}

func runPluginPack(args []string, stdout, stderr io.Writer) error {
	fsFlags := flag.NewFlagSet("plugin pack", flag.ContinueOnError)
	fsFlags.SetOutput(stderr)
	outDir := fsFlags.String("out", "", "产物输出目录（默认 <plugin-dir>/dist）")
	targetsRaw := fsFlags.String("targets", "linux/amd64,linux/arm64,linux/arm/v7,darwin/arm64", "交叉编译目标架构列表（逗号分隔）")
	baseURL := fsFlags.String("base-url", "", "产物下载基址前缀（如 https://github.com/org/repo/releases/download/v1.0.0）")
	registryPath := fsFlags.String("registry", "", "生成或更新的 registry.json 路径（默认 <out>/registry.json）")
	registryName := fsFlags.String("registry-name", "", "插件源名称（新建 registry.json 时生效）")
	publisher := fsFlags.String("publisher", "", "发布者名称（默认取 manifest.author）")
	signKey := fsFlags.String("sign-key", "", "可选 ed25519 私钥文件路径或 hex/base64 字符串，自动签出 registry.json.sig")
	buildUI := fsFlags.Bool("build-ui", false, "当存在 ui/package.json 时自动执行 npm run build")

	pluginDir, parseErr := parseFlagsWithTrailingDir(fsFlags, args)
	if parseErr != nil {
		return parseErr
	}
	if pluginDir == "" {
		pluginDir = "."
	}
	absDir, err := filepath.Abs(pluginDir)
	if err != nil {
		return err
	}

	manifest, err := pluginsdk.LoadManifestFile(filepath.Join(absDir, "manifest.yaml"))
	if err != nil {
		return fmt.Errorf("加载并校验 manifest.yaml 失败: %w", err)
	}
	targets, err := parsePackTargets(*targetsRaw)
	if err != nil {
		return err
	}

	finalOutDir := strings.TrimSpace(*outDir)
	if finalOutDir == "" {
		finalOutDir = filepath.Join(absDir, "dist")
	}
	finalOutDir, err = filepath.Abs(finalOutDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(finalOutDir, 0o755); err != nil {
		return fmt.Errorf("创建输出目录失败: %w", err)
	}

	if *buildUI {
		uiDir := filepath.Join(absDir, "ui")
		if _, sErr := os.Stat(filepath.Join(uiDir, "package.json")); sErr == nil {
			cmd := exec.Command("npm", "run", "build")
			cmd.Dir = uiDir
			cmd.Stdout = stdout
			cmd.Stderr = stderr
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("构建插件前端 ui 失败: %w", err)
			}
		}
	}

	hasGoSource := hasGoFiles(absDir)
	artifacts := make(map[string]pluginsdk.RegistryArtifact, len(targets))
	tmpBuildRoot, err := os.MkdirTemp("", "mp-plugin-pack-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpBuildRoot)

	_, _ = fmt.Fprintf(stdout, "开始打包插件 %s (%s) v%s -> %s\n", manifest.Name, manifest.ID, manifest.Version, finalOutDir)
	for _, tgt := range targets {
		binFile := filepath.Join(tmpBuildRoot, tgt.Slug, filepath.Base(filepath.FromSlash(manifest.Binary)))
		if err := os.MkdirAll(filepath.Dir(binFile), 0o755); err != nil {
			return err
		}
		if hasGoSource {
			_, _ = fmt.Fprintf(stdout, "  [build] %s (%s/%s)...\n", tgt.Key, tgt.GOOS, tgt.GOARCH)
			if err := buildGoPluginBinary(context.Background(), absDir, binFile, tgt.GOOS, tgt.GOARCH, tgt.GOARM); err != nil {
				return fmt.Errorf("交叉编译 %s 失败: %w", tgt.Key, err)
			}
		} else {
			// 非 Go 插件或预编译二进制场景：直接使用目录中现成二进制（仅当架构匹配时通过）
			srcBin := filepath.Join(absDir, filepath.FromSlash(manifest.Binary))
			if err := copySingleFile(srcBin, binFile, 0o755); err != nil {
				return fmt.Errorf("未找到 Go 源码且无法读取预编译二进制 %s: %w", srcBin, err)
			}
		}

		// 强校验产物二进制架构头（防错把 darwin/arm64 打成 linux/amd64）
		if err := pluginhost.VerifyBinaryArchHeader(binFile, tgt.GOOS, tgt.GOARCH); err != nil {
			return fmt.Errorf("产物架构校验失败 (%s): %w", tgt.Key, err)
		}

		archiveName := fmt.Sprintf("%s-%s-%s.tar.gz", sanitizeFileSlug(manifest.ID), sanitizeFileSlug(manifest.Version), tgt.Slug)
		archivePath := filepath.Join(finalOutDir, archiveName)
		if err := createPluginTarGz(absDir, manifest, binFile, archivePath); err != nil {
			return fmt.Errorf("打包归档 %s 失败: %w", archiveName, err)
		}

		sha, err := pluginhost.ComputeFileSHA256(archivePath)
		if err != nil {
			return err
		}
		fi, err := os.Stat(archivePath)
		if err != nil {
			return err
		}
		dlURL := archiveName
		if b := strings.TrimRight(strings.TrimSpace(*baseURL), "/"); b != "" {
			dlURL = b + "/" + archiveName
		}
		artifacts[tgt.Key] = pluginsdk.RegistryArtifact{
			URL:    dlURL,
			SHA256: sha,
			Size:   fi.Size(),
		}
		_, _ = fmt.Fprintf(stdout, "  [pack]  %s (%d bytes, sha256=%s...)\n", archiveName, fi.Size(), sha[:16])
	}

	// 生成或增量更新 registry.json
	regFile := strings.TrimSpace(*registryPath)
	if regFile == "" {
		regFile = filepath.Join(finalOutDir, "registry.json")
	}
	regFile, err = filepath.Abs(regFile)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(regFile), 0o755); err != nil {
		return err
	}

	var idx pluginsdk.RegistryIndex
	if existingRaw, rErr := os.ReadFile(regFile); rErr == nil && len(existingRaw) > 0 {
		_ = json.Unmarshal(existingRaw, &idx)
	}
	if idx.SchemaVersion <= 0 {
		idx.SchemaVersion = pluginsdk.RegistrySchemaVersion
	}
	pubName := strings.TrimSpace(*publisher)
	if pubName == "" {
		pubName = strings.TrimSpace(manifest.Author)
	}
	if strings.TrimSpace(*registryName) != "" {
		idx.Name = strings.TrimSpace(*registryName)
	} else if idx.Name == "" {
		if pubName != "" {
			idx.Name = pubName + " Plugin Registry"
		} else {
			idx.Name = "MoviePilot Community Plugin Registry"
		}
	}
	idx.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	entry := pluginsdk.RegistryPlugin{
		ID:             manifest.ID,
		Name:           manifest.Name,
		Version:        manifest.Version,
		APIVersion:     manifest.APIVersion,
		Runtime:        manifest.Runtime,
		Description:    manifest.Description,
		Author:         manifest.Author,
		AuthorURL:      manifest.AuthorURL,
		Icon:           manifest.Icon,
		Label:          manifest.Label,
		MinCoreVersion: manifest.MinCoreVersion,
		MaxCoreVersion: manifest.MaxCoreVersion,
		Permissions:    append([]string(nil), manifest.Permissions...),
		Requires:       manifest.Requires,
		Artifacts:      artifacts,
	}

	replaced := false
	for i := range idx.Plugins {
		if idx.Plugins[i].ID == entry.ID {
			idx.Plugins[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		idx.Plugins = append(idx.Plugins, entry)
	}
	sort.Slice(idx.Plugins, func(i, j int) bool {
		return idx.Plugins[i].ID < idx.Plugins[j].ID
	})

	regBytes, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	regBytes = append(regBytes, '\n')
	if err := os.WriteFile(regFile, regBytes, 0o644); err != nil {
		return fmt.Errorf("写入 registry.json 失败: %w", err)
	}
	_, _ = fmt.Fprintf(stdout, "已生成索引: %s (共 %d 个插件)\n", regFile, len(idx.Plugins))

	// 可选 ed25519 签名（生成 registry.json.sig 并立即使用宿主验签函数自检）
	if sk := strings.TrimSpace(*signKey); sk != "" {
		priv, err := loadEd25519PrivateKey(sk)
		if err != nil {
			return fmt.Errorf("加载 ed25519 私钥失败: %w", err)
		}
		sig := ed25519.Sign(priv, regBytes)
		sigText := base64.StdEncoding.EncodeToString(sig) + "\n"
		sigPath := regFile + ".sig"
		if err := os.WriteFile(sigPath, []byte(sigText), 0o644); err != nil {
			return fmt.Errorf("写入签名文件失败: %w", err)
		}
		pubHex := hex.EncodeToString(priv.Public().(ed25519.PublicKey))
		if err := pluginhost.VerifyEd25519Signature(pubHex, regBytes, []byte(sigText)); err != nil {
			return fmt.Errorf("ed25519 自验签失败: %w", err)
		}
		_, _ = fmt.Fprintf(stdout, "已生成签名: %s (ed25519 公钥 hex=%s)\n", sigPath, pubHex)
	}
	return nil
}

func createPluginTarGz(pluginDir string, manifest *pluginsdk.Manifest, builtBinPath, archivePath string) error {
	outF, err := os.Create(archivePath)
	if err != nil {
		return err
	}
	defer outF.Close()

	gz := gzip.NewWriter(outF)
	defer gz.Close()
	tw := tar.NewWriter(gz)
	defer tw.Close()

	added := make(map[string]struct{})
	writeFileEntry := func(relPath, srcPath string, mode int64) error {
		cleanRel := filepath.ToSlash(filepath.Clean(relPath))
		cleanRel = strings.TrimPrefix(cleanRel, "/")
		if cleanRel == "" || cleanRel == "." || strings.HasPrefix(cleanRel, "..") {
			return fmt.Errorf("非法归档路径: %s", relPath)
		}
		if _, dup := added[cleanRel]; dup {
			return nil
		}
		added[cleanRel] = struct{}{}

		f, err := os.Open(srcPath)
		if err != nil {
			return err
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			return err
		}
		hdr := &tar.Header{
			Name:    cleanRel,
			Mode:    mode,
			Size:    fi.Size(),
			ModTime: time.Unix(fi.ModTime().Unix(), 0),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err = io.Copy(tw, f)
		return err
	}

	// 1. manifest.yaml
	if err := writeFileEntry("manifest.yaml", filepath.Join(pluginDir, "manifest.yaml"), 0o644); err != nil {
		return err
	}
	// 2. 交叉编译好的插件二进制（严格按 manifest.Binary 相对路径打包并赋 0755）
	if err := writeFileEntry(manifest.Binary, builtBinPath, 0o755); err != nil {
		return err
	}
	// 3. 可选图标文件
	if icon := strings.TrimSpace(manifest.Icon); icon != "" && !strings.HasPrefix(icon, "http://") && !strings.HasPrefix(icon, "https://") {
		iconAbs := filepath.Join(pluginDir, filepath.FromSlash(icon))
		if st, sErr := os.Stat(iconAbs); sErr == nil && !st.IsDir() {
			if err := writeFileEntry(icon, iconAbs, 0o644); err != nil {
				return err
			}
		}
	}
	// 4. 可选静态前端产物与附带资产目录（ui/dist、ui/index.html、ui/*.css、assets/、bin/），跳过 node_modules 与源码
	includeSubdirs := []string{"ui", "assets", "bin"}
	for _, sub := range includeSubdirs {
		subRoot := filepath.Join(pluginDir, sub)
		st, sErr := os.Stat(subRoot)
		if sErr != nil || !st.IsDir() {
			continue
		}
		err := filepath.WalkDir(subRoot, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			name := d.Name()
			if d.IsDir() {
				if name == "node_modules" || name == ".vite" || name == ".git" || (sub == "ui" && name == "src") {
					return filepath.SkipDir
				}
				return nil
			}
			// 跳过符号链接与前端工程配置文件
			info, iErr := d.Info()
			if iErr != nil || info.Mode()&os.ModeSymlink != 0 {
				return nil
			}
			if sub == "ui" && (name == "package.json" || name == "package-lock.json" || name == "pnpm-lock.yaml" || name == "vite.config.ts" || name == "tsconfig.json") {
				return nil
			}
			rel, rErr := filepath.Rel(pluginDir, p)
			if rErr != nil {
				return rErr
			}
			mode := int64(0o644)
			if sub == "bin" || info.Mode()&0o111 != 0 {
				mode = 0o755
			}
			return writeFileEntry(rel, p, mode)
		})
		if err != nil {
			return err
		}
	}

	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// ==================== 3. mp-neo plugin dev ====================

func runPluginDev(args []string, stdout, stderr io.Writer) error {
	fsFlags := flag.NewFlagSet("plugin dev", flag.ContinueOnError)
	fsFlags.SetOutput(stderr)
	hostURL := fsFlags.String("host", "http://127.0.0.1:3801", "本地运行中的 MoviePilot-Neo-Go 地址")
	token := fsFlags.String("token", os.Getenv("MP_DEV_TOKEN"), "管理员 JWT Token（可通过 MP_DEV_TOKEN 环境变量提供）")
	pluginsDir := fsFlags.String("plugins-dir", "", "可选：同步重编产物到宿主 <CONFIG_DIR>/plugins 目录")
	intervalMS := fsFlags.Int("interval", 800, "源码变更轮询间隔（毫秒）")
	once := fsFlags.Bool("once", false, "仅执行一次编译与热重载/校验后退出")

	pluginDir, parseErr := parseFlagsWithTrailingDir(fsFlags, args)
	if parseErr != nil {
		return parseErr
	}
	if pluginDir == "" {
		pluginDir = "."
	}
	absDir, err := filepath.Abs(pluginDir)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	runCycle := func() error {
		manifest, err := pluginsdk.LoadManifestFile(filepath.Join(absDir, "manifest.yaml"))
		if err != nil {
			return fmt.Errorf("manifest.yaml 校验失败: %w", err)
		}
		binPath := filepath.Join(absDir, filepath.FromSlash(manifest.Binary))
		if hasGoFiles(absDir) {
			t0 := time.Now()
			if err := buildGoPluginBinary(ctx, absDir, binPath, runtime.GOOS, runtime.GOARCH, ""); err != nil {
				return fmt.Errorf("编译失败: %w", err)
			}
			_, _ = fmt.Fprintf(stdout, "[dev] 编译完成: %s (%s)\n", manifest.Binary, time.Since(t0).Round(time.Millisecond))
		}

		if pd := strings.TrimSpace(*pluginsDir); pd != "" {
			dstDir := filepath.Join(pd, manifest.ID)
			if err := syncDevPluginDir(absDir, dstDir, manifest); err != nil {
				return fmt.Errorf("同步到宿主插件目录失败: %w", err)
			}
			_, _ = fmt.Fprintf(stdout, "[dev] 已同步产物至 %s\n", dstDir)
		}

		if strings.TrimSpace(*token) != "" && strings.TrimSpace(*hostURL) != "" {
			reloadURL := strings.TrimRight(strings.TrimSpace(*hostURL), "/") + "/api/v1/plugin/reload/" + url.PathEscape(manifest.ID)
			req, rErr := http.NewRequestWithContext(ctx, http.MethodGet, reloadURL, nil)
			if rErr != nil {
				return rErr
			}
			req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(*token))
			resp, dErr := (&http.Client{Timeout: 10 * time.Second}).Do(req)
			if dErr != nil {
				return fmt.Errorf("触发宿主热重载失败: %w", dErr)
			}
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if resp.StatusCode >= 400 {
				return fmt.Errorf("宿主热重载返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
			}
			_, _ = fmt.Fprintf(stdout, "[dev] 宿主热重载成功 (%s): %s\n", manifest.ID, strings.TrimSpace(string(body)))
			return nil
		}

		// 未配置远端宿主令牌时，运行内置 conformance 模拟宿主拉起并验证握手
		rep, cErr := conformance.Run(ctx, absDir, conformance.Options{
			CoreVersion:  config.AppVersion,
			StartTimeout: 8 * time.Second,
		})
		if cErr != nil {
			return cErr
		}
		if !rep.Passed {
			renderValidateReport(stderr, rep)
			return errors.New("本地模拟宿主验证未通过")
		}
		_, _ = fmt.Fprintf(stdout, "[dev] 本地模拟宿主握手与一致性检查通过 (%s v%s, %d 项全绿)\n",
			manifest.ID, manifest.Version, len(rep.Checks))
		return nil
	}

	if err := runCycle(); err != nil {
		if *once {
			return err
		}
		_, _ = fmt.Fprintf(stderr, "[dev] 首次构建/重载失败: %v\n", err)
	}
	if *once {
		return nil
	}

	lastSig := snapshotPluginSourceState(absDir)
	interval := time.Duration(*intervalMS) * time.Millisecond
	if interval < 200*time.Millisecond {
		interval = 200 * time.Millisecond
	}
	_, _ = fmt.Fprintf(stdout, "[dev] 正在监听 %s 源码与清单变更 (Ctrl+C 退出)...\n", absDir)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			_, _ = fmt.Fprintln(stdout, "[dev] 已停止开发监听")
			return nil
		case <-ticker.C:
			curSig := snapshotPluginSourceState(absDir)
			if curSig == lastSig {
				continue
			}
			lastSig = curSig
			_, _ = fmt.Fprintf(stdout, "[dev] 检测到文件变更，正在自动重编并热重载...\n")
			if err := runCycle(); err != nil {
				_, _ = fmt.Fprintf(stderr, "[dev] 重载失败: %v\n", err)
			}
		}
	}
}

// ==================== 4. mp-neo plugin keygen ====================

func runPluginKeygen(args []string, stdout io.Writer) error {
	fsFlags := flag.NewFlagSet("plugin keygen", flag.ContinueOnError)
	outPriv := fsFlags.String("out-priv", "", "可选：私钥输出路径（0600 权限）")
	outPub := fsFlags.String("out-pub", "", "可选：公钥输出路径（0644 权限）")
	if err := fsFlags.Parse(args); err != nil {
		return err
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	pubHex := hex.EncodeToString(pub)
	privHex := hex.EncodeToString(priv)

	if p := strings.TrimSpace(*outPriv); p != "" {
		if err := os.WriteFile(p, []byte(privHex+"\n"), 0o600); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "私钥已写入: %s\n", p)
	} else {
		_, _ = fmt.Fprintf(stdout, "ED25519_PRIVATE_KEY_HEX=%s\n", privHex)
	}
	if p := strings.TrimSpace(*outPub); p != "" {
		if err := os.WriteFile(p, []byte(pubHex+"\n"), 0o644); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "公钥已写入: %s\n", p)
	}
	_, _ = fmt.Fprintf(stdout, "ED25519_PUBLIC_KEY_HEX=%s\n", pubHex)
	return nil
}

// ==================== 公共辅助函数 ====================

// parseFlagsWithTrailingDir 允许目录参数放在 flags 之前或之后（例如 `validate ./dir --json` 或 `validate --json ./dir`）。
func parseFlagsWithTrailingDir(fsFlags *flag.FlagSet, args []string) (string, error) {
	var flagArgs []string
	var posArgs []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flagArgs = append(flagArgs, a)
			// 非 bool flag 且未用 = 连接时消费下一个参数作为值
			if !strings.Contains(a, "=") && i+1 < len(args) {
				name := strings.TrimLeft(a, "-")
				if fl := fsFlags.Lookup(name); fl != nil {
					if bf, ok := fl.Value.(interface{ IsBoolFlag() bool }); !ok || !bf.IsBoolFlag() {
						i++
						flagArgs = append(flagArgs, args[i])
					}
				}
			}
			continue
		}
		posArgs = append(posArgs, a)
	}
	if err := fsFlags.Parse(flagArgs); err != nil {
		return "", err
	}
	rest := append(posArgs, fsFlags.Args()...)
	if len(rest) > 0 {
		return rest[0], nil
	}
	return "", nil
}

func hasGoFiles(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
		return true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") && !strings.HasSuffix(e.Name(), "_test.go") {
			return true
		}
	}
	return false
}

func buildGoPluginBinary(ctx context.Context, pluginDir, outBin, goos, goarch, goarm string) error {
	if err := os.MkdirAll(filepath.Dir(outBin), 0o755); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "go", "build", "-trimpath", "-ldflags=-s -w", "-o", outBin, ".")
	cmd.Dir = pluginDir
	env := append(os.Environ(),
		"CGO_ENABLED=0",
		"GOOS="+goos,
		"GOARCH="+goarch,
	)
	if goarm != "" {
		env = append(env, "GOARM="+goarm)
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("go build (%s/%s) 失败: %w\n%s", goos, goarch, err, strings.TrimSpace(string(out)))
	}
	return os.Chmod(outBin, 0o755)
}

func loadEd25519PrivateKey(input string) (ed25519.PrivateKey, error) {
	rawText := strings.TrimSpace(input)
	if st, err := os.Stat(rawText); err == nil && !st.IsDir() {
		b, rErr := os.ReadFile(rawText)
		if rErr != nil {
			return nil, rErr
		}
		rawText = strings.TrimSpace(string(b))
	}
	if b, err := hex.DecodeString(rawText); err == nil {
		switch len(b) {
		case ed25519.PrivateKeySize:
			return ed25519.PrivateKey(b), nil
		case ed25519.SeedSize:
			return ed25519.NewKeyFromSeed(b), nil
		}
	}
	for _, dec := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.RawURLEncoding} {
		if b, err := dec.DecodeString(rawText); err == nil {
			switch len(b) {
			case ed25519.PrivateKeySize:
				return ed25519.PrivateKey(b), nil
			case ed25519.SeedSize:
				return ed25519.NewKeyFromSeed(b), nil
			}
		}
	}
	return nil, errors.New("无法解析 ed25519 私钥（支持 64 字节私钥或 32 字节种子的 hex/base64 文件或字符串）")
}

func copySingleFile(src, dst string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func syncDevPluginDir(srcDir, dstDir string, manifest *pluginsdk.Manifest) error {
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	if err := copySingleFile(filepath.Join(srcDir, "manifest.yaml"), filepath.Join(dstDir, "manifest.yaml"), 0o644); err != nil {
		return err
	}
	binRel := filepath.FromSlash(manifest.Binary)
	if err := copySingleFile(filepath.Join(srcDir, binRel), filepath.Join(dstDir, binRel), 0o755); err != nil {
		return err
	}
	for _, sub := range []string{"ui", "assets"} {
		srcSub := filepath.Join(srcDir, sub)
		if st, err := os.Stat(srcSub); err != nil || !st.IsDir() {
			continue
		}
		_ = filepath.WalkDir(srcSub, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if d.IsDir() {
				if d.Name() == "node_modules" || d.Name() == ".vite" || d.Name() == "src" {
					return filepath.SkipDir
				}
				return nil
			}
			rel, rErr := filepath.Rel(srcDir, p)
			if rErr != nil {
				return nil
			}
			_ = copySingleFile(p, filepath.Join(dstDir, rel), 0o644)
			return nil
		})
	}
	return nil
}

func snapshotPluginSourceState(dir string) string {
	var lines []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if name == ".git" || name == "node_modules" || name == "dist" || name == ".vite" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(name, ".go") || name == "manifest.yaml" || strings.HasSuffix(name, ".html") || strings.HasSuffix(name, ".mjs") || strings.HasSuffix(name, ".css") {
			if fi, iErr := d.Info(); iErr == nil {
				rel, _ := filepath.Rel(dir, p)
				lines = append(lines, fmt.Sprintf("%s:%d:%d", rel, fi.Size(), fi.ModTime().UnixNano()))
			}
		}
		return nil
	})
	sort.Strings(lines)
	return strings.Join(lines, "|")
}

func sanitizeFileSlug(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		return "plugin"
	}
	return s
}

func nonEmptyDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}
