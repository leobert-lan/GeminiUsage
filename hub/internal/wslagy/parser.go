package wslagy

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gemini-usage-hub/internal/model"
)

// ParsedUsage represents the normalized quota snapshot extracted from `agy usage --json`
// (or fallback text output).
//
// 官方 `agy usage --json`（v1.6.4+）标准产物契约样例：
//
//	{
//	  "conversation_id": "",
//	  "status": "SUCCESS",
//	  "response": "Gemini Models\tWeekly Limit Remaining\t82%\t2026-12-30T15:35:47Z\nGemini Models\tFive Hour Limit Remaining\t56%\t2026-12-28T06:29:16Z\n...",
//	  "command": {
//	    "name": "usage",
//	    "data": {
//	      "groups": [
//	        {
//	          "name": "Gemini Models",
//	          "buckets": [
//	            {"id": "gemini-weekly", "name": "Weekly Limit Remaining", "window": "weekly", "remaining_fraction": 0.8219, "reset_time": "2026-12-30T15:35:47Z"},
//	            {"id": "gemini-5h",     "name": "Five Hour Limit Remaining", "window": "5h",  "remaining_fraction": 0.5615, "reset_time": "2026-12-28T06:29:16Z"}
//	          ]
//	        },
//	        {
//	          "name": "Claude and GPT models",
//	          "buckets": [
//	            {"id": "3p-weekly", "name": "Weekly Limit Remaining", "window": "weekly", "remaining_fraction": 1},
//	            {"id": "3p-5h",     "name": "Five Hour Limit Remaining", "window": "5h",  "remaining_fraction": 1}
//	          ]
//	        }
//	      ]
//	    }
//	  }
//	}
//
// 解析优先级：
//   1. 优先按官方强类型结构 `command.data.groups[].buckets[]` 直接提取 `remaining_fraction`（0..1）与 `reset_time`（RFC3339）；
//   2. 若未来版本字段路径变化，降级到通用 JSON 递归提取与 `response` TSV/文本行解析。
type ParsedUsage struct {
	Fresh                 bool
	FreshStatus           string
	NeedsLogin            bool
	ErrorReason           string
	Email                 string
	Tier                  string
	RemainingPct          *int
	WeeklyRemainingPct    *int
	ResetAt               string
	CooldownMinutes       *int
	WeeklyResetAt         string
	WeeklyCooldownMinutes *int
	Models                []model.ModelQuotaItem
	RawExcerpt            string
}

