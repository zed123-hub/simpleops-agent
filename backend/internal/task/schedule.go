package task

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 本文件是定时规则：页面上用人话选（每天、每周几、每月几号、每月第几个工作日、每隔几小时），
// 存成结构化的 JSON，由程序按环境时区算出下次运行时间。
//
// 为什么不直接存 cron 表达式：“每月第 1 个工作日”这种最常见的报告时间 cron 写不出来；
// 结构化的规则页面好回显、好翻译，也不会被手写出“每分钟一次”这种把 token 烧光的规则。

// 定时规则的种类（Schedule.Every）。
const (
	EveryDay          = "day"           // 每天 HH:MM
	EveryWeek         = "week"          // 每周几 HH:MM（可以多选）
	EveryMonthDay     = "month_day"     // 每月几号 HH:MM（小月没有 31 号时按月底）
	EveryMonthWorkday = "month_workday" // 每月第几个工作日 HH:MM（工作日按周一到周五算，节假日以后再加）
	EveryHours        = "hours"         // 每隔几小时，从 00:MM 起
)

// Schedule 是一个定时规则。
type Schedule struct {
	Every    string `json:"every"`
	Time     string `json:"time"`               // "09:00"；every=hours 时只用分钟
	Weekdays []int  `json:"weekdays,omitempty"` // every=week：1=周一 … 7=周日
	Day      int    `json:"day,omitempty"`      // every=month_day：1～31；every=month_workday：第几个工作日 1～10
	Hours    int    `json:"hours,omitempty"`    // every=hours：间隔小时数，能整除 24（1、2、3、4、6、8、12）
}

// ErrSchedule 表示定时规则不合法。
var ErrSchedule = errors.New("定时规则不合法")

// clock 解析 "HH:MM"。
func (s Schedule) clock() (int, int, error) {
	parts := strings.Split(strings.TrimSpace(s.Time), ":")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("%w：时间要写成 09:00 这样", ErrSchedule)
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, fmt.Errorf("%w：时间要写成 09:00 这样（00:00～23:59）", ErrSchedule)
	}
	return h, m, nil
}

// Validate 检查规则，并把星期去重排序。
func (s *Schedule) Validate() error {
	if _, _, err := s.clock(); err != nil {
		return err
	}
	switch s.Every {
	case EveryDay:
	case EveryWeek:
		seen := map[int]bool{}
		days := []int{}
		for _, d := range s.Weekdays {
			if d < 1 || d > 7 {
				return fmt.Errorf("%w：星期只能是 1（周一）到 7（周日）", ErrSchedule)
			}
			if !seen[d] {
				seen[d] = true
				days = append(days, d)
			}
		}
		if len(days) == 0 {
			return fmt.Errorf("%w：每周至少选一天", ErrSchedule)
		}
		sort.Ints(days)
		s.Weekdays = days
	case EveryMonthDay:
		if s.Day < 1 || s.Day > 31 {
			return fmt.Errorf("%w：每月几号只能是 1～31", ErrSchedule)
		}
	case EveryMonthWorkday:
		if s.Day < 1 || s.Day > 10 {
			return fmt.Errorf("%w：每月第几个工作日只能是 1～10", ErrSchedule)
		}
	case EveryHours:
		switch s.Hours {
		case 1, 2, 3, 4, 6, 8, 12:
		default:
			return fmt.Errorf("%w：每隔几小时只能是 1、2、3、4、6、8、12（要能整除 24）", ErrSchedule)
		}
	default:
		return fmt.Errorf("%w：不认识的周期 %q", ErrSchedule, s.Every)
	}
	return nil
}

// Next 返回 after 之后（不含 after）的下一次运行时间，按 loc 时区算。规则不合法时返回零值。
func (s Schedule) Next(after time.Time, loc *time.Location) time.Time {
	h, m, err := s.clock()
	if err != nil {
		return time.Time{}
	}
	local := after.In(loc)
	day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	// 最多往后找 400 天（每月第 10 个工作日、每月 31 号等规则一年内一定有）。
	for i := 0; i < 400; i++ {
		d := day.AddDate(0, 0, i)
		for _, at := range s.timesOn(d, h, m, loc) {
			if at.After(after) {
				return at
			}
		}
	}
	return time.Time{}
}

