package internal_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const modulePrefix = "github.com/4Nest/moviepilot-neo-go/"

// layerOf 定义全仓严格的五层架构注册表（任何未注册的 internal/* 包都将触发门禁报错）。
// L0: 领域契约层 (domain / pkg/pluginsdk / web)
// L1: 基础设施层 (config / db / cache / eventbus / logging / keylock) —— 仅可导入 L0
// L2: 纯能力引擎与外部网关层 —— 仅可导入 L0 / L1 及自身子包，严禁 L2 同层兄弟包互导！
// L3: 业务编排层 (chain / workflow / scheduler) —— 仅可导入 L0 / L1 / L2 及自身子包
// L4: 接入装配层 (api / mcp / cmd/*) —— 可导入 L0~L3
var internalPackageLayer = map[string]int{
	// L0
	"domain": 0,

	// L1
	"config":   1,
	"db":       1,
	"cache":    1,
	"eventbus": 1,
	"logging":  1,
	"keylock":  1,

	// L2
	"auth":        2,
	"metainfo":    2,
	"filter":      2,
	"indexer":     2,
	"downloader":  2,
	"cloud115":    2,
	"strm":        2,
	"mediaproxy":  2,
	"mediaserver": 2,
	"metadata":    2,
	"notify":      2,
	"pluginhost":  2,

	// L3
	"chain":     3,
	"workflow":  3,
	"scheduler": 3,

	// L4
	"api": 4,
	"mcp": 4,
}

// domainForbiddenImports 禁止 L0 internal/domain 引入任何 DB 驱动、SQL 或网络客户端依赖。
var domainForbiddenImports = []string{
	"database/sql",
	"net/http",
	"modernc.org/sqlite",
	"github.com/jackc/pgx",
}

// TestArchitectureFiveLayerDAG 扫描全仓非测试 Go 源码 AST，强制守卫五层单向 DAG、
// L1 仅导入 L0、L2 兄弟包零互导、L0 零基础设施依赖以及外挂插件零导入 internal/*。
func TestArchitectureFiveLayerDAG(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatalf("定位仓库根目录失败: %v", err)
	}

	fset := token.NewFileSet()
	var violations []string

	err = filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" || name == "testdata" || name == "dist" || name == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		relPath, err := filepath.Rel(repoRoot, path)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(relPath)

		srcKind, srcTop, srcLayer, known := classifyRepoPath(relSlash)
		if !known {
			violations = append(violations, relSlash+": 未在五层架构表中注册的 internal 包目录")
			return nil
		}

		fileAST, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			violations = append(violations, relSlash+": AST 解析失败: "+err.Error())
			return nil
		}

		for _, imp := range fileAST.Imports {
			impPath := strings.Trim(imp.Path.Value, `"`)

			// 规则 A：L0 domain 严禁依赖 DB 驱动与网络客户端
			if srcKind == "internal" && srcTop == "domain" {
				for _, bad := range domainForbiddenImports {
					if impPath == bad || strings.HasPrefix(impPath, bad+"/") {
						violations = append(violations, relSlash+": L0 internal/domain 禁止导入 "+impPath)
					}
				}
			}

			// 仅对本仓库内部 import 执行层间约束检查
			if !strings.HasPrefix(impPath, modulePrefix) {
				continue
			}
			targetRel := strings.TrimPrefix(impPath, modulePrefix)

			// 规则 B：外挂插件 plugins/* 严禁导入任何 internal/* 包（必须仅通过 pkg/pluginsdk 通信）
			if srcKind == "plugins" {
				if strings.HasPrefix(targetRel, "internal/") || targetRel == "internal" {
					violations = append(violations, relSlash+": 外挂插件严禁直接导入 "+impPath+"（必须经 pkg/pluginsdk Unix Socket 访问宿主）")
				}
				continue
			}

			dstKind, dstTop, dstLayer, dstKnown := classifyImportRel(targetRel)
			if !dstKnown {
				violations = append(violations, relSlash+": 导入了未注册架构层级的包 "+impPath)
				continue
			}

			// 规则 C：严禁逆向依赖（低层不得导入高层）
			if dstLayer > srcLayer {
				violations = append(violations, formatLayerViolation(relSlash, srcLayer, impPath, dstLayer, "禁止低层逆向导入高层"))
				continue
			}

			// 规则 D：L0 不允许跨模块互导非自身子包（如 domain 导入 web）
			if srcLayer == 0 && dstLayer == 0 && !(srcKind == dstKind && srcTop == dstTop) {
				violations = append(violations, formatLayerViolation(relSlash, srcLayer, impPath, dstLayer, "L0 子模块之间禁止跨包互导"))
				continue
			}

			// 规则 E：L1 仅可导入 L0 或自身子包（禁止 L1 兄弟包互导）
			if srcLayer == 1 && dstLayer == 1 && !(srcKind == dstKind && srcTop == dstTop) {
				violations = append(violations, formatLayerViolation(relSlash, srcLayer, impPath, dstLayer, "L1 基础设施兄弟包之间禁止互导（应仅依赖 L0）"))
				continue
			}

			// 规则 F：L2 兄弟包绝对禁止同层互导！
			if srcLayer == 2 && dstLayer == 2 && !(srcKind == dstKind && srcTop == dstTop) {
				violations = append(violations, formatLayerViolation(relSlash, srcLayer, impPath, dstLayer, "L2 引擎兄弟包严禁同层互导（请改用 internal/domain L0 窄接口由 L4 装配）"))
				continue
			}

			// 规则 G：L3 业务编排兄弟包之间严禁同层互导（跨链动作走 eventbus 或 L0 窄接口）
			if srcLayer == 3 && dstLayer == 3 && !(srcKind == dstKind && srcTop == dstTop) {
				violations = append(violations, formatLayerViolation(relSlash, srcLayer, impPath, dstLayer, "L3 编排兄弟包之间禁止互导（跨链动作请走 eventbus 或 L0 窄接口）"))
				continue
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("遍历仓库源码失败: %v", err)
	}

	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("检测到 %d 处违反五层 DAG 架构门禁：\n  - %s", len(violations), strings.Join(violations, "\n  - "))
	}
}