type agyUsageEnvelope struct {
	Status   string `json:"status"`
	Error    string `json:"error"`
	Response string `json:"response"`
	Command  *struct {
		Name string `json:"name"`
		Data *struct {
			Description string `json:"description"`
			Groups      []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Buckets     []struct {
					ID                string   `json:"id"`
					Name              string   `json:"name"`
					Description       string   `json:"description"`
					Window            string   `json:"window"`
					RemainingFraction *float64 `json:"remaining_fraction"`
					RemainingPct      *float64 `json:"remaining_percentage"`
					ResetTime         string   `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

type quotaEntry struct {
	ModelGroup    string
	LimitKind     string // "5h" | "weekly" | ""
	RemainingPct  *int
	ResetAt       string
	CooldownMin   *int
	ResetText     string
	IsCountedOnly bool
}

var (
	reAuthRequired = regexp.MustCompile(`(?i)(please\s+sign\s+in|not\s+signed\s+in|authentication\s+required|unauthenticated|run\s+['"]?agy\s+login|login\s+required|expired\s+token|invalid_grant)`)
	reEmail        = regexp.MustCompile(`(?i)\b[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,}\b`)
	rePctLeft      = regexp.MustCompile(`(?i)(\d{1,3}(?:\.\d+)?)\s*%\s*(?:left|remaining|available)`)
	rePctUsed      = regexp.MustCompile(`(?i)(\d{1,3}(?:\.\d+)?)\s*%\s*(?:used|consumed|spent)`)
	rePctBare      = regexp.MustCompile(`(\d{1,3}(?:\.\d+)?)\s*%`)
	reExhausted    = regexp.MustCompile(`(?i)\b(?:quota\s+(?:exhausted|reached)|limit\s+reached|0\s*%)\b`)
	reDurToken     = regexp.MustCompile(`(?i)(\d+)\s*(d|day|days|h|hr|hrs|hour|hours|m|min|mins|minute|minutes)`)
	reRFC3339      = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)
	reLimit5h      = regexp.MustCompile(`(?i)\b(?:5\s*h|5-?hour|five[\s-]*hour|short[\s-]*window|five_hour)\b`)
	reLimitWeekly  = regexp.MustCompile(`(?i)\b(?:week(?:ly)?|7\s*d|7-?day|weekly_limit)\b`)
	reResetAfter   = regexp.MustCompile(`(?i)(?:resets?\s+(?:in\s+)?|refreshes?\s+(?:in\s+)?|reset\s+at\s+)([^\n|]+)`)
)

// ParseUsageOutput converts raw stdout/stderr/err from `agy usage --json` into a ParsedUsage.
func ParseUsageOutput(stdout, stderr string, execErr error, now time.Time) ParsedUsage {
	out := ParsedUsage{
		FreshStatus: "error",
	}
	combined := strings.TrimSpace(strings.TrimSpace(stdout) + "\n" + strings.TrimSpace(stderr))
	out.RawExcerpt = clipExcerpt(combined, 1100)

	if m := reEmail.FindString(combined); m != "" {
		out.Email = strings.ToLower(m)
	}
	out.Tier = detectTierFromText(combined)

	// 1. Check explicit unauthenticated errors first (e.g. "Error: Please sign in to view account usage.")
	if reAuthRequired.MatchString(combined) {
		out.NeedsLogin = true
		out.FreshStatus = "login_required"
		out.ErrorReason = firstNonEmptyLine(combined)
		return out
	}

	trimmedOut := strings.TrimSpace(stdout)
	if trimmedOut == "" {
		if execErr != nil {
			out.ErrorReason = compactErr(stderr, execErr)
		} else {
			out.ErrorReason = "agy usage 返回为空"
		}
		return out
	}

	// 2. Attempt JSON decoding (official agy v1.6.4 `command.data.groups` first, then generic JSON / response text)
	var entries []quotaEntry
	if jsonPayload, ok := extractJSONPayload(trimmedOut); ok {
		// 2a. First-class typed decode for official `agy usage --json` (`command.data.groups[].buckets[]`)
		var env agyUsageEnvelope
		if err := json.Unmarshal([]byte(jsonPayload), &env); err == nil {
			if strings.TrimSpace(env.Error) != "" {
				out.NeedsLogin = reAuthRequired.MatchString(env.Error)
				if out.NeedsLogin {
					out.FreshStatus = "login_required"
				}
				out.ErrorReason = strings.TrimSpace(env.Error)
				return out
			}
			if env.Response != "" {
				out.RawExcerpt = clipExcerpt(env.Response, 1100)
			}
			if env.Command != nil && env.Command.Data != nil && len(env.Command.Data.Groups) > 0 {
				for _, g := range env.Command.Data.Groups {
					gName := cleanGroupName(g.Name)
					if gName == "" {
						gName = "Gemini Models"
					}
					for _, b := range g.Buckets {
						var pctPtr *int
						if b.RemainingFraction != nil && !math.IsNaN(*b.RemainingFraction) && !math.IsInf(*b.RemainingFraction, 0) {
							p := normalizePercentValue(*b.RemainingFraction, true)
							pctPtr = &p
						} else if b.RemainingPct != nil && !math.IsNaN(*b.RemainingPct) && !math.IsInf(*b.RemainingPct, 0) {
							p := normalizePercentValue(*b.RemainingPct, false)
							pctPtr = &p
						}
						if pctPtr == nil {
							continue
						}
						kind := classifyLimitKind(b.Window)
						if kind == "" {
							kind = classifyLimitKind(b.ID)
						}
						if kind == "" {
							kind = classifyLimitKind(b.Name)
						}
						resetAt, cdMin, resetText := parseResetSpec(b.ResetTime, now)
						entries = append(entries, quotaEntry{
							ModelGroup:   gName,
							LimitKind:    kind,
							RemainingPct: pctPtr,
							ResetAt:      resetAt,
							CooldownMin:  cdMin,
							ResetText:    resetText,
						})
					}
				}
			}
		}

		// 2b. Generic JSON + `response` text fallback when typed `command.data.groups` is absent
		if len(entries) == 0 {
			var topAny any
			if err := json.Unmarshal([]byte(jsonPayload), &topAny); err == nil {
				if envErr, needsLogin := inspectEnvelopeError(topAny); envErr != "" {
					out.NeedsLogin = needsLogin || reAuthRequired.MatchString(envErr)
					if out.NeedsLogin {
						out.FreshStatus = "login_required"
					}
					out.ErrorReason = envErr
					return out
				}

				// Extract email / tier if embedded in JSON metadata
				if em := findFirstStringField(topAny, "email", "account_email", "accountEmail", "user_email"); em != "" {
					out.Email = strings.ToLower(strings.TrimSpace(em))
				}
				if pl := findFirstStringField(topAny, "plan", "tier", "subscription", "plan_name", "planName"); pl != "" {
					if t := detectTierFromText(pl); t != "" {
						out.Tier = t
					}
				}

				entries = extractStructuredEntries(topAny, now)

				if len(entries) == 0 {
					if respText := findFirstStringField(topAny, "response", "text", "output", "message"); respText != "" {
						if reAuthRequired.MatchString(respText) {
							out.NeedsLogin = true
							out.FreshStatus = "login_required"
							out.ErrorReason = firstNonEmptyLine(respText)
							return out
						}
						if out.Email == "" {
							if em := reEmail.FindString(respText); em != "" {
								out.Email = strings.ToLower(em)
							}
						}
						if out.Tier == "" {
							out.Tier = detectTierFromText(respText)
						}
						out.RawExcerpt = clipExcerpt(respText, 1100)
						entries = parseUsageText(respText, now)
					}
				}
			}
		}
	}

	// 3. Fallback: parse stdout directly as plain text table/blocks
	if len(entries) == 0 {
		entries = parseUsageText(trimmedOut, now)
	}

	if len(entries) == 0 {
		if execErr != nil {
			out.ErrorReason = compactErr(stderr, execErr)
		} else {
			out.FreshStatus = "no_data"
			out.ErrorReason = "agy usage 输出中未解析到有效额度字段"
		}
		return out
	}

	consolidateEntries(&out, entries, now)
	if out.RemainingPct == nil && out.WeeklyRemainingPct == nil && len(out.Models) == 0 {
		out.FreshStatus = "no_data"
		out.ErrorReason = "agy usage 未返回可用百分比额度"
		return out
	}

	out.Fresh = true
	out.FreshStatus = "fresh"
	return out
}

func extractJSONPayload(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", false
	}
	if strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") {
		return s, true
	}
	// Handle occasional leading diagnostic lines before JSON object on stdout
	idxObj := strings.IndexByte(s, '{')
	idxArr := strings.IndexByte(s, '[')
	idx := -1
	switch {
	case idxObj >= 0 && idxArr >= 0:
		if idxObj < idxArr {
			idx = idxObj
		} else {
			idx = idxArr
		}
	case idxObj >= 0:
		idx = idxObj
	case idxArr >= 0:
		idx = idxArr
	}
	if idx >= 0 {
		return s[idx:], true
	}
	return "", false
}

func inspectEnvelopeError(v any) (string, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return "", false
	}
	status := strings.ToUpper(strings.TrimSpace(asString(m["status"])))
	errStr := strings.TrimSpace(asString(m["error"]))
	if errStr != "" {
		return errStr, reAuthRequired.MatchString(errStr)
	}
	if status == "ERROR" || status == "INVALID" || status == "FAILED" {
		msg := strings.TrimSpace(asString(m["message"]))
		if msg == "" {
			msg = "agy usage returned status=" + status
		}
		return msg, reAuthRequired.MatchString(msg)
	}
	return "", false
}

func findFirstStringField(v any, keys ...string) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	for _, k := range keys {
		if raw, exists := m[k]; exists {
			if s := strings.TrimSpace(asString(raw)); s != "" {
				return s
			}
		}
	}
	// Check one nested level (`structured_output`, `data`, `account`, `result`)
	for _, nestedKey := range []string{"structured_output", "result", "data", "account", "user"} {
		if sub, exists := m[nestedKey]; exists {
			if subMap, ok := sub.(map[string]any); ok {
				for _, k := range keys {
					if raw, ok2 := subMap[k]; ok2 {
						if s := strings.TrimSpace(asString(raw)); s != "" {
							return s
						}
					}
				}
			}
		}
	}
	return ""
}

