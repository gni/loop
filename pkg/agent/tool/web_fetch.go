package tool

import (
	"context"
	"fmt"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"loop/pkg/domain/evidence"
	domaintool "loop/pkg/domain/tool"
	transporthttp "loop/pkg/transport/http"
)

const (
	webFetchDefaultTimeout   = 20 * time.Second
	webFetchMaxResponseBytes = 2 << 20 // 2 MiB raw download cap
	webFetchDefaultMaxChars  = 20000
	webFetchHardMaxChars     = 100000
	webFetchMaxRedirects     = 5
)

type webFetchTool struct {
	client *http.Client
}

// NewWebFetchTool creates a read-only HTTP/HTTPS fetcher with SSRF protection
// and lightweight HTML-to-markdown extraction.
func NewWebFetchTool() ToolExecutor {
	return &webFetchTool{client: newSafeWebFetchClient()}
}

func (t *webFetchTool) Name() string { return "web_fetch" }

func (t *webFetchTool) PromptSnippet() string {
	return domaintool.FormatToolSnippet(t.Name(), "Fetch a public HTTP/HTTPS URL and return readable markdown or plain text")
}

func (t *webFetchTool) PromptGuidelines() []string {
	return domaintool.FormatToolGuidelines(t.Name(), []string{
		"Use 'web_fetch' to inspect public documentation, web pages, JSON endpoints, or error references without shelling out to curl.",
		"Only public http:// and https:// URLs are allowed; private, loopback, and metadata addresses are blocked.",
	})
}

func (t *webFetchTool) Definition() Tool {
	return NewFunctionTool(
		"web_fetch",
		FormatToolDescription("web_fetch", "Fetch a public HTTP or HTTPS URL (GET only) and return readable markdown/text. Blocks private/loopback/metadata addresses, strips HTML chrome/scripts, and caps output length."),
		map[string]SchemaProp{
			"url":       StringProp(FormatParamDescription("web_fetch", "url", "Public http:// or https:// URL to fetch")),
			"max_chars": NumberProp(FormatParamDescription("web_fetch", "max_chars", "Maximum characters to return (default 20000, max 100000)")),
			"raw":       domaintool.BoolProp(FormatParamDescription("web_fetch", "raw", "Return raw text without HTML-to-markdown conversion (default false)")),
		},
		"url",
	)
}

func (t *webFetchTool) Execute(ctx AgentContext, arguments string) (string, error) {
	result, err := t.ExecuteResult(ctx, arguments)
	return result.Output, err
}