// TestNoSensitiveFilesTracked 防止误将真实 .db / app.env 放入源码目录（静态卫生校验）。
func TestNoSensitiveFilesTracked(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatalf("定位仓库根目录失败: %v", err)
	}
	forbidden := []string{"app.env", "user.db"}
	for _, name := range forbidden {
		if _, err := os.Stat(filepath.Join(repoRoot, name)); err == nil {
			t.Errorf("仓库根目录发现不应存在的敏感运行期文件: %s", name)
		}
	}
}

func classifyRepoPath(relSlash string) (kind, top string, layer int, known bool) {
	dir := filepath.ToSlash(filepath.Dir(relSlash))
	return classifyImportRel(dir)
}

func classifyImportRel(rel string) (kind, top string, layer int, known bool) {
	rel = strings.Trim(rel, "/")
	parts := strings.Split(rel, "/")
	if len(parts) == 0 || parts[0] == "" || parts[0] == "." {
		return "root", "", 4, true
	}
	switch parts[0] {
	case "internal":
		if len(parts) < 2 {
			return "internal", "", 0, true
		}
		top = parts[1]
		l, ok := internalPackageLayer[top]
		if !ok {
			return "internal", top, -1, false
		}
		return "internal", top, l, true
	case "pkg":
		top = ""
		if len(parts) >= 2 {
			top = parts[1]
		}
		return "pkg", top, 0, true
	case "web":
		return "web", "web", 0, true
	case "cmd":
		top = ""
		if len(parts) >= 2 {
			top = parts[1]
		}
		return "cmd", top, 4, true
	case "plugins":
		top = ""
		if len(parts) >= 2 {
			top = parts[1]
		}
		return "plugins", top, 4, true
	default:
		return parts[0], parts[0], 4, true
	}
}

func formatLayerViolation(file string, srcLayer int, impPath string, dstLayer int, reason string) string {
	return file + " (L" + string(rune('0'+srcLayer)) + ") -> " + impPath + " (L" + string(rune('0'+dstLayer)) + "): " + reason
}