func extractStructuredEntries(top any, now time.Time) []quotaEntry {
	var entries []quotaEntry

	// Candidate list containers across possible CLI schema shapes
	collectList := func(raw any, inheritedGroup string) {
		arr, ok := raw.([]any)
		if !ok {
			return
		}
		for _, item := range arr {
			obj, ok := item.(map[string]any)
			if !ok {
				continue
			}
			// Nested limits array inside a model group object:
			// e.g. {"model_group":"Gemini Models","limits":[{"limit":"5h","remaining_percentage":96,...}]}
			group := firstMapString(obj, "model_group", "modelGroup", "group", "pool", "name", "model", "label", "title", "category")
			if group == "" {
				group = inheritedGroup
			}
			nestedFound := false
			for _, listKey := range []string{"limits", "quotas", "windows", "buckets", "tiers", "entries"} {
				if sub, exists := obj[listKey]; exists {
					if subArr, ok := sub.([]any); ok && len(subArr) > 0 {
						nestedFound = true
						for _, subItem := range subArr {
							if subObj, ok := subItem.(map[string]any); ok {
								if ent, ok := parseStructuredObject(subObj, group, now); ok {
									entries = append(entries, ent)
								}
							}
						}
					}
				}
			}
			if !nestedFound {
				if ent, ok := parseStructuredObject(obj, group, now); ok {
					entries = append(entries, ent)
				}
			}
		}
	}

	switch t := top.(type) {
	case []any:
		collectList(t, "")
	case map[string]any:
		// Unwrap common container keys (including nested `command.data`)
		containers := []map[string]any{t}
		for _, wrapKey := range []string{"structured_output", "result", "data", "usage", "quota", "command"} {
			if sub, ok := t[wrapKey].(map[string]any); ok {
				containers = append(containers, sub)
				if subData, ok2 := sub["data"].(map[string]any); ok2 {
					containers = append(containers, subData)
				}
			}
		}
		for _, c := range containers {
			for _, listKey := range []string{"quotas", "model_quotas", "modelQuotas", "limits", "buckets", "pools", "rows", "entries", "items", "models", "groups"} {
				if sub, exists := c[listKey]; exists {
					collectList(sub, "")
				}
			}
		}
	}
	return entries
}

