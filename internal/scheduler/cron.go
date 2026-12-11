// Package scheduler 实现 MoviePilot-Neo-Go L3 层的纯 Go Cron/Interval 定时调度器、
// 防重入任务锁、滚动 20 条执行历史、11 项内置核心任务与优雅停机。
// 本包仅依赖标准库与 L0 internal/domain，严禁导入 chain / workflow。
package scheduler

import (
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Trigger 抽象定时任务的下一次触发时间计算器。
type Trigger interface {
	Next(after time.Time) time.Time
	String() string
}

// IntervalTrigger 表示固定周期触发器（可选首次延迟）。
type IntervalTrigger struct {
	Interval     time.Duration
	InitialDelay time.Duration
	firstUsed    atomic.Bool
}

// NewIntervalTrigger 构造固定间隔触发器。
func NewIntervalTrigger(interval time.Duration, initialDelay time.Duration) (*IntervalTrigger, error) {
	if interval <= 0 {
		return nil, fmt.Errorf("interval 必须大于 0: %v", interval)
	}
	if initialDelay < 0 {
		initialDelay = 0
	}
	return &IntervalTrigger{
		Interval:     interval,
		InitialDelay: initialDelay,
	}, nil
}

// Next 计算晚于 after 的下一次触发时间。
func (t *IntervalTrigger) Next(after time.Time) time.Time {
	if t.InitialDelay > 0 && t.firstUsed.CompareAndSwap(false, true) {
		return after.Add(t.InitialDelay)
	}
	return after.Add(t.Interval)
}

// String 返回可读触发器描述。
func (t *IntervalTrigger) String() string {
	return fmt.Sprintf("interval(%s)", t.Interval)
}

// CronTrigger 表示标准 5 段 Cron 表达式（min hour dom mon dow）触发器。
type CronTrigger struct {
	Expr     string
	Location *time.Location

	minutes     uint64 // bit 0..59
	hours       uint32 // bit 0..23
	dom         uint32 // bit 1..31
	months      uint16 // bit 1..12
	dow         uint8  // bit 0..6 (0=Sunday)
	domWildcard bool
	dowWildcard bool
}

var monthAliases = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var dowAliases = map[string]int{
	"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
}

// ParseTrigger 解析 Cron 表达式或 @every <duration> 宏为通用 Trigger。
func ParseTrigger(expr string, loc *time.Location) (Trigger, error) {
	s := strings.TrimSpace(expr)
	if strings.HasPrefix(strings.ToLower(s), "@every ") {
		durStr := strings.TrimSpace(s[len("@every "):])
		d, err := time.ParseDuration(durStr)
		if err != nil {
			return nil, fmt.Errorf("无效的 @every 时长 %q: %w", durStr, err)
		}
		return NewIntervalTrigger(d, 0)
	}
	return ParseCron(s, loc)
}

// ParseCron 解析标准 5 段 Cron 表达式（min hour dom mon dow），零外部依赖。
// 支持 *、*/N、A-B、A-B/N、逗号列表、月份/星期英文缩写与常见 @daily/@hourly 等宏。
func ParseCron(expr string, loc *time.Location) (*CronTrigger, error) {
	s := strings.TrimSpace(expr)
	if s == "" {
		return nil, fmt.Errorf("cron 表达式不能为空")
	}
	switch strings.ToLower(s) {
	case "@yearly", "@annually":
		s = "0 0 1 1 *"
	case "@monthly":
		s = "0 0 1 * *"
	case "@weekly":
		s = "0 0 * * 0"
	case "@daily", "@midnight":
		s = "0 0 * * *"
	case "@hourly":
		s = "0 * * * *"
	}

	fields := strings.Fields(s)
	if len(fields) != 5 {
		return nil, fmt.Errorf("cron 表达式必须包含 5 段 (min hour dom mon dow)，实际 %d 段: %q", len(fields), expr)
	}

	mins, _, err := parseCronField(fields[0], 0, 59, nil, false)
	if err != nil {
		return nil, fmt.Errorf("分钟段无效 %q: %w", fields[0], err)
	}
	hrs, _, err := parseCronField(fields[1], 0, 23, nil, false)
	if err != nil {
		return nil, fmt.Errorf("小时段无效 %q: %w", fields[1], err)
	}
	dom, domWild, err := parseCronField(fields[2], 1, 31, nil, false)
	if err != nil {
		return nil, fmt.Errorf("日期段无效 %q: %w", fields[2], err)
	}
	mons, _, err := parseCronField(fields[3], 1, 12, monthAliases, false)
	if err != nil {
		return nil, fmt.Errorf("月份段无效 %q: %w", fields[3], err)
	}
	dow, dowWild, err := parseCronField(fields[4], 0, 7, dowAliases, true)
	if err != nil {
		return nil, fmt.Errorf("星期段无效 %q: %w", fields[4], err)
	}

	// 验证存在至少一个合法月份与日期组合（防止如 2 月 30 日死循环）
	if !hasReachableMonthDay(uint16(mons), uint32(dom)) {
		return nil, fmt.Errorf("cron 表达式 %q 指定的月日组合在历法上不可达", expr)
	}

	if loc == nil {
		loc = time.Local
	}
	return &CronTrigger{
		Expr:        strings.TrimSpace(expr),
		Location:    loc,
		minutes:     mins,
		hours:       uint32(hrs),
		dom:         uint32(dom),
		months:      uint16(mons),
		dow:         uint8(dow),
		domWildcard: domWild,
		dowWildcard: dowWild,
	}, nil
}

// String 返回原始 Cron 表达式。
func (c *CronTrigger) String() string {
	return c.Expr
}

// Matches 判断给定时间（精确到分钟）是否命中该 Cron 表达式。
func (c *CronTrigger) Matches(t time.Time) bool {
	if c.Location != nil {
		t = t.In(c.Location)
	}
	if (c.months & (1 << uint(t.Month()))) == 0 {
		return false
	}
	if !c.dayMatches(t) {
		return false
	}
	if (c.hours & (1 << uint(t.Hour()))) == 0 {
		return false
	}
	if (c.minutes & (1 << uint(t.Minute()))) == 0 {
		return false
	}
	return true
}

// Next 计算严格晚于 after 的下一次 Cron 触发时间（秒与纳秒归零）。
func (c *CronTrigger) Next(after time.Time) time.Time {
	loc := c.Location
	if loc == nil {
		loc = after.Location()
	}
	t := after.In(loc).Truncate(time.Minute).Add(time.Minute)
	maxYear := t.Year() + 8 // 覆盖闰年周期（含 2 月 29 日）

	for t.Year() <= maxYear {
		// 1. 匹配月份
		if (c.months & (1 << uint(t.Month()))) == 0 {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc)
			continue
		}
		// 2. 匹配日期（dom 与 dow 遵循 Vixie Cron 语义）
		if !c.dayMatches(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		// 3. 匹配小时
		if (c.hours & (1 << uint(t.Hour()))) == 0 {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, loc)
			continue
		}
		// 4. 匹配分钟
		if (c.minutes & (1 << uint(t.Minute()))) == 0 {
			t = t.Add(time.Minute)
			continue
		}
		return t
	}
	return time.Time{}
}