func (t *webFetchTool) ExecuteResult(ctx AgentContext, arguments string) (ToolResult, error) {
	var args struct {
		URL      string `json:"url"`
		URI      string `json:"uri"`
		MaxChars int    `json:"max_chars"`
		Raw      bool   `json:"raw"`
	}
	if err := ParseToolArguments(arguments, &args, func(s string) { args.URL = s }); err != nil {
		return ToolResult{IsError: true}, err
	}
	target := strings.TrimSpace(FirstNonEmpty(args.URL, args.URI))
	if target == "" {
		return ToolResult{IsError: true}, fmt.Errorf("url parameter is required")
	}
	parsed, err := validatePublicFetchURL(target)
	if err != nil {
		return ToolResult{IsError: true}, err
	}

	maxChars := args.MaxChars
	if maxChars <= 0 {
		maxChars = webFetchDefaultMaxChars
	}
	if maxChars > webFetchHardMaxChars {
		maxChars = webFetchHardMaxChars
	}

	parent := context.Background()
	if ctx != nil && ctx.Context() != nil {
		parent = ctx.Context()
	}
	reqCtx, cancel := context.WithTimeout(parent, webFetchDefaultTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return ToolResult{IsError: true}, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("User-Agent", "LoopAgent/1.0 (read-only web_fetch)")
	req.Header.Set("Accept", "text/markdown, text/html;q=0.9, application/json;q=0.8, text/plain;q=0.7, */*;q=0.1")

	observed := &evidence.Record{Kind: "web_fetch", Target: parsed.String(), Outcome: evidence.NotExecuted}
	client := t.client
	if client == nil {
		client = newSafeWebFetchClient()
	}
	resp, err := client.Do(req)
	if err != nil {
		observed.Outcome = evidence.Failed
		return ToolResult{IsError: true, Evidence: observed}, fmt.Errorf("web_fetch failed: %w", transporthttp.RedactError(err))
	}
	defer resp.Body.Close()

	finalURL := parsed.String()
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
		observed.Target = finalURL
	}

	contentType := resp.Header.Get("Content-Type")
	mediaType, _, _ := mime.ParseMediaType(contentType)
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	if !isAllowedFetchMediaType(mediaType) {
		observed.Outcome = evidence.Failed
		return ToolResult{IsError: true, Evidence: observed}, fmt.Errorf("unsupported non-text content type %q (HTTP %d)", contentType, resp.StatusCode)
	}

	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, webFetchMaxResponseBytes+1))
	if err != nil {
		observed.Outcome = evidence.Failed
		return ToolResult{IsError: true, Evidence: observed}, fmt.Errorf("read response body: %w", transporthttp.RedactError(err))
	}
	byteTruncated := false
	if len(rawBytes) > webFetchMaxResponseBytes {
		rawBytes = rawBytes[:webFetchMaxResponseBytes]
		byteTruncated = true
	}
	if mediaType == "" && looksBinaryPayload(rawBytes) {
		observed.Outcome = evidence.Failed
		return ToolResult{IsError: true, Evidence: observed}, fmt.Errorf("response appears to be binary content (HTTP %d)", resp.StatusCode)
	}

	body := SanitizeUTF8(rawBytes)
	isHTML := mediaType == "text/html" || mediaType == "application/xhtml+xml" || (mediaType == "" && looksLikeHTML(body))
	if isHTML && !args.Raw {
		body = htmlToReadableMarkdown(body)
	} else {
		body = strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n"))
	}

	charTruncated := false
	runes := []rune(body)
	if len(runes) > maxChars {
		body = string(runes[:maxChars])
		charTruncated = true
	}

	var out strings.Builder
	fmt.Fprintf(&out, "URL: %s\nStatus: %d %s\n", finalURL, resp.StatusCode, http.StatusText(resp.StatusCode))
	if mediaType != "" {
		fmt.Fprintf(&out, "Content-Type: %s\n", mediaType)
	}
	out.WriteByte('\n')
	if body == "" {
		out.WriteString("(empty response body)")
	} else {
		out.WriteString(body)
	}
	if byteTruncated || charTruncated {
		fmt.Fprintf(&out, "\n\n[truncated; returned %d chars (max_chars=%d)]", utf8.RuneCountInString(body), maxChars)
	}

	if resp.StatusCode >= 400 {
		observed.Outcome = evidence.Failed
		return ToolResult{Output: out.String(), IsError: true, Evidence: observed}, fmt.Errorf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	observed.Outcome = evidence.Succeeded
	return ToolResult{Output: out.String(), Evidence: observed}, nil
}

func newSafeWebFetchClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 15 * time.Second,
	}
	transport := &http.Transport{
		Proxy:                 nil, // Enforce direct DNS-verified dialing for SSRF safety.
		DialContext:           safePublicDialContext(dialer),
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		MaxIdleConns:          8,
		IdleConnTimeout:       30 * time.Second,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   webFetchDefaultTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= webFetchMaxRedirects {
				return fmt.Errorf("stopped after %d redirects", webFetchMaxRedirects)
			}
			if _, err := validatePublicFetchURL(req.URL.String()); err != nil {
				return fmt.Errorf("redirect blocked: %w", err)
			}
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
			return nil
		},
	}
}