func parseStructuredObject(obj map[string]any, inheritedGroup string, now time.Time) (quotaEntry, bool) {
	explicitGroup := firstMapString(obj, "model_group", "modelGroup", "group", "pool", "model")
	nameOrLabel := firstMapString(obj, "name", "label")
	group := explicitGroup
	if group == "" {
		if inheritedGroup != "" {
			// When nested inside a model group (e.g. groups[].buckets[]), child `name` names the limit bucket, not the group.
			group = inheritedGroup
		} else {
			group = nameOrLabel
		}
	}
	limitLabel := firstMapString(obj, "window", "window_type", "windowType", "limit", "limit_type", "limitType", "period", "type", "bucket", "kind", "id")
	if limitLabel == "" {
		limitLabel = nameOrLabel
	}

	kind := classifyLimitKind(limitLabel)
	if kind == "" {
		kind = classifyLimitKind(nameOrLabel)
	}
	if kind == "" {
		kind = classifyLimitKind(group)
	}

	var remPct *int
	// Remaining percentage keys (0..100 or 0.0..1.0 fraction)
	if v, ok := firstMapFloat(obj,
		"remaining_percentage", "remainingPercentage",
		"remaining_percent", "remainingPercent",
		"remaining_pct", "remainingPct",
		"percent_remaining", "percentRemaining",
		"percentage_remaining", "percentageRemaining",
		"left_percentage", "leftPercentage",
		"left_pct", "leftPct",
	); ok {
		p := normalizePercentValue(v, false)
		remPct = &p
	} else if v, ok := firstMapFloat(obj, "remaining_fraction", "remainingFraction"); ok {
		p := normalizePercentValue(v, true)
		remPct = &p
	} else if v, ok := firstMapFloat(obj,
		"used_percentage", "usedPercentage",
		"used_percent", "usedPercent",
		"used_pct", "usedPct",
		"percent_used", "percentUsed",
	); ok {
		used := normalizePercentValue(v, false)
		left := clampPct(100 - used)
		remPct = &left
	} else if v, ok := firstMapFloat(obj, "used_fraction", "usedFraction"); ok {
		used := normalizePercentValue(v, true)
		left := clampPct(100 - used)
		remPct = &left
	} else if remStr := firstMapString(obj, "remaining", "left", "available", "value", "status_text"); remStr != "" {
		if p, ok := extractPercentFromString(remStr); ok {
			remPct = &p
		}
	} else if remNum, ok := firstMapFloat(obj, "remaining"); ok {
		// Could be percentage if unit == "%" or 0..1 fraction, or count if total present
		unit := strings.ToLower(firstMapString(obj, "unit", "format"))
		if unit == "%" || unit == "percent" || unit == "percentage" {
			p := normalizePercentValue(remNum, false)
			remPct = &p
		} else if tot, okTot := firstMapFloat(obj, "total", "limit_total", "max", "capacity"); okTot && tot > 0 {
			p := clampPct(int(math.Round((remNum / tot) * 100)))
			remPct = &p
		}
	}

	if remPct == nil {
		// Check explicit exhausted boolean
		if b, ok := obj["exhausted"].(bool); ok && b {
			z := 0
			remPct = &z
		}
	}

	if remPct == nil {
		return quotaEntry{}, false
	}

	resetRaw := firstMapString(obj, "reset_time", "resetTime", "reset_at", "resetAt", "resets_at", "resetsAt", "resets_in", "resetsIn", "reset", "refresh_in", "refreshIn")
	resetAt, cdMin, resetText := parseResetSpec(resetRaw, now)

	// Also support numeric reset_in_seconds / reset_seconds / cooldown_minutes
	if cdMin == nil && resetAt == "" {
		if sec, ok := firstMapFloat(obj, "reset_in_seconds", "resetInSeconds", "reset_seconds", "resetSeconds"); ok && sec > 0 {
			m := int(math.Ceil(sec / 60.0))
			cdMin = &m
			resetAt = now.Add(time.Duration(sec) * time.Second).UTC().Format(time.RFC3339)
			resetText = formatShortDuration(time.Duration(sec) * time.Second)
		} else if mins, ok := firstMapFloat(obj, "cooldown_minutes", "cooldownMinutes", "reset_in_minutes", "resetInMinutes"); ok && mins > 0 {
			m := int(math.Ceil(mins))
			cdMin = &m
			resetAt = now.Add(time.Duration(m) * time.Minute).UTC().Format(time.RFC3339)
			resetText = formatShortDuration(time.Duration(m) * time.Minute)
		}
	}

	if group == "" {
		group = "Gemini Models"
	}

	return quotaEntry{
		ModelGroup:   cleanGroupName(group),
		LimitKind:    kind,
		RemainingPct: remPct,
		ResetAt:      resetAt,
		CooldownMin:  cdMin,
		ResetText:    resetText,
	}, true
}

