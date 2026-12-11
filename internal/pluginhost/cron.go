package pluginhost

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// cronSchedule 表示标准 5 段（分 时 日 月 周）Cron 表达式解析结果。
type cronSchedule struct {
	minutes map[int]bool
	hours   map[int]bool
	dom     map[int]bool
	months  map[int]bool
	dow     map[int]bool
}

func parseCronExpr(expr string) (*cronSchedule, error) {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return nil, fmt.Errorf("无效的 5 段 Cron 表达式: %q", expr)
	}
	minSet, err := parseCronField(fields[0], 0, 59)
	if err != nil {
		return nil, fmt.Errorf("分钟段错误: %w", err)
	}
	hourSet, err := parseCronField(fields[1], 0, 23)
	if err != nil {
		return nil, fmt.Errorf("小时段错误: %w", err)
	}
	domSet, err := parseCronField(fields[2], 1, 31)
	if err != nil {
		return nil, fmt.Errorf("日段错误: %w", err)
	}
	monSet, err := parseCronField(fields[3], 1, 12)
	if err != nil {
		return nil, fmt.Errorf("月段错误: %w", err)
	}
	dowSet, err := parseCronField(fields[4], 0, 7)
	if err != nil {
		return nil, fmt.Errorf("周段错误: %w", err)
	}
	if dowSet[7] {
		dowSet[0] = true
	}
	return &cronSchedule{
		minutes: minSet,
		hours:   hourSet,
		dom:     domSet,
		months:  monSet,
		dow:     dowSet,
	}, nil
}

func (s *cronSchedule) Matches(t time.Time) bool {
	return s.minutes[t.Minute()] &&
		s.hours[t.Hour()] &&
		s.dom[t.Day()] &&
		s.months[int(t.Month())] &&
		s.dow[int(t.Weekday())]
}

func parseCronField(raw string, minVal, maxVal int) (map[int]bool, error) {
	out := make(map[int]bool)
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("空子段")
		}
		step := 1
		rangePart := part
		if idx := strings.IndexByte(part, '/'); idx >= 0 {
			rangePart = part[:idx]
			st, err := strconv.Atoi(part[idx+1:])
			if err != nil || st <= 0 {
				return nil, fmt.Errorf("非法步长 %q", part)
			}
			step = st
		}
		start, end := minVal, maxVal
		if rangePart != "*" {
			if idx := strings.IndexByte(rangePart, '-'); idx >= 0 {
				a, err1 := strconv.Atoi(rangePart[:idx])
				b, err2 := strconv.Atoi(rangePart[idx+1:])
				if err1 != nil || err2 != nil || a < minVal || b > maxVal || a > b {
					return nil, fmt.Errorf("非法范围 %q", part)
				}
				start, end = a, b
			} else {
				v, err := strconv.Atoi(rangePart)
				if err != nil || v < minVal || v > maxVal {
					return nil, fmt.Errorf("非法数值 %q", part)
				}
				start = v
				if !strings.Contains(part, "/") {
					end = v
				}
			}
		}
		for v := start; v <= end; v += step {
			out[v] = true
		}
	}
	return out, nil
}