// timesOn 返回某一天里按规则要运行的时间（从早到晚）。
func (s Schedule) timesOn(d time.Time, h, m int, loc *time.Location) []time.Time {
	at := func(hour int) time.Time { return time.Date(d.Year(), d.Month(), d.Day(), hour, m, 0, 0, loc) }
	switch s.Every {
	case EveryDay:
		return []time.Time{at(h)}
	case EveryWeek:
		wd := isoWeekday(d)
		for _, x := range s.Weekdays {
			if x == wd {
				return []time.Time{at(h)}
			}
		}
	case EveryMonthDay:
		last := daysIn(d.Year(), d.Month())
		if d.Day() == min(s.Day, last) {
			return []time.Time{at(h)}
		}
	case EveryMonthWorkday:
		if workdayIndex(d) == s.Day {
			return []time.Time{at(h)}
		}
	case EveryHours:
		var out []time.Time
		for hour := 0; hour < 24; hour += s.Hours {
			out = append(out, at(hour))
		}
		return out
	}
	return nil
}

// NextN 返回接下来 n 次运行时间（页面让人核对“接下来 3 次”）。
func (s Schedule) NextN(after time.Time, loc *time.Location, n int) []time.Time {
	out := make([]time.Time, 0, n)
	for len(out) < n {
		next := s.Next(after, loc)
		if next.IsZero() {
			break
		}
		out = append(out, next)
		after = next
	}
	return out
}

// PerDay 返回一天最多运行几次（按天、周、月的规则都算 1 次）。
func (s Schedule) PerDay() int {
	if s.Every == EveryHours && s.Hours > 0 {
		return 24 / s.Hours
	}
	return 1
}

// Period 返回大致的运行间隔（判断“错过了多久算补跑”用）。
func (s Schedule) Period() time.Duration {
	switch s.Every {
	case EveryHours:
		return time.Duration(s.Hours) * time.Hour
	case EveryDay:
		return 24 * time.Hour
	case EveryWeek:
		return 7 * 24 * time.Hour / time.Duration(max(len(s.Weekdays), 1))
	default:
		return 28 * 24 * time.Hour
	}
}

var weekdayNames = []string{"", "周一", "周二", "周三", "周四", "周五", "周六", "周日"}

// Describe 把规则写成人话，例如“每月第 1 个工作日 09:00”（通知、提示词、操作日志用；页面自己按界面语言写）。
func (s Schedule) Describe() string {
	switch s.Every {
	case EveryDay:
		return "每天 " + s.Time
	case EveryWeek:
		names := make([]string, 0, len(s.Weekdays))
		for _, d := range s.Weekdays {
			if d >= 1 && d <= 7 {
				names = append(names, weekdayNames[d])
			}
		}
		if len(names) == 5 && s.Weekdays[0] == 1 && s.Weekdays[4] == 5 {
			return "每个工作日（周一到周五） " + s.Time
		}
		return "每周" + strings.Join(names, "、") + " " + s.Time
	case EveryMonthDay:
		return fmt.Sprintf("每月 %d 号 %s", s.Day, s.Time)
	case EveryMonthWorkday:
		return fmt.Sprintf("每月第 %d 个工作日 %s", s.Day, s.Time)
	case EveryHours:
		minute := "00"
		if parts := strings.Split(s.Time, ":"); len(parts) == 2 {
			minute = parts[1]
		}
		return fmt.Sprintf("每 %d 小时（00:%s 起）", s.Hours, minute)
	}
	return s.Every
}

// isoWeekday 返回 1（周一）到 7（周日）。
func isoWeekday(t time.Time) int {
	if t.Weekday() == time.Sunday {
		return 7
	}
	return int(t.Weekday())
}

func daysIn(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// workdayIndex 返回 d 是当月第几个工作日（周一到周五），周末返回 0。
func workdayIndex(d time.Time) int {
	if wd := isoWeekday(d); wd > 5 {
		return 0
	}
	n := 0
	for day := 1; day <= d.Day(); day++ {
		if isoWeekday(time.Date(d.Year(), d.Month(), day, 12, 0, 0, 0, time.UTC)) <= 5 {
			n++
		}
	}
	return n
}