// parseUsageText handles row-based and block-based output from `agy usage` / `/usage`.
func parseUsageText(text string, now time.Time) []quotaEntry {
	var entries []quotaEntry
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	currentGroup := ""

	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "---") || strings.HasPrefix(line, "===") {
			continue
		}
		// Skip table header rows
		low := strings.ToLower(line)
		if strings.Contains(low, "model group") && (strings.Contains(low, "limit") || strings.Contains(low, "remaining")) {
			continue
		}
		if strings.Contains(low, "ai credits") || strings.Contains(low, "model credits") {
			continue
		}

		// Detect standalone group heading (no percentage and no limit keyword)
		pct, hasPct := extractPercentFromString(line)
		kind := classifyLimitKind(line)

		if !hasPct && kind == "" {
			if isLikelyModelGroupHeading(line) {
				currentGroup = cleanGroupName(line)
			}
			continue
		}

		if !hasPct {
			continue
		}

		// Extract group name from the same row if tabular (split by tab, pipe, or 2+ spaces)
		rowGroup := currentGroup
		cols := splitTableColumns(line)
		if len(cols) >= 3 {
			firstCol := cleanGroupName(cols[0])
			if firstCol != "" && classifyLimitKind(firstCol) == "" && !rePctBare.MatchString(firstCol) {
				rowGroup = firstCol
				currentGroup = firstCol
			}
		} else if idx := findLimitKeywordIndex(line); idx > 2 {
			prefix := cleanGroupName(strings.TrimSpace(line[:idx]))
			if prefix != "" && !rePctBare.MatchString(prefix) {
				rowGroup = prefix
				currentGroup = prefix
			}
		}

		if rowGroup == "" {
			rowGroup = "Gemini Models"
		}

		resetAt, cdMin, resetText := parseResetFromLine(line, cols, now)
		pVal := pct
		entries = append(entries, quotaEntry{
			ModelGroup:   rowGroup,
			LimitKind:    kind,
			RemainingPct: &pVal,
			ResetAt:      resetAt,
			CooldownMin:  cdMin,
			ResetText:    resetText,
		})
	}
	return entries
}

