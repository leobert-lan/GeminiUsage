package flowcdp

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ParsedFlowSnapshot holds video/AI credits and reset date extracted from Google Flow / Labs pages.
//
// 典型页面原文样例（labs.google/fx/tools/flow）：
//
//	PRO
//	1,050 个 Google Flow 点数
//	重置时间：1月9日22:17
type ParsedFlowSnapshot struct {
	OK           bool
	NeedsLogin   bool
	Reason       string
	Email        string
	Remaining    *int
	MonthlyTotal *int
	ResetDate    string // YYYY-MM-DD
	RawExcerpt   string
}

var (
	reLoginURL        = regexp.MustCompile(`(?i)accounts\.google\.com|consent\.google\.com|google\.com/sorry`)
	rePricingURL      = regexp.MustCompile(`(?i)one\.google\.com/(?:plans|about|ai-plan)`)
	reEmail           = regexp.MustCompile(`(?i)[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,}`)
	reFractionCredits = regexp.MustCompile(`(?i)(\d[\d,]*)\s*/\s*(\d[\d,]*)\s*(?:monthly\s+)?(?:ai\s+)?(?:credits?|积分|点数)`)
	reFlowZhCount     = regexp.MustCompile(`(?i)(\d[\d,]*)\s*个?\s*(?:google\s+)?flow\s*(?:视频)?(?:点数|积分)`)
	reZhRemaining     = regexp.MustCompile(`(?i)(?:剩余|可用|当前)\s*(\d[\d,]*)\s*(?:点|个)?\s*(?:ai\s*)?(?:视频)?(?:积分|点数)`)
	reZhColon         = regexp.MustCompile(`(?i)(?:ai\s*)?(?:视频)?(?:积分|点数)[:：\s]+(\d[\d,]*)`)
	reZhAI            = regexp.MustCompile(`(?i)(\d[\d,]*)\s*(?:点|个)?\s*ai\s*(?:积分|点数)`)
	reEnCredits       = regexp.MustCompile(`(?im)(?:^|[\s:(])(\d[\d,]*)\s*(?:monthly\s+)?(?:google\s+flow\s+)?(?:ai\s+)?credits?(?:\s+(?:remaining|left|available))?`)
	reLabelCard       = regexp.MustCompile(`(?i)(?:remaining|available|current|balance)[^\n]{0,36}(?:ai\s+)?credits?|(?:剩余|可用|当前)[^\n]{0,16}(?:ai\s*)?(?:视频)?(?:积分|点数)|(?:ai\s*)?(?:视频)?(?:积分|点数)(?:余额|剩余)?$`)
	reNextFrac        = regexp.MustCompile(`^(\d[\d,]*)\s*/\s*(\d[\d,]*)$`)
	reNextNum         = regexp.MustCompile(`(?i)^(\d[\d,]*)(?:\s*(?:(?:ai\s+)?credits?|积分|点数))?$`)
	rePlainNum        = regexp.MustCompile(`(\d[\d,]*)`)
	reActivityDelta   = regexp.MustCompile(`(?im)^[^\n]{0,40}[+-]\s*\d[\d,]*\s*(?:ai\s*)?(?:credits?|积分|点数)[^\n]*$`)
	reZhDate          = regexp.MustCompile(`(?:(?:重置|清零|刷新|续订)[^\n]{0,12}?)?(?:(\d{4})\s*年\s*)?(\d{1,2})\s*月\s*(\d{1,2})\s*日`)
	reResetHint       = regexp.MustCompile(`(?i)重置|清零|刷新|续订|到期|reset|renew|refresh`)
	reEnDate          = regexp.MustCompile(`(?i)(?:next\s+refresh\s+date[:\s]*|(?:resets?|renews?|refreshes?)\s+(?:on\s+)?)([a-z]{3,9})\s+(\d{1,2})(?:,?\s*(\d{4}))?`)
	reExcerptSignal   = regexp.MustCompile(`(?i)(credit|flow|reset|renew|refresh|\bpro\b|\bultra\b|积分|点数|重置|清零|剩余)`)
)

var monthMap = map[string]time.Month{
	"jan": time.January, "january": time.January,
	"feb": time.February, "february": time.February,
	"mar": time.March, "march": time.March,
	"apr": time.April, "april": time.April,
	"may": time.May,
	"jun": time.June, "june": time.June,
	"jul": time.July, "july": time.July,
	"aug": time.August, "august": time.August,
	"sep": time.September, "sept": time.September, "september": time.September,
	"oct": time.October, "october": time.October,
	"nov": time.November, "november": time.November,
	"dec": time.December, "december": time.December,
}

func IsLoginOrChallengeURL(rawURL string) bool {
	return strings.TrimSpace(rawURL) == "" || reLoginURL.MatchString(rawURL)
}

