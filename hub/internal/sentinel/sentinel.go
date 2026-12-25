// Package sentinel monitors public RSS/Atom feeds (such as r/google_antigravity/new/.rss
// or RSSHub bridges for @_mohansolo) to detect global Antigravity quota resets
// and emit proactive holiday-reset calendar alerts.
package sentinel

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"gemini-usage-hub/internal/model"
)

type Sentinel struct {
	Client *http.Client
}

func New() *Sentinel {
	return &Sentinel{
		Client: &http.Client{Timeout: 12 * time.Second},
	}
}

type FeedEntry struct {
	ID          string
	Title       string
	Summary     string
	Link        string
	PublishedAt string
}

// ParseFeedXML parses both Atom (Reddit .rss / GitHub) and RSS 2.0 XML documents.
func ParseFeedXML(raw []byte) ([]FeedEntry, error) {
	// Try Atom first
	var atom struct {
		XMLName xml.Name `xml:"feed"`
		Entries []struct {
			ID      string `xml:"id"`
			Title   string `xml:"title"`
			Summary string `xml:"summary"`
			Content string `xml:"content"`
			Updated string `xml:"updated"`
			Links   []struct {
				Href string `xml:"href,attr"`
			} `xml:"link"`
		} `xml:"entry"`
	}
	if err := xml.Unmarshal(raw, &atom); err == nil && len(atom.Entries) > 0 {
		out := make([]FeedEntry, 0, len(atom.Entries))
		for _, e := range atom.Entries {
			link := ""
			if len(e.Links) > 0 {
				link = e.Links[0].Href
			}
			body := e.Summary
			if body == "" {
				body = e.Content
			}
			out = append(out, FeedEntry{
				ID:          strings.TrimSpace(e.ID),
				Title:       strings.TrimSpace(e.Title),
				Summary:     strings.TrimSpace(body),
				Link:        strings.TrimSpace(link),
				PublishedAt: strings.TrimSpace(e.Updated),
			})
		}
		return out, nil
	}

	// Fallback to RSS 2.0
	var rss struct {
		XMLName xml.Name `xml:"rss"`
		Channel struct {
			Items []struct {
				GUID        string `xml:"guid"`
				Title       string `xml:"title"`
				Description string `xml:"description"`
				Link        string `xml:"link"`
				PubDate     string `xml:"pubDate"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	if err := xml.Unmarshal(raw, &rss); err == nil && len(rss.Channel.Items) > 0 {
		out := make([]FeedEntry, 0, len(rss.Channel.Items))
		for _, item := range rss.Channel.Items {
			id := strings.TrimSpace(item.GUID)
			if id == "" {
				id = strings.TrimSpace(item.Link)
			}
			out = append(out, FeedEntry{
				ID:          id,
				Title:       strings.TrimSpace(item.Title),
				Summary:     strings.TrimSpace(item.Description),
				Link:        strings.TrimSpace(item.Link),
				PublishedAt: strings.TrimSpace(item.PubDate),
			})
		}
		return out, nil
	}

	return nil, fmt.Errorf("unrecognized or empty RSS/Atom feed")
}

// IsResetSignal applies a two-factor keyword gate to prevent noisy false positives.
// A post must mention BOTH an action keyword (reset/refill/bonus/santa) AND
// a context keyword (quota/limit/antigravity/gemini/varun/mohansolo).
func IsResetSignal(title, summary string) bool {
	trimmedTitle := strings.TrimSpace(title)
	lowerTitle := strings.ToLower(trimmedTitle)
	// Exclude common troubleshooting questions like "When does my weekly quota reset?"
	if strings.HasSuffix(trimmedTitle, "?") &&
		containsAny(lowerTitle, "when does", "how often", "why did my", "anyone know", "does anyone", "how do i") {
		return false
	}

	text := strings.ToLower(title + " " + summary)
	actionTerms := []string{
		"quota reset", "resetting gemini", "global reset", "holiday reset",
		"bonus reset", "resetting quota", "refill", "全员重置", "额度重置", "santa is in town",
	}
	for _, phrase := range actionTerms {
		if strings.Contains(text, phrase) {
			return true
		}
	}

	hasAction := containsAny(text, "reset", "refill", "bonus", "gift", "重置", "回满")
	hasContext := containsAny(text, "quota", "limit", "varun", "mohansolo", "gemini", "antigravity", "额度")
	return hasAction && hasContext
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// ComputeHolidayAlert flags upcoming high-probability global reset dates.
func ComputeHolidayAlert(now time.Time) string {
	m := now.Month()
	d := now.Day()
	switch {
	case (m == time.December && d >= 29) || (m == time.January && d <= 2):
		return "临近元旦/新年假期：历史上美国大节假日常触发全员福利重置，建议不必过度省着周额度。"
	case m == time.December && d >= 22 && d <= 26:
		return "圣诞节窗口期：Antigravity 历史上常发放全员节日重置福利，注意查收额外额度。"
	case m == time.November && d >= 23 && d <= 28:
		return "感恩节窗口期：历史上曾触发全员额度重置，可适当加大主号使用力度。"
	case m == time.November && d >= 15 && d <= 18:
		return "Antigravity 周年纪念窗口期（11 月 17 日前后）：历史上曾触发全员重置。"
	default:
		return ""
	}
}

func (s *Sentinel) CheckFeeds(ctx context.Context, feedURLs []string, now time.Time) ([]model.ResetEvent, string) {
	events := make([]model.ResetEvent, 0)
	okFeeds := 0
	var errs []string

	for _, rawURL := range feedURLs {
		u := strings.TrimSpace(rawURL)
		if u == "" {
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		req.Header.Set("User-Agent", "GeminiUsageHub/1.0 (+https://github.com/local/gemini-usage-hub)")
		resp, err := s.Client.Do(req)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
		resp.Body.Close()
		if readErr != nil || resp.StatusCode >= 400 {
			errs = append(errs, fmt.Sprintf("%s -> HTTP %d", u, resp.StatusCode))
			continue
		}

		entries, parseErr := ParseFeedXML(body)
		if parseErr != nil {
			errs = append(errs, parseErr.Error())
			continue
		}
		okFeeds++

		for _, e := range entries {
			if !IsResetSignal(e.Title, e.Summary) {
				continue
			}
			id := e.ID
			if id == "" {
				sum := sha1.Sum([]byte(e.Title + "|" + e.Link))
				id = hex.EncodeToString(sum[:8])
			}
			events = append(events, model.ResetEvent{
				ID:          id,
				Source:      u,
				Title:       e.Title,
				Link:        e.Link,
				PublishedAt: e.PublishedAt,
				DetectedAt:  now.UTC().Format(time.RFC3339),
			})
		}
	}

	status := fmt.Sprintf("检查 %d/%d 个信源，命中 %d 条重置信号", okFeeds, len(feedURLs), len(events))
	if len(errs) > 0 && okFeeds == 0 {
		status = fmt.Sprintf("信源拉取失败：%s", errs[0])
	}
	return events, status
}