func consolidateEntries(out *ParsedUsage, entries []quotaEntry, now time.Time) {
	// Aggregate by model group preserving encounter order.
	type groupAgg struct {
		name      string
		rem5h     *int
		remWeek   *int
		reset5h   string
		cd5h      *int
		text5h    string
		resetWeek string
		cdWeek    *int
		textWeek  string
	}

	order := make([]string, 0, len(entries))
	groups := make(map[string]*groupAgg)

	for _, e := range entries {
		if e.RemainingPct == nil {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(e.ModelGroup))
		if key == "" {
			key = "gemini models"
		}
		g, ok := groups[key]
		if !ok {
			g = &groupAgg{name: e.ModelGroup}
			groups[key] = g
			order = append(order, key)
		}
		val := *e.RemainingPct
		switch e.LimitKind {
		case "weekly":
			g.remWeek = &val
			if e.ResetAt != "" {
				g.resetWeek = e.ResetAt
			}
			if e.CooldownMin != nil {
				v := *e.CooldownMin
				g.cdWeek = &v
			}
			if e.ResetText != "" {
				g.textWeek = e.ResetText
			}
		case "5h":
			g.rem5h = &val
			if e.ResetAt != "" {
				g.reset5h = e.ResetAt
			}
			if e.CooldownMin != nil {
				v := *e.CooldownMin
				g.cd5h = &v
			}
			if e.ResetText != "" {
				g.text5h = e.ResetText
			}
		default:
			// Unlabeled single quota row: assign to 5h if empty, else weekly
			if g.rem5h == nil {
				g.rem5h = &val
				g.reset5h = e.ResetAt
				g.cd5h = e.CooldownMin
				g.text5h = e.ResetText
			} else if g.remWeek == nil {
				g.remWeek = &val
				g.resetWeek = e.ResetAt
				g.cdWeek = e.CooldownMin
				g.textWeek = e.ResetText
			}
		}
	}

	// Build ModelQuotaItem list and select primary Gemini coding pool
	var primary *groupAgg
	for _, key := range order {
		g := groups[key]
		rem5 := -1
		if g.rem5h != nil {
			rem5 = *g.rem5h
		}
		item := model.ModelQuotaItem{
			Name:            g.name,
			RemainingPct:    rem5,
			ResetText:       g.text5h,
			WeeklyResetText: g.textWeek,
		}
		if g.remWeek != nil {
			w := *g.remWeek
			item.WeeklyRemainingPct = &w
		}
		out.Models = append(out.Models, item)

		if primary == nil {
			primary = g
		} else if isPrimaryGeminiGroup(g.name) && !isPrimaryGeminiGroup(primary.name) {
			primary = g
		}
	}

	if primary != nil {
		out.RemainingPct = primary.rem5h
		out.WeeklyRemainingPct = primary.remWeek
		out.ResetAt = primary.reset5h
		out.CooldownMinutes = primary.cd5h
		out.WeeklyResetAt = primary.resetWeek
		out.WeeklyCooldownMinutes = primary.cdWeek
	}

	// Backfill ResetAt from CooldownMinutes if only relative duration was provided
	if out.ResetAt == "" && out.CooldownMinutes != nil && *out.CooldownMinutes > 0 {
		out.ResetAt = now.Add(time.Duration(*out.CooldownMinutes) * time.Minute).UTC().Format(time.RFC3339)
	}
	if out.WeeklyResetAt == "" && out.WeeklyCooldownMinutes != nil && *out.WeeklyCooldownMinutes > 0 {
		out.WeeklyResetAt = now.Add(time.Duration(*out.WeeklyCooldownMinutes) * time.Minute).UTC().Format(time.RFC3339)
	}
}

func isPrimaryGeminiGroup(name string) bool {
	low := strings.ToLower(name)
	if strings.Contains(low, "claude") || strings.Contains(low, "gpt") || strings.Contains(low, "third-party") || strings.Contains(low, "partner") {
		return false
	}
	return strings.Contains(low, "gemini") || strings.Contains(low, "neon") || strings.Contains(low, "carbon") || strings.Contains(low, "pro")
}