// ParseFlowPage extracts Google Flow / Google One AI credits and reset date from rendered page text.
func ParseFlowPage(pageURL, text string, accountHints []string, now time.Time) ParsedFlowSnapshot {
	out := ParsedFlowSnapshot{
		RawExcerpt: extractFlowExcerpt(text),
	}

	if IsLoginOrChallengeURL(pageURL) {
		out.NeedsLogin = true
		out.Reason = "跳转到 Google 登录/验证页，请先完成人工登录"
		return out
	}

	// 1. Account email detection (prefer aria-label hints)
	for _, hint := range accountHints {
		if m := reEmail.FindString(hint); m != "" {
			out.Email = strings.ToLower(m)
			break
		}
	}
	if out.Email == "" {
		if m := reEmail.FindString(text); m != "" {
			out.Email = strings.ToLower(m)
		}
	}

	if rePricingURL.MatchString(pageURL) {
		out.Reason = "命中套餐宣传页，忽略营销积分数字"
		return out
	}

	// Strip activity delta rows (e.g. "-10 credits") so they are never mistaken for account balance.
	clean := reActivityDelta.ReplaceAllString(strings.ReplaceAll(text, "\r\n", "\n"), "")
	lines := splitNonEmptyLines(clean)

	// 2. Parse credits remaining (and optional monthly total)
	if m := reFractionCredits.FindStringSubmatch(clean); len(m) == 3 {
		if rem, ok := parseCommaInt(m[1]); ok {
			out.Remaining = &rem
		}
		if tot, ok := parseCommaInt(m[2]); ok {
			out.MonthlyTotal = &tot
		}
	}

	if out.Remaining == nil {
		if m := reFlowZhCount.FindStringSubmatch(clean); len(m) == 2 {
			if rem, ok := parseCommaInt(m[1]); ok {
				out.Remaining = &rem
			}
		}
	}

	if out.Remaining == nil {
		for i, line := range lines {
			if !reLabelCard.MatchString(line) {
				continue
			}
			if idx := rePlainNum.FindStringIndex(line); idx != nil {
				if idx[0] == 0 || (line[idx[0]-1] != '+' && line[idx[0]-1] != '-') {
					if rem, ok := parseCommaInt(line[idx[0]:idx[1]]); ok {
						out.Remaining = &rem
						break
					}
				}
			}
			if i+1 < len(lines) {
				next := lines[i+1]
				if mf := reNextFrac.FindStringSubmatch(next); len(mf) == 3 {
					if rem, ok := parseCommaInt(mf[1]); ok {
						out.Remaining = &rem
					}
					if tot, ok := parseCommaInt(mf[2]); ok {
						out.MonthlyTotal = &tot
					}
					break
				}
				if mn := reNextNum.FindStringSubmatch(next); len(mn) == 2 {
					if rem, ok := parseCommaInt(mn[1]); ok {
						out.Remaining = &rem
						break
					}
				}
			}
		}
	}

	if out.Remaining == nil {
		for _, re := range []*regexp.Regexp{reZhRemaining, reZhColon, reZhAI, reEnCredits} {
			if m := re.FindStringSubmatch(clean); len(m) == 2 {
				if rem, ok := parseCommaInt(m[1]); ok {
					out.Remaining = &rem
					break
				}
			}
		}
	}

	// 3. Parse monthly reset date
	if reResetHint.MatchString(clean) {
		if m := reZhDate.FindStringSubmatch(clean); len(m) == 4 {
			mon, _ := strconv.Atoi(m[2])
			day, _ := strconv.Atoi(m[3])
			if mon >= 1 && mon <= 12 && day >= 1 && day <= 31 {
				year := inferYear(time.Month(mon), day, now)
				if m[1] != "" {
					if parsedY, err := strconv.Atoi(m[1]); err == nil && parsedY >= 2024 {
						year = parsedY
					}
				}
				out.ResetDate = fmt.Sprintf("%04d-%02d-%02d", year, mon, day)
			}
		}
	}
	if out.ResetDate == "" {
		if m := reEnDate.FindStringSubmatch(clean); len(m) == 4 {
			if mon, ok := monthMap[strings.ToLower(m[1])]; ok {
				day, _ := strconv.Atoi(m[2])
				if day >= 1 && day <= 31 {
					year := inferYear(mon, day, now)
					if m[3] != "" {
						if parsedY, err := strconv.Atoi(m[3]); err == nil && parsedY >= 2024 {
							year = parsedY
						}
					}
					out.ResetDate = fmt.Sprintf("%04d-%02d-%02d", year, int(mon), day)
				}
			}
		}
	}

	if out.Remaining == nil && out.ResetDate == "" {
		// Detect explicit unauthenticated landing page text ("Sign in" / "登录")
		low := strings.ToLower(clean)
		if (strings.Contains(low, "sign in") || strings.Contains(clean, "登录")) &&
			!strings.Contains(clean, "点数") && !strings.Contains(low, "credits") {
			out.NeedsLogin = true
			out.Reason = "Flow 页面尚未登录，请先运行 flow-browser.ps1 login"
			return out
		}
		out.Reason = "Flow 页面已打开，但未检测到积分数字"
		return out
	}

	out.OK = true
	return out
}

func inferYear(month time.Month, day int, now time.Time) int {
	loc := now.Location()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	cand := time.Date(now.Year(), month, day, 0, 0, 0, 0, loc)
	if !cand.Before(today) {
		return now.Year()
	}
	return now.Year() + 1
}

func parseCommaInt(raw string) (int, bool) {
	s := strings.ReplaceAll(strings.TrimSpace(raw), ",", "")
	if s == "" {
		return 0, false
	}
	v, err := strconv.Atoi(s)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}

func splitNonEmptyLines(text string) []string {
	raw := strings.Split(text, "\n")
	out := make([]string, 0, len(raw))
	for _, l := range raw {
		if t := strings.TrimSpace(l); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func extractFlowExcerpt(text string) string {
	lines := splitNonEmptyLines(strings.ReplaceAll(text, "\r\n", "\n"))
	matched := make([]string, 0, 8)
	chars := 0
	for _, l := range lines {
		if !reExcerptSignal.MatchString(l) {
			continue
		}
		if len(l) > 140 {
			l = l[:140]
		}
		if chars+len(l) > 600 {
			break
		}
		matched = append(matched, l)
		chars += len(l) + 1
	}
	if len(matched) > 0 {
		return strings.Join(matched, "\n")
	}
	if len(lines) > 8 {
		lines = lines[:8]
	}
	res := strings.Join(lines, "\n")
	if len(res) > 360 {
		res = res[:360]
	}
	return res
}
