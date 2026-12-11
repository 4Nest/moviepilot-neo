package pluginsdk

import (
	"fmt"
	"strconv"
	"strings"
)

// Semver 表示解析后的语义化版本号，兼容 MoviePilot-Neo-Go 的 v2.0.0-go 等发行通道后缀。
type Semver struct {
	Major      int
	Minor      int
	Patch      int
	Prerelease string
	Build      string
	Raw        string
}

// ParseSemver 解析语义化版本号字符串（支持可选 v 前缀、major.minor 简写及 -prerelease/+build 后缀）。
func ParseSemver(raw string) (Semver, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return Semver{}, fmt.Errorf("版本号不能为空")
	}
	orig := s
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")

	var build string
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		build = s[idx+1:]
		s = s[:idx]
	}

	var pre string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
	}

	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return Semver{}, fmt.Errorf("无效的语义化版本号: %q", orig)
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil || major < 0 {
		return Semver{}, fmt.Errorf("版本号主段无效: %q", orig)
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil || minor < 0 {
		return Semver{}, fmt.Errorf("版本号次段无效: %q", orig)
	}
	patch := 0
	if len(parts) == 3 {
		patch, err = strconv.Atoi(parts[2])
		if err != nil || patch < 0 {
			return Semver{}, fmt.Errorf("版本号修订段无效: %q", orig)
		}
	}

	return Semver{
		Major:      major,
		Minor:      minor,
		Patch:      patch,
		Prerelease: pre,
		Build:      build,
		Raw:        orig,
	}, nil
}

// isReleaseFlavorSuffix 判断 -go 等仅标识发行形态而非 alpha/beta/rc/dev 预发布的后缀。
func isReleaseFlavorSuffix(pre string) bool {
	if pre == "" {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(pre))
	switch low {
	case "go", "stable", "release":
		return true
	}
	return false
}

// CompareSemver 比较两个语义化版本号：a < b 返回 -1，a == b 返回 0，a > b 返回 1。
// 对 v2.0.0-go 这类发行形态后缀视为与 2.0.0 等价正式版，避免与 min_core_version: "2.0.0" 误判不兼容。
func CompareSemver(aStr, bStr string) (int, error) {
	a, err := ParseSemver(aStr)
	if err != nil {
		return 0, err
	}
	b, err := ParseSemver(bStr)
	if err != nil {
		return 0, err
	}
	if a.Major != b.Major {
		if a.Major < b.Major {
			return -1, nil
		}
		return 1, nil
	}
	if a.Minor != b.Minor {
		if a.Minor < b.Minor {
			return -1, nil
		}
		return 1, nil
	}
	if a.Patch != b.Patch {
		if a.Patch < b.Patch {
			return -1, nil
		}
		return 1, nil
	}

	aRel := isReleaseFlavorSuffix(a.Prerelease)
	bRel := isReleaseFlavorSuffix(b.Prerelease)
	if aRel && bRel {
		return 0, nil
	}
	if aRel != bRel {
		// 正式版 > 预发布版
		if aRel {
			return 1, nil
		}
		return -1, nil
	}

	return comparePrerelease(a.Prerelease, b.Prerelease), nil
}

func comparePrerelease(a, b string) int {
	pa := strings.Split(a, ".")
	pb := strings.Split(b, ".")
	limit := len(pa)
	if len(pb) < limit {
		limit = len(pb)
	}
	for i := 0; i < limit; i++ {
		if pa[i] == pb[i] {
			continue
		}
		ai, aErr := strconv.Atoi(pa[i])
		bi, bErr := strconv.Atoi(pb[i])
		switch {
		case aErr == nil && bErr == nil:
			if ai < bi {
				return -1
			}
			return 1
		case aErr == nil:
			return -1
		case bErr == nil:
			return 1
		default:
			if pa[i] < pb[i] {
				return -1
			}
			return 1
		}
	}
	if len(pa) < len(pb) {
		return -1
	}
	if len(pa) > len(pb) {
		return 1
	}
	return 0
}

// IsCoreVersionCompatible 检查宿主 coreVersion 是否满足 [minVersion, maxVersion] 闭区间约束。
func IsCoreVersionCompatible(coreVersion, minVersion, maxVersion string) (bool, string) {
	core := strings.TrimSpace(coreVersion)
	minV := strings.TrimSpace(minVersion)
	maxV := strings.TrimSpace(maxVersion)
	if minV == "" && maxV == "" {
		return true, ""
	}
	if core == "" {
		return true, ""
	}
	if _, err := ParseSemver(core); err != nil {
		// dev/unknown 等非标准版本在无强制错误时默认放行，避免开发环境无法调试
		return true, ""
	}
	if minV != "" {
		cmp, err := CompareSemver(core, minV)
		if err != nil {
			return false, fmt.Sprintf("插件声明的 min_core_version 无效 (%s): %v", minV, err)
		}
		if cmp < 0 {
			return false, fmt.Sprintf("需要宿主核心版本 >= %s（当前为 %s）", minV, core)
		}
	}
	if maxV != "" {
		cmp, err := CompareSemver(core, maxV)
		if err != nil {
			return false, fmt.Sprintf("插件声明的 max_core_version 无效 (%s): %v", maxV, err)
		}
		if cmp > 0 {
			return false, fmt.Sprintf("插件最高仅支持宿主核心版本 %s（当前为 %s）", maxV, core)
		}
	}
	return true, ""
}