func isLikelyModelGroupHeading(line string) bool {
	if len(line) > 64 {
		return false
	}
	low := strings.ToLower(line)
	return strings.Contains(low, "gemini") ||
		strings.Contains(low, "claude") ||
		strings.Contains(low, "gpt") ||
		strings.Contains(low, "models") ||
		strings.Contains(low, "third-party")
}

func cleanGroupName(s string) string {
	s = strings.TrimSpace(strings.Trim(s, "|•*-:："))
	return strings.Join(strings.Fields(s), " ")
}

func classifyLimitKind(s string) string {
	if reLimitWeekly.MatchString(s) {
		return "weekly"
	}
	if reLimit5h.MatchString(s) {
		return "5h"
	}
	return ""
}

func findLimitKeywordIndex(line string) int {
	if loc := reLimitWeekly.FindStringIndex(line); loc != nil {
		return loc[0]
	}
	if loc := reLimit5h.FindStringIndex(line); loc != nil {
		return loc[0]
	}
	return -1
}

func splitTableColumns(line string) []string {
	if strings.Contains(line, "|") {
		raw := strings.Split(line, "|")
		cols := make([]string, 0, len(raw))
		for _, c := range raw {
			if t := strings.TrimSpace(c); t != "" {
				cols = append(cols, t)
			}
		}
		return cols
	}
	if strings.Contains(line, "\t") {
		raw := strings.Split(line, "\t")
		cols := make([]string, 0, len(raw))
		for _, c := range raw {
			if t := strings.TrimSpace(c); t != "" {
				cols = append(cols, t)
			}
		}
		return cols
	}
	reMultiSpace := regexp.MustCompile(`\s{2,}`)
	raw := reMultiSpace.Split(strings.TrimSpace(line), -1)
	cols := make([]string, 0, len(raw))
	for _, c := range raw {
		if t := strings.TrimSpace(c); t != "" {
			cols = append(cols, t)
		}
	}
	return cols
}

func extractPercentFromString(s string) (int, bool) {
	if m := rePctLeft.FindStringSubmatch(s); len(m) == 2 {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			return clampPct(int(math.Round(v))), true
		}
	}
	if m := rePctUsed.FindStringSubmatch(s); len(m) == 2 {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			return clampPct(100 - int(math.Round(v))), true
		}
	}
	if m := rePctBare.FindStringSubmatch(s); len(m) == 2 {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			return clampPct(int(math.Round(v))), true
		}
	}
	if reExhausted.MatchString(s) {
		return 0, true
	}
	return 0, false
}

func parseResetFromLine(line string, cols []string, now time.Time) (resetAt string, cdMin *int, resetText string) {
	// Prefer explicit RFC3339 timestamp anywhere on line
	if ts := reRFC3339.FindString(line); ts != "" {
		return parseResetSpec(ts, now)
	}
	// Check explicit "Resets in ..." phrase
	if m := reResetAfter.FindStringSubmatch(line); len(m) == 2 {
		return parseResetSpec(strings.TrimSpace(m[1]), now)
	}
	// Check last column of a tabular row (e.g. "4h 55m" or "2d 14h" or "Dec 30, 3:33 PM")
	if len(cols) >= 3 {
		last := cols[len(cols)-1]
		if !rePctBare.MatchString(last) {
			return parseResetSpec(last, now)
		}
	}
	return "", nil, ""
}