func safePublicDialContext(dialer *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("invalid address %q: %w", addr, err)
		}
		if err := validatePublicHost(host); err != nil {
			return nil, err
		}
		if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
			if isBlockedFetchIP(ip) {
				return nil, fmt.Errorf("access to private or restricted IP %s is blocked", ip.Unmap())
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, fmt.Errorf("resolve host %q: %w", host, err)
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("host %q resolved to no IP addresses", host)
		}
		var allowed []netip.Addr
		for _, record := range ips {
			addrIP, ok := netip.AddrFromSlice(record.IP)
			if !ok {
				continue
			}
			addrIP = addrIP.Unmap()
			if isBlockedFetchIP(addrIP) {
				return nil, fmt.Errorf("host %q resolved to restricted IP %s", host, addrIP)
			}
			allowed = append(allowed, addrIP)
		}
		if len(allowed) == 0 {
			return nil, fmt.Errorf("host %q resolved to no valid public IP addresses", host)
		}
		var lastErr error
		for _, ip := range allowed {
			conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if dialErr == nil {
				return conn, nil
			}
			lastErr = dialErr
		}
		return nil, lastErr
	}
}

func validatePublicFetchURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("only http:// and https:// URLs are supported")
	}
	if u.User != nil {
		return nil, fmt.Errorf("URLs with embedded credentials are not allowed")
	}
	host := u.Hostname()
	if err := validatePublicHost(host); err != nil {
		return nil, err
	}
	return u, nil
}

func validatePublicHost(host string) error {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" {
		return fmt.Errorf("URL host is empty")
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") ||
		strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") ||
		h == "metadata.google.internal" || h == "metadata.goog" {
		return fmt.Errorf("access to local or metadata host %q is blocked", host)
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		if isBlockedFetchIP(ip) {
			return fmt.Errorf("access to private or restricted IP %s is blocked", ip.Unmap())
		}
	}
	return nil
}

var extraBlockedFetchPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "This host" network
	netip.MustParsePrefix("100.64.0.0/10"),   // Carrier-grade NAT / shared space
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
	netip.MustParsePrefix("198.18.0.0/15"),   // Benchmark testing
	netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
	netip.MustParsePrefix("240.0.0.0/4"),     // Reserved / broadcast
	netip.MustParsePrefix("2001:db8::/32"),   // Documentation IPv6
}