func (c *CronTrigger) dayMatches(t time.Time) bool {
	domMatch := (c.dom & (1 << uint(t.Day()))) != 0
	dowMatch := (c.dow & (1 << uint(t.Weekday()))) != 0
	if c.domWildcard && c.dowWildcard {
		return true
	}
	if c.domWildcard {
		return dowMatch
	}
	if c.dowWildcard {
		return domMatch
	}
	// 标准 Vixie Cron：dom 与 dow 均显式指定时任一匹配即可
	return domMatch || dowMatch
}

func parseCronField(field string, minVal, maxVal int, aliases map[string]int, foldSevenToZero bool) (uint64, bool, error) {
	if field == "" {
		return 0, false, fmt.Errorf("字段为空")
	}
	isWildcard := field == "*" || field == "?"
	var bits uint64
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return 0, false, fmt.Errorf("逗号分隔中存在空项")
		}
		step := 1
		rangePart := part
		if strings.Contains(part, "/") {
			pieces := strings.Split(part, "/")
			if len(pieces) != 2 {
				return 0, false, fmt.Errorf("步长语法错误: %q", part)
			}
			rangePart = pieces[0]
			s, err := strconv.Atoi(pieces[1])
			if err != nil || s <= 0 {
				return 0, false, fmt.Errorf("步长必须为正整数: %q", pieces[1])
			}
			step = s
		}

		var start, end int
		switch {
		case rangePart == "*" || rangePart == "?":
			start = minVal
			end = maxVal
			if foldSevenToZero && end == 7 {
				end = 6
			}
		case strings.Contains(rangePart, "-"):
			bounds := strings.Split(rangePart, "-")
			if len(bounds) != 2 {
				return 0, false, fmt.Errorf("区间语法错误: %q", rangePart)
			}
			var err error
			start, err = parseCronAtom(bounds[0], minVal, maxVal, aliases)
			if err != nil {
				return 0, false, err
			}
			end, err = parseCronAtom(bounds[1], minVal, maxVal, aliases)
			if err != nil {
				return 0, false, err
			}
			if start > end {
				return 0, false, fmt.Errorf("区间起点 %d 大于终点 %d", start, end)
			}
		default:
			v, err := parseCronAtom(rangePart, minVal, maxVal, aliases)
			if err != nil {
				return 0, false, err
			}
			start = v
			if strings.Contains(part, "/") {
				end = maxVal
				if foldSevenToZero && end == 7 {
					end = 6
				}
			} else {
				end = v
			}
		}

		for v := start; v <= end; v += step {
			bitPos := v
			if foldSevenToZero && bitPos == 7 {
				bitPos = 0
			}
			bits |= 1 << uint(bitPos)
		}
	}
	if bits == 0 {
		return 0, false, fmt.Errorf("未匹配任何有效值")
	}
	return bits, isWildcard, nil
}

func parseCronAtom(raw string, minVal, maxVal int, aliases map[string]int) (int, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if aliases != nil {
		if v, ok := aliases[s]; ok {
			return v, nil
		}
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("无效数值 %q", raw)
	}
	if v < minVal || v > maxVal {
		return 0, fmt.Errorf("数值 %d 超出范围 [%d, %d]", v, minVal, maxVal)
	}
	return v, nil
}

func hasReachableMonthDay(months uint16, dom uint32) bool {
	maxDayOfMonth := [13]int{0, 31, 29, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}
	for m := 1; m <= 12; m++ {
		if (months & (1 << uint(m))) == 0 {
			continue
		}
		for d := 1; d <= maxDayOfMonth[m]; d++ {
			if (dom & (1 << uint(d))) != 0 {
				return true
			}
		}
	}
	return false
}