func parseResetSpec(raw string, now time.Time) (resetAt string, cdMin *int, resetText string) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "-" || s == "—" || strings.EqualFold(s, "none") || strings.EqualFold(s, "n/a") {
		return "", nil, ""
	}
	// 1. RFC3339 / ISO-8601 timestamp
	if tsStr := reRFC3339.FindString(s); tsStr != "" {
		if t, err := time.Parse(time.RFC3339, tsStr); err == nil {
			resetAt = t.UTC().Format(time.RFC3339)
			if t.After(now) {
				d := t.Sub(now)
				m := int(math.Ceil(d.Minutes()))
				cdMin = &m
				resetText = formatShortDuration(d)
			}
			return resetAt, cdMin, resetText
		}
	}
	// 2. Relative duration tokens like "4h 55m", "2d 14h", "35m"
	matches := reDurToken.FindAllStringSubmatch(s, -1)
	if len(matches) > 0 {
		totalMin := 0
		parts := make([]string, 0, len(matches))
		for _, m := range matches {
			n, err := strconv.Atoi(m[1])
			if err != nil || n < 0 {
				continue
			}
			unit := strings.ToLower(m[2])
			switch {
			case strings.HasPrefix(unit, "d"):
				totalMin += n * 24 * 60
				parts = append(parts, fmt.Sprintf("%dd", n))
			case strings.HasPrefix(unit, "h"):
				totalMin += n * 60
				parts = append(parts, fmt.Sprintf("%dh", n))
			case strings.HasPrefix(unit, "m"):
				totalMin += n
				parts = append(parts, fmt.Sprintf("%dm", n))
			}
		}
		if totalMin > 0 {
			cdMin = &totalMin
			resetAt = now.Add(time.Duration(totalMin) * time.Minute).UTC().Format(time.RFC3339)
			resetText = strings.Join(parts, " ")
			return resetAt, cdMin, resetText
		}
	}
	// 3. Common human clock formats like "Dec 30, 3:33 PM" or "2026-12-30 15:33"
	for _, layout := range []string{
		"2006-01-02 15:04:05 MST",
		"2006-01-02 15:04 MST",
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"Jan 2, 2006 3:04 PM",
		"Jan 2, 3:04 PM",
		"Jan 2 15:04",
	} {
		if parsed, err := time.ParseInLocation(layout, s, now.Location()); err == nil {
			if parsed.Year() == 0 {
				parsed = time.Date(now.Year(), parsed.Month(), parsed.Day(), parsed.Hour(), parsed.Minute(), parsed.Second(), 0, now.Location())
				if parsed.Before(now.Add(-24 * time.Hour)) {
					parsed = parsed.AddDate(1, 0, 0)
				}
			}
			resetAt = parsed.UTC().Format(time.RFC3339)
			if parsed.After(now) {
				d := parsed.Sub(now)
				m := int(math.Ceil(d.Minutes()))
				cdMin = &m
				resetText = formatShortDuration(d)
			}
			return resetAt, cdMin, resetText
		}
	}
	return "", nil, ""
}

func formatShortDuration(d time.Duration) string {
	totalMin := int(math.Ceil(d.Minutes()))
	if totalMin <= 0 {
		return ""
	}
	days := totalMin / (24 * 60)
	rem := totalMin % (24 * 60)
	hours := rem / 60
	mins := rem % 60
	switch {
	case days > 0 && hours > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case days > 0:
		return fmt.Sprintf("%dd", days)
	case hours > 0 && mins > 0:
		return fmt.Sprintf("%dh %dm", hours, mins)
	case hours > 0:
		return fmt.Sprintf("%dh", hours)
	default:
		return fmt.Sprintf("%dm", mins)
	}
}

func detectTierFromText(s string) string {
	low := strings.ToLower(s)
	switch {
	case strings.Contains(low, "ai ultra") || strings.Contains(low, "ai_ultra") || strings.Contains(low, "google ai ultra"):
		return "ai_ultra"
	case strings.Contains(low, "ai pro") || strings.Contains(low, "ai_pro") || strings.Contains(low, "google ai pro"):
		return "ai_pro"
	case strings.Contains(low, "free plan") || strings.Contains(low, "starter quota"):
		return "free"
	default:
		return ""
	}
}

func firstMapString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s := strings.TrimSpace(asString(v)); s != "" {
				return s
			}
		}
	}
	return ""
}

func firstMapFloat(m map[string]any, keys ...string) (float64, bool) {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch n := v.(type) {
		case float64:
			if !math.IsNaN(n) && !math.IsInf(n, 0) {
				return n, true
			}
		case int:
			return float64(n), true
		case int64:
			return float64(n), true
		case string:
			s := strings.TrimSuffix(strings.TrimSpace(n), "%")
			if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
				return f, true
			}
		}
	}
	return 0, false
}

func asString(v any) string {
	switch s := v.(type) {
	case string:
		return s
	default:
		return ""
	}
}

func normalizePercentValue(v float64, isFraction bool) int {
	if isFraction || (v > 0 && v <= 1.0) {
		return clampPct(int(math.Round(v * 100)))
	}
	return clampPct(int(math.Round(v)))
}

func clampPct(v int) int {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func clipExcerpt(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return s[:max]
}
