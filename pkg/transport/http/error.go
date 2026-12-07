package http

import (
	"encoding/json"
	"fmt"
	"html"
	stdhttp "net/http"
	"regexp"
	"strings"
)

const maxDiagnosticSummaryRunes = 240

var (
	htmlStyleScriptPattern = regexp.MustCompile(`(?is)<(script|style)\b[^>]*>.*?</(?:script|style)>`)
	htmlTitlePattern       = regexp.MustCompile(`(?is)<title\b[^>]*>(.*?)</title>`)
	htmlH1Pattern          = regexp.MustCompile(`(?is)<h1\b[^>]*>(.*?)</h1>`)
	htmlTagPattern         = regexp.MustCompile(`(?s)<[^>]+>`)
)

// StatusError retains the HTTP status independently of the human diagnostic.
// Consumers can classify local server failures without parsing error strings.
type StatusError struct {
	Code      int
	Body      string
	ReadError error
}

func (e *StatusError) Error() string {
	statusText := stdhttp.StatusText(e.Code)
	statusLabel := fmt.Sprintf("HTTP %d", e.Code)
	if statusText != "" {
		statusLabel = fmt.Sprintf("HTTP %d %s", e.Code, statusText)
	}
	if e.ReadError != nil {
		detail := truncateSingleLine(RedactDiagnostic(e.ReadError.Error()), 160)
		return fmt.Sprintf("%s (failed to read response body: %s)", statusLabel, detail)
	}
	summary := summarizeStatusBody(e.Code, statusText, e.Body)
	if summary == "" {
		return statusLabel
	}
	if statusText != "" {
		codeAndText := fmt.Sprintf("%d %s", e.Code, statusText)
		lowerSummary := strings.ToLower(summary)
		lowerCodeAndText := strings.ToLower(codeAndText)
		if lowerSummary == lowerCodeAndText || lowerSummary == strings.ToLower(statusText) {
			return statusLabel
		}
		if strings.HasPrefix(lowerSummary, lowerCodeAndText+" ") || strings.HasPrefix(lowerSummary, lowerCodeAndText+"(") {
			return "HTTP " + summary
		}
	}
	return fmt.Sprintf("%s: %s", statusLabel, summary)
}

func (e *StatusError) Unwrap() error { return e.ReadError }

func summarizeStatusBody(code int, statusText, raw string) string {
	clean := strings.TrimSpace(RedactDiagnostic(raw))
	if clean == "" {
		return ""
	}
	if summary, ok := extractJSONErrorSummary(clean); ok {
		return truncateSingleLine(summary, maxDiagnosticSummaryRunes)
	}
	if looksLikeHTML(clean) {
		if summary := extractHTMLErrorSummary(code, statusText, clean); summary != "" {
			return truncateSingleLine(summary, maxDiagnosticSummaryRunes)
		}
	}
	return truncateSingleLine(clean, maxDiagnosticSummaryRunes)
}

func extractJSONErrorSummary(clean string) (string, bool) {
	if !strings.HasPrefix(clean, "{") {
		return "", false
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(clean), &payload); err != nil || len(payload) == 0 {
		return "", false
	}
	if errVal, ok := payload["error"]; ok {
		switch v := errVal.(type) {
		case string:
			if msg := collapseWhitespace(v); msg != "" {
				return msg, true
			}
		case map[string]any:
			msg := firstNonEmptyString(v, "message", "detail", "error_description")
			kind := firstNonEmptyString(v, "code", "type")
			if msg != "" {
				if kind != "" && !strings.Contains(strings.ToLower(msg), strings.ToLower(kind)) {
					return kind + ": " + msg, true
				}
				return msg, true
			}
			if kind != "" {
				return kind, true
			}
		}
	}
	if msg := firstNonEmptyString(payload, "message", "detail", "error_description"); msg != "" {
		return msg, true
	}
	return "", false
}

func firstNonEmptyString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if raw, ok := m[k]; ok {
			if s, ok := raw.(string); ok {
				if c := collapseWhitespace(s); c != "" {
					return c
				}
			}
		}
	}
	return ""
}

func looksLikeHTML(text string) bool {
	lower := strings.ToLower(text)
	for _, marker := range []string{"<!doctype html", "<html", "<head>", "<head ", "<title>", "<title ", "<body>", "<body ", "<h1>", "<h1 "} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func extractHTMLErrorSummary(code int, statusText, raw string) string {
	stripped := htmlStyleScriptPattern.ReplaceAllString(raw, " ")
	title := ""
	if match := htmlTitlePattern.FindStringSubmatch(stripped); len(match) == 2 {
		title = collapseWhitespace(html.UnescapeString(htmlTagPattern.ReplaceAllString(match[1], " ")))
	}
	if title == "" {
		if match := htmlH1Pattern.FindStringSubmatch(stripped); len(match) == 2 {
			title = collapseWhitespace(html.UnescapeString(htmlTagPattern.ReplaceAllString(match[1], " ")))
		}
	}

	// Collect concise non-duplicate trailing detail such as reverse-proxy server name (e.g. nginx).
	bodyText := htmlTitlePattern.ReplaceAllString(stripped, "\n")
	bodyText = htmlTagPattern.ReplaceAllString(bodyText, "\n")
	bodyText = html.UnescapeString(bodyText)

	lowerTitle := strings.ToLower(title)
	lowerStatus := strings.ToLower(strings.TrimSpace(fmt.Sprintf("%d %s", code, statusText)))
	lowerStatusText := strings.ToLower(strings.TrimSpace(statusText))

	var extras []string
	seen := make(map[string]struct{})
	for _, line := range strings.Split(bodyText, "\n") {
		seg := collapseWhitespace(line)
		if seg == "" {
			continue
		}
		lowerSeg := strings.ToLower(seg)
		if lowerSeg == lowerTitle || lowerSeg == lowerStatus || lowerSeg == lowerStatusText {
			continue
		}
		if _, dup := seen[lowerSeg]; dup {
			continue
		}
		seen[lowerSeg] = struct{}{}
		extras = append(extras, seg)
	}

	if title != "" {
		if len(extras) == 1 && len([]rune(extras[0])) <= 40 {
			return fmt.Sprintf("%s (%s)", title, extras[0])
		}
		return title
	}
	if len(extras) > 0 {
		return strings.Join(extras, "; ")
	}
	return ""
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateSingleLine(s string, maxRunes int) string {
	s = collapseWhitespace(s)
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-3]) + "..."
}