func isBlockedFetchIP(ip netip.Addr) bool {
	if !ip.IsValid() {
		return true
	}
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() ||
		ip.IsInterfaceLocalMulticast() {
		return true
	}
	for _, prefix := range extraBlockedFetchPrefixes {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

func isAllowedFetchMediaType(mediaType string) bool {
	if mediaType == "" {
		return true
	}
	if strings.HasPrefix(mediaType, "text/") {
		return true
	}
	switch mediaType {
	case "application/json", "application/xml", "application/xhtml+xml",
		"application/javascript", "application/x-javascript", "application/ecmascript",
		"application/yaml", "application/x-yaml", "application/toml",
		"application/rss+xml", "application/atom+xml":
		return true
	}
	return strings.HasSuffix(mediaType, "+json") || strings.HasSuffix(mediaType, "+xml")
}

func looksBinaryPayload(data []byte) bool {
	limit := min(len(data), 1024)
	if limit == 0 {
		return false
	}
	nonText := 0
	for i := 0; i < limit; i++ {
		b := data[i]
		if b == 0 {
			return true
		}
		if b < 0x20 && b != '\n' && b != '\r' && b != '\t' && b != '\f' {
			nonText++
		}
	}
	return nonText*10 > limit
}

func looksLikeHTML(text string) bool {
	sample := strings.ToLower(strings.TrimSpace(text))
	if len(sample) > 512 {
		sample = sample[:512]
	}
	return strings.HasPrefix(sample, "<!doctype html") ||
		strings.HasPrefix(sample, "<html") ||
		strings.Contains(sample, "<head") ||
		strings.Contains(sample, "<body")
}

// htmlToReadableMarkdown converts HTML into compact, token-efficient markdown/text
// using pure stdlib scanning: skips script/style/noscript/svg/template blocks,
// turns headings/lists/pre/code/breaks into readable structure, and unescapes entities.
func htmlToReadableMarkdown(input string) string {
	var out strings.Builder
	out.Grow(min(len(input), webFetchDefaultMaxChars))

	skipTag := ""
	inPre := false
	inCode := false
	linkHref := ""
	var linkText strings.Builder

	writeText := func(raw string) {
		decoded := html.UnescapeString(raw)
		if linkHref != "" {
			linkText.WriteString(decoded)
			return
		}
		if inPre {
			out.WriteString(decoded)
			return
		}
		out.WriteString(collapseInlineWhitespace(decoded))
	}

	ensureBlankLine := func() {
		s := out.String()
		if len(s) == 0 {
			return
		}
		if strings.HasSuffix(s, "\n\n") {
			return
		}
		if strings.HasSuffix(s, "\n") {
			out.WriteByte('\n')
			return
		}
		out.WriteString("\n\n")
	}

	ensureNewline := func() {
		s := out.String()
		if len(s) == 0 || strings.HasSuffix(s, "\n") {
			return
		}
		out.WriteByte('\n')
	}

	flushLink := func() {
		if linkHref == "" {
			return
		}
		label := strings.TrimSpace(collapseInlineWhitespace(linkText.String()))
		href := strings.TrimSpace(linkHref)
		linkHref = ""
		linkText.Reset()
		if label == "" {
			return
		}
		if href != "" && !strings.HasPrefix(strings.ToLower(href), "javascript:") && !strings.HasPrefix(href, "#") {
			fmt.Fprintf(&out, "[%s](%s)", label, href)
		} else {
			out.WriteString(label)
		}
	}

	for i := 0; i < len(input); {
		lt := strings.IndexByte(input[i:], '<')
		if lt < 0 {
			if skipTag == "" {
				writeText(input[i:])
			}
			break
		}
		if lt > 0 && skipTag == "" {
			writeText(input[i : i+lt])
		}
		i += lt

		// HTML comment: <!-- ... -->
		if strings.HasPrefix(input[i:], "<!--") {
			end := strings.Index(input[i+4:], "-->")
			if end < 0 {
				break
			}
			i += 4 + end + 3
			continue
		}

		// Find closing '>' respecting quotes.
		gt := findHTMLTagEnd(input, i)
		if gt < 0 {
			break
		}
		rawTag := strings.TrimSpace(input[i+1 : gt])
		i = gt + 1
		if rawTag == "" || strings.HasPrefix(rawTag, "!") || strings.HasPrefix(rawTag, "?") {
			continue
		}

		closing := false
		if strings.HasPrefix(rawTag, "/") {
			closing = true
			rawTag = strings.TrimSpace(rawTag[1:])
		}
		selfClosing := strings.HasSuffix(rawTag, "/")
		if selfClosing {
			rawTag = strings.TrimSpace(strings.TrimSuffix(rawTag, "/"))
		}

		nameEnd := strings.IndexAny(rawTag, " \t\r\n/")
		tagName := rawTag
		attrPart := ""
		if nameEnd >= 0 {
			tagName = rawTag[:nameEnd]
			attrPart = rawTag[nameEnd+1:]
		}
		tagName = strings.ToLower(tagName)

		if skipTag != "" {
			if closing && tagName == skipTag {
				skipTag = ""
			}
			continue
		}

		if !closing && !selfClosing {
			switch tagName {
			case "script", "style", "noscript", "svg", "template", "head":
				skipTag = tagName
				continue
			}
		}

		switch tagName {
		case "h1", "h2", "h3", "h4", "h5", "h6":
			flushLink()
			if closing {
				ensureBlankLine()
			} else {
				ensureBlankLine()
				level := int(tagName[1] - '0')
				out.WriteString(strings.Repeat("#", level))
				out.WriteByte(' ')
			}
		case "p", "div", "section", "article", "main", "header", "footer", "nav", "aside", "blockquote", "table", "ul", "ol", "dl":
			flushLink()
			ensureBlankLine()
		case "br":
			flushLink()
			out.WriteByte('\n')
		case "hr":
			flushLink()
			ensureBlankLine()
			out.WriteString("---\n\n")
		case "li":
			flushLink()
			if closing {
				ensureNewline()
			} else {
				ensureNewline()
				out.WriteString("- ")
			}
		case "tr":
			flushLink()
			ensureNewline()
		case "td", "th":
			flushLink()
			if closing {
				out.WriteString(" | ")
			}
		case "pre":
			flushLink()
			if closing {
				if inPre {
					ensureNewline()
					out.WriteString("```\n\n")
					inPre = false
				}
			} else if !inPre {
				ensureBlankLine()
				out.WriteString("```\n")
				inPre = true
			}
		case "code":
			if !inPre {
				if closing {
					if inCode {
						if linkHref != "" {
							linkText.WriteByte('`')
						} else {
							out.WriteByte('`')
						}
						inCode = false
					}
				} else if !inCode {
					if linkHref != "" {
						linkText.WriteByte('`')
					} else {
						out.WriteByte('`')
					}
					inCode = true
				}
			}
		case "a":
			if closing {
				flushLink()
			} else if !selfClosing {
				flushLink()
				if href := extractHTMLAttr(attrPart, "href"); href != "" {
					linkHref = html.UnescapeString(href)
				}
			}
		}
	}
	flushLink()
	return normalizeExtractedMarkdown(out.String())
}

func findHTMLTagEnd(s string, start int) int {
	var quote byte
	for i := start + 1; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '>' {
			return i
		}
	}
	return -1
}

func extractHTMLAttr(attrs, target string) string {
	lower := strings.ToLower(attrs)
	for i := 0; i < len(attrs); {
		for i < len(attrs) && (attrs[i] == ' ' || attrs[i] == '\t' || attrs[i] == '\r' || attrs[i] == '\n') {
			i++
		}
		if i >= len(attrs) {
			break
		}
		nameStart := i
		for i < len(attrs) && attrs[i] != '=' && attrs[i] != ' ' && attrs[i] != '\t' && attrs[i] != '\r' && attrs[i] != '\n' {
			i++
		}
		name := lower[nameStart:i]
		for i < len(attrs) && (attrs[i] == ' ' || attrs[i] == '\t' || attrs[i] == '\r' || attrs[i] == '\n') {
			i++
		}
		val := ""
		if i < len(attrs) && attrs[i] == '=' {
			i++
			for i < len(attrs) && (attrs[i] == ' ' || attrs[i] == '\t' || attrs[i] == '\r' || attrs[i] == '\n') {
				i++
			}
			if i < len(attrs) && (attrs[i] == '"' || attrs[i] == '\'') {
				q := attrs[i]
				i++
				valStart := i
				for i < len(attrs) && attrs[i] != q {
					i++
				}
				val = attrs[valStart:i]
				if i < len(attrs) {
					i++
				}
			} else {
				valStart := i
				for i < len(attrs) && attrs[i] != ' ' && attrs[i] != '\t' && attrs[i] != '\r' && attrs[i] != '\n' {
					i++
				}
				val = attrs[valStart:i]
			}
		}
		if name == target {
			return val
		}
	}
	return ""
}

func collapseInlineWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' || r == '\u00a0' {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return b.String()
}

func normalizeExtractedMarkdown(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	var out []string
	blankCount := 0
	inCodeFence := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inCodeFence = !inCodeFence
			blankCount = 0
			out = append(out, trimmed)
			continue
		}
		if inCodeFence {
			out = append(out, strings.TrimRight(line, " \t"))
			continue
		}
		if trimmed == "" {
			blankCount++
			if blankCount <= 1 && len(out) > 0 {
				out = append(out, "")
			}
			continue
		}
		blankCount = 0
		out = append(out, trimmed)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
